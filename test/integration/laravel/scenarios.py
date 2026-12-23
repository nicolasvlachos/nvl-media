"""Black-box catalog workflows. Never persist data, authentication material or signed links."""

import delivery
import csv
from contextlib import contextmanager
import http.client
import json
import os
import re
import secrets
import subprocess
import tempfile
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from urllib.parse import unquote
from threading import Barrier, Lock
from transport import exchange


def run(p):
    # Pin case names, operation templates and accepted statuses independently
    # of execution order. The race winner can be either writer.
    with Path(__file__).with_name("catalog-checks.csv").open(
        newline="", encoding="utf-8"
    ) as f:
        cases = list(csv.DictReader(f))
    expected_manifest = {
        row["case"]: (
            row["operation"],
            row["expected_r2"] if p.r2_check else row["expected"],
        )
        for row in cases
    }
    if len(cases) != 424 or len(expected_manifest) != 424:
        raise RuntimeError("Incomplete catalog manifest")
    rows = []
    lock = Lock()

    def record(name, ok, op="", actual="", expected="", size="", detail=""):
        with lock:
            key = "catalog/" + name
            if expected_manifest.get(name) != (op, expected):
                ok = False
                detail = "unexpected operation or status expectation"
            if op in p.operations:
                p.routes[key] = op
            observation = (
                f"HTTP {actual} expected {expected} length {size}" if actual else detail
            )
            p.check(key, ok, observation if ok or not detail else detail)
            rows.append(
                (name, "pass" if ok else "fail", op, actual, expected, size, detail)
            )
        if not ok:
            raise RuntimeError(f"case {name} got {actual} expected {expected} {detail}")

    p.schema = "media_catalog_" + secrets.token_hex(7)
    p.sql("CREATE SCHEMA " + p.schema)
    try:
        with tempfile.TemporaryDirectory() as tmp:
            p.root = Path(tmp)
            p.env = dict(
                os.environ,
                FIXTURE_ORIGIN=p.origin,
                FIXTURE_CATALOG="1",
                TZ="Asia/Kathmandu",  # non-UTC even when the CI runner uses UTC
                LAB_ROOT=tmp,
                APP_KEY=p.sessionkey,
                FIXTURE_HASH=p.digest_password,
                LAB_DSN=p.dsn
                + ("&" if p.url.query else "?")
                + "search_path="
                + p.schema,
                LAB_ACCESS=secrets.token_hex(24),
                GORACE="atexit_sleep_ms=0",
            )
            p.cookies = p.SimpleCookie()
            p.cli("migrate", "--force")
            record(
                "migration-ledger",
                p.sql(f"select count(*) from {p.schema}.migrations") == "8",
            )
            p.cli("migrate", "--force")
            record(
                "migrations-idempotent",
                p.sql(f"select count(*) from {p.schema}.migrations") == "8",
            )
            with catalog_queue(p) as restart:
                exercise(p, record, restart)
            for code in (2, 4):
                record(
                    "all-operations-" + str(code) + "xx",
                    p.operations
                    == {
                        row[2]
                        for row in rows
                        if row[2] in p.operations and row[3] // 100 == code
                    },
                )
            record("unique-cases", len(rows) == len({r[0] for r in rows}))
    finally:
        p.sql("DROP SCHEMA " + p.schema + " CASCADE")
    if len(rows) != 424 or {r[0] for r in rows} != set(expected_manifest):
        raise RuntimeError("Catalog check list changed")
    if (
        sum(bool(r[3]) for r in rows) != 350
        or sum(r[2] in p.operations for r in rows) != 168
    ):
        raise RuntimeError("Catalog request coverage changed")
    print(
        "Catalog passed",
        len(rows),
        "checks,",
        sum(bool(r[3]) for r in rows),
        "HTTP requests",
    )


@contextmanager
def catalog_queue(p):
    # This process owns a private Redis with no TCP port. Restore the last
    # session snapshot, deliberately losing a later wake-up notification.
    with tempfile.TemporaryDirectory(prefix="nvl-q-", dir="/tmp") as tmp:
        sock = Path(tmp) / "q.sock"
        p.env["FIXTURE_REDIS"] = "unix://" + str(sock)
        server = None

        def start():
            nonlocal server
            server = subprocess.Popen(
                ["redis-server", "--port", "0", "--unixsocket", str(sock),
                 "--unixsocketperm", "700", "--dir", tmp, "--save", "",
                 "--appendonly", "no", "--daemonize", "no"],
                stdout=subprocess.DEVNULL,
            )
            for _ in range(100):
                if server.poll() is not None:
                    break
                if sock.exists() and subprocess.run(
                    ["redis-cli", "-s", str(sock), "PING"], capture_output=True, timeout=3
                ).stdout.strip() == b"PONG":
                    return
                time.sleep(0.05)
            raise RuntimeError("Private Redis failed to start")

        def stop():
            if server and server.poll() is None:
                server.terminate()
                server.wait(timeout=10)

        def restart(check):
            stop()
            # A separately booted worker cannot consume a notification here.
            try:
                p.cli("queue:work", "--stop-when-empty", "--max-time=2")
            except p.QueueUnavailable:
                check("redis-offline", not sock.exists())
            else:
                check("redis-offline", False)
            start()

        try:
            start()
            yield restart
        finally:
            stop()


def exercise(p, check, restart):
    base = "/media/api"
    owners = base + "/owners/team/"
    S = owners + "one/slots/covers"
    T = owners + "two/slots/covers"
    D = owners + "one/slots/docs"
    assets = base + "/assets"
    api = base + "/multipart/"

    def call(
        name,
        method,
        path,
        want,
        b=None,
        h=None,
        *,
        guest=False,
        sync=None,
        assertion=None,
    ):
        headers = {"Accept": "application/json", "X-Lab-Write": "yes"}
        if not guest and p.cookies:
            headers["Cookie"] = "; ".join(
                k + "=" + v.value for k, v in p.cookies.items()
            )
            headers["X-XSRF-TOKEN"] = unquote(p.cookies["XSRF-TOKEN"].value)
        else:
            headers["Sec-Fetch-Site"] = "same-origin"
        if isinstance(b, dict):
            b = json.dumps(b, ensure_ascii=False).encode()
            headers["Content-Type"] = "application/json"
        headers.update(h or {})
        op = method + " " + path.split("?")[0]
        if path.startswith(base + "/"):
            key = method + " " + path.split("?")[0][len(base) :]
            op = next(
                k
                for k in p.operations
                if re.fullmatch(re.sub(r"{[^{}]+}", "[^/]+", k), key)
            )
        c = (
            http.client.HTTPSConnection(p.host, p.port, context=p.sslctx, timeout=60)
            if p.args.herd
            else http.client.HTTPConnection(p.host, p.port, timeout=60)
        )
        try:
            if sync:
                sync.wait(10)
            r = exchange(c, method, path, b, headers)
            data = r.read()
            if not guest and not sync:
                for v in r.headers.get_all("Set-Cookie", []):
                    p.cookies.load(v)
            detail = ""
            if op in p.operations:
                detail = p.conform(op, r.status, r, data)
                if detail == "ok":
                    detail = ""
                if not detail and "no-store" not in r.getheader("Cache-Control", ""):
                    detail = "cache policy"
            obj = (
                json.loads(data)
                if data and "application/json" in r.getheader("Content-Type", "")
                else data
            )
            statuses = want if isinstance(want, tuple) else (want,)
            if r.status in statuses and assertion and not assertion(obj, r):
                detail = "response content"
            check(
                name,
                r.status in statuses and not detail,
                op,
                r.status,
                "|".join(map(str, statuses)),
                len(data),
                detail,
            )
            return (r.status, obj) if sync else obj
        finally:
            c.close()

    def concurrent(n, fn):
        barrier = Barrier(n)
        with ThreadPoolExecutor(max_workers=n) as pool:
            return list(pool.map(lambda i: fn(i, barrier), range(n)))

    def count(table, where="true"):
        return int(p.sql(f"select count(*) from {p.schema}.{table} where {where}"))

    def pending():
        return count("nvl_media_jobs", "state='pending'")

    def readpath(att, owner="one", slot="covers", public=False):
        return (
            "/media/"
            + ("public" if public else "download")
            + f"?owner_type=team&owner_id={owner}&slot={slot}&attachment="
            + att
        )

    def verifybytes(data):
        return lambda obj, r: obj == data

    def queue(prefix, n):
        check(prefix + "-pending", pending() == n)
        if prefix == "rev2":
            sock = p.env["FIXTURE_REDIS"].removeprefix("unix://")
            if subprocess.check_output(["redis-cli", "-s", sock, "SAVE"]).strip() != b"OK":
                raise RuntimeError("Could not save the test session")
        call(
            prefix + "-dispatch",
            "POST",
            "/dispatch",
            200,
            assertion=verifybytes(b"queued"),
        )
        if prefix == "rev1":
            call("rev1-duplicate", "POST", "/dispatch", 200, assertion=verifybytes(b"queued"))
        if prefix == "rev2":
            restart(check)
            check("redis-job-durable", pending() == n)
        check(prefix + "-waiting", pending() == n)
        p.cli("queue:work", "--stop-when-empty", "--max-time=16")
        if prefix == "rev2":
            check("redis-lost-wakeup", pending() == n)
            p.cli("nvl:media:drain")
        check(
            prefix + "-drained",
            count("nvl_media_jobs", "state in ('pending','running','failed')") == 0,
        )

    formats = ["jpeg", "png", "webp", "avif"]
    img = p.png(81)
    with p.serve():
        call("welcome", "GET", "/", 200, assertion=lambda x, r: b"Laravel Go" in x)
        call("guest-edition", "POST", "/catalog/editions", 403)
        call(
            "login",
            "POST",
            "/login",
            200,
            h={"X-Test-Password": p.password},
            assertion=verifybytes(b"signed-in"),
        )
        call("editor-bad-edition", "POST", "/catalog/editions", 400)
        slot = call("cover-rules", "GET", S, 200)
        check(
            "configured-recipes",
            slot["max_files"] == 4
            and not slot["auto_convert"]
            and sorted(slot["conversion_labels"]) == sorted(formats),
        )
        call("empty-shelf", "GET", S + "/media", 200, assertion=verifybytes([]))
        call(
            "empty-index",
            "GET",
            assets,
            200,
            assertion=lambda obj, r: not obj["assets"],
        )
        upload = S + "/uploads"
        call(
            "checksum-mismatch",
            "POST",
            upload + "?filename=one.png",
            409,
            img,
            {"X-Content-SHA256": p.digest(p.png(8))},
        )
        call(
            "form-mixed-source",
            "POST",
            upload + "?filename=one.png",
            400,
            *p.form(img, {}),
        )
        call(
            "file-over-ceiling",
            "POST",
            D + "/uploads?filename=full.pdf",
            413,
            b"%PDF-1.6\n" + b"z" * ((4 << 20) - 8),
        )
        doc = call(
            "cover-published",
            "POST",
            upload + "?filename=one.png",
            201,
            img,
            {"X-Content-SHA256": p.digest(img)},
        )
        a = doc["asset"]["id"]
        x = doc["attachment"]["id"]
        asset = assets + "/" + a
        second = p.png(51)
        b = call(
            "second-form",
            "POST",
            upload,
            201,
            *p.form(
                second,
                {
                    "mode": "asset",
                    "sha256": p.digest(second),
                    "presentation": json.dumps({"tags": ["spring", "prévue"]}),
                },
            ),
        )["asset"]["id"]
        c = call(
            "third-detached",
            "POST",
            upload + "?filename=unused.png&mode=asset",
            201,
            p.png(90),
        )["asset"]["id"]
        call(
            "reuse-via-digest",
            "POST",
            upload + "?filename=reused.png&mode=asset&deduplicate=true",
            201,
            img,
            assertion=lambda o, r: o["asset"]["id"] == a,
        )
        ids = []
        cursor = ""
        for i in range(3):
            pg = call(f"page-{i}", "GET", assets + "?limit=1" + cursor, 200)
            ids.append(pg["assets"][0]["id"])
            if i < 2:
                cursor = "&after=" + pg["next"]
        check("cursor-no-loss", sorted(ids) == sorted([a, b, c]))
        for i, q in enumerate(
            ["limit=-1", "limit=abc", "after=unknown", "limit=1&limit=1"]
        ):
            call(f"bad-page-{i}", "GET", assets + "?" + q, 400)
        for key, n in [
            ("title", 512),
            ("alt", 1024),
            ("caption", 4096),
            ("description", 16000),
        ]:
            v = "É" * (n // 2)
            for off, code in [(-1, 200), (0, 200), (1, 400)]:
                t = v[:-1] + "e" if off < 0 else v + "!" * off
                call(
                    f"{key}-utf8-{n+off}",
                    "PATCH",
                    asset,
                    code,
                    {"translations": {"el": {key: t}}},
                )
            check(
                key + "-unchanged",
                call(key + "-read", "GET", asset, 200)["presentation"]["translations"][
                    "el"
                ][key]
                == v,
            )
        for k in ["tags", "metadata", "translations"]:
            for n in [99, 100, 101]:
                values = [f"v{i}" for i in range(n)]
                val = (
                    values
                    if k == "tags"
                    else {i: ("x" if k == "metadata" else {"title": i}) for i in values}
                )
                call(f"{k}-{n}", "PATCH", asset, 413 if n > 100 else 200, {k: val})
            check(
                k + "-null-retains",
                len(
                    call(k + "-null", "PATCH", asset, 200, {k: None})["presentation"][k]
                )
                == 100,
            )
            check(
                k + "-reset",
                not call(
                    k + "-empty", "PATCH", asset, 200, {k: [] if k == "tags" else {}}
                )["presentation"].get(k),
            )
        for i, tags in enumerate([["one", "one"], ["space "], [""], ["a" * 129]]):
            call("tags-reject-" + str(i), "PATCH", asset, 400, {"tags": tags})
        call(
            "historical-presentation",
            "PATCH",
            asset,
            200,
            {
                "tags": ["a" * 128],
                "metadata": {"edition": "spring"},
                "filename": "été.png",
            },
        )
        attach = S + "/attachments"
        y = call(
            "add-secondary",
            "POST",
            attach,
            200,
            {
                "asset_id": b,
                "locale": "en",
                "position": 1,
                "metadata": {"style": "light"},
            },
        )["id"]
        call(
            "attach-conflict",
            "POST",
            attach,
            400,
            {"asset_id": b, "metadata": {"style": None}},
        )
        call(
            "sync-dupe",
            "PUT",
            attach,
            409,
            {"attachments": [{"asset_id": a}, {"asset_id": a, "collection": "covers"}]},
        )
        call(
            "sync-too-many",
            "PUT",
            attach,
            413,
            {"attachments": [{"asset_id": a, "locale": f"lang{i}"} for i in range(5)]},
        )
        call(
            "sync-atomic",
            "PUT",
            attach,
            404,
            {
                "attachments": [
                    {"asset_id": c},
                    {"asset_id": "af15c7f5-e7b4-40a5-9480-647b52911555"},
                ]
            },
        )

        def ordering(name, ids):
            check(
                name + "-unchanged",
                [u["id"] for u in call(name, "GET", attach, 200)] == ids,
            )

        ordering("order-before", [x, y])
        for i, (order, status) in enumerate([([y], 409), ([y, y], 400), ([y, x], 204)]):
            call(f"order-{i}", "PUT", S + "/order", status, {"attachment_ids": order})
        ordering("order-after", [y, x])
        call(
            "sync-two",
            "PUT",
            attach,
            200,
            {
                "attachments": [
                    {"asset_id": a},
                    {"asset_id": b, "locale": "en", "position": 1},
                ]
            },
        )
        ordering("order-resynced", [x, y])
        call("detach-second", "DELETE", attach + "/" + y, 204)
        call("detach-again", "DELETE", attach + "/" + y, 404)
        call("in-use", "DELETE", asset, 409)
        call("tombstone", "DELETE", assets + "/" + c, 204)
        call("removed-detail", "GET", assets + "/" + c, 404)
        call(
            "removed-list",
            "GET",
            assets,
            200,
            assertion=lambda d, r: {u["id"] for u in d["assets"]} == {a, b},
        )
        p.cli("nvl:media:drain")

        def begin(pdf, ttl=1800):
            return {
                "filename": "édition.pdf",
                "sha256": p.digest(pdf),
                "size": len(pdf),
                "part_size": 65536,
                "ttl_seconds": ttl,
            }

        def put(name, u, n, data, want=200, digest=None, sync=None):
            return call(
                name,
                "PUT",
                api + u + "/parts/" + str(n),
                want,
                data,
                {"X-Content-SHA256": digest or p.digest(data)},
                sync=sync,
            )

        def new(name, pdf, ttl=1800):
            return call(name, "POST", D + "/multipart", 201, begin(pdf, ttl))["id"]

        pdf = b"%PDF-1.6\n" + b"p" * (65536 - 9) + b"!"
        other = b"%PDF-1.7\n" + b"b" * (65536 - 9)
        for k, vals in [
            ("ttl_seconds", [59, 86401]),
            ("part_size", [65535, 16777217]),
            ("size", [0, (4 << 20) + 1]),
        ]:
            for val in vals:
                call(
                    f"invalid-{k}-{val}",
                    "POST",
                    D + "/multipart",
                    400,
                    {**begin(pdf), k: val},
                )
        cancelled = new("ttl-min", pdf, 60)
        put("before-abort", cancelled, 2, b"!")
        for i in range(2):
            call(f"abort-{i}", "DELETE", api + cancelled, 204)
        put("after-abort", cancelled, 2, b"!", 409)
        call(
            "complete-after-abort",
            "POST",
            api + cancelled + "/complete",
            409,
            {"placement": {}},
        )
        u = new("begin-long", pdf, 86400)
        v = new("begin-second", other)

        def edition(name, cover, sid, status):
            return call(
                name,
                "POST",
                "/catalog/editions",
                status,
                h={"X-Edition": "spring", "X-Cover": cover, "X-Manuscript": sid},
            )

        def shelf(name):
            return call(name, "GET", T + "/attachments", 200)

        for i, k in enumerate(sorted(p.operations)):
            method, pattern = k.split(" ", 1)
            path = base + pattern.format(
                owner_type="team",
                owner_id="one",
                slot="covers",
                asset=a,
                label="png",
                attachment=x,
                session=u,
                number=1,
            )
            call(f"extra-query-{i}", method, path + "?page=2", 400)
        put("part-zero", u, 0, b"!", 400)
        put("part-outside", u, 3, b"!", 400)
        put("part-truncated", u, 1, pdf[:65535], 409)
        put("part-long", u, 2, b"!!", 409)
        put("part-digest", u, 2, b"!", 409, p.digest(b"x"))
        put("last-first", u, 2, b"!")
        put("conflicting-retry", u, 2, b"?", 409)
        call(
            "partial",
            "GET",
            api + u,
            200,
            assertion=lambda obj, r: obj["received"] == [2],
        )
        call("cannot-complete", "POST", api + u + "/complete", 409, {"placement": {}})
        before = count("nvl_media_jobs")
        edition("incomplete-transaction", a, u, 422)
        check(
            "no-partial-publish",
            not shelf("archive-empty")
            and count("lab_editions") == 0
            and count("nvl_media_jobs") == before,
        )
        concurrent(3, lambda i, bar: put(f"overlap-{i}", u, 1, pdf[:65536], sync=bar))
        call(
            "both-parts",
            "GET",
            api + u,
            200,
            assertion=lambda obj, r: sorted(obj["received"]) == [1, 2],
        )
        put("whole-part", v, 1, other)
        entry = edition("publish-edition", a, u, 201)
        pin = entry["cover"]
        check(
            "pinned",
            entry["revision"] == 1
            and p.sql(f"select cover::text||job::text from {p.schema}.lab_editions")
            == pin + entry["job"]
            and pending() == 1,
        )
        edition("duplicate-edition", b, v, 409)
        check(
            "business-rollback",
            count("lab_editions") == 1
            and [k["id"] for k in shelf("only-first")] == [pin]
            and count("nvl_media_jobs") == before + 1,
        )
        call(
            "reservation-reverted",
            "GET",
            api + v,
            200,
            assertion=lambda obj, r: obj["state"] == "receiving"
            and obj["received"] == [1],
        )
        done = call(
            "rolled-back-reused", "POST", api + v + "/complete", 200, {"placement": {}}
        )
        replay = call(
            "replay-normalized",
            "POST",
            api + v + "/complete",
            200,
            {"placement": {"collection": "docs", "metadata": {}}},
        )

        # Exact response equality catches UTC offset and precision drift on replay.
        check("replay-identity", done == replay)
        call(
            "replay-different", "POST", api + v + "/complete", 409, {"placement": None}
        )
        call("abort-finished", "DELETE", api + v, 409)
        placement = {"placement": {"collection": "spring", "pin_revision": True}}
        call("reserved", "POST", api + u + "/complete", 409, placement)
        call(
            "usage-two",
            "GET",
            asset + "/usages",
            200,
            assertion=lambda items, r: {i["id"] for i in items} == {x, pin},
        )
    with p.serve():
        call(
            "restart-session",
            "GET",
            T + "/media",
            200,
            assertion=lambda d, r: d[0]["attachment"]["id"] == pin,
        )
        check("reservation-survived", pending() == 1)
        queue("publication", 1)
        call(
            "published-status",
            "GET",
            api + u,
            200,
            assertion=lambda o, r: o["state"] == "finished",
        )
        manuscript = call(
            "replay-queued", "POST", api + u + "/complete", 200, placement
        )
        private = manuscript["attachment"]
        check(
            "manuscript-pin",
            private["pinned_revision"] == 1 and private["collection"] == "spring",
        )
        privateURL = readpath(private["id"], slot="docs")
        call("private-full", "GET", privateURL, 200, assertion=verifybytes(pdf))
        call(
            "private-anonymous",
            "GET",
            readpath(private["id"], slot="docs", public=True),
            404,
            guest=True,
        )
        call(
            "private-short",
            "GET",
            privateURL,
            200 if p.r2_check else 206,
            h={"Range": "bytes=65534-65536"},
            assertion=verifybytes(pdf if p.r2_check else pdf[65534:]),
        )
        call(
            "private-head",
            "HEAD",
            privateURL,
            200,
            assertion=lambda obj, r: not obj
            and r.getheader("Content-Length") == str(len(pdf)),
        )
        call(
            "index-public-only",
            "GET",
            assets,
            200,
            assertion=lambda d, r: {u["id"] for u in d["assets"]} == {a, b},
        )
        marker = b"%PDF-1.6\n" + b"m" * (65536 - 15) + b"NVL_SCAN_TEST_MARKER"
        scanid = new("scan-begin", marker)
        put("scan-part-one", scanid, 1, marker[:65536])
        put("scan-part-two", scanid, 2, marker[65536:])
        call(
            "reject-marker-after-assembly",
            "POST",
            api + scanid + "/complete",
            403,
            {"placement": {}},
        )
        call(
            "no-rejected-attachment",
            "GET",
            D + "/attachments",
            200,
            assertion=lambda d, r: len(d) == 2,
        )
        call("scan-close", "DELETE", api + scanid, 204)
        conv = asset + "/conversions/"
        call("unknown-conversion", "POST", conv + "bmp", 400)
        call("before-generation", "GET", readpath(x) + "&variation=avif", 404)

        def generate(rev):
            prefix = f"rev{rev}"
            jobs = []
            for i, label in enumerate(formats + (["png"] if rev == 1 else [])):
                job = call(
                    prefix + "-queue-" + label + str(i), "POST", conv + label, 202
                )
                jobs.append(job["job_id"])
            check(prefix + "-distinct-jobs", len(set(jobs)) == len(jobs))
            queue(prefix, len(jobs))

        originals = {}

        def verify_images(name, slot, owner, att, rev):
            o = call(name + "-media", "GET", slot + "/media", 200)[0]
            check(
                name + "-history",
                o["asset"]["revision"] == rev
                and o["attachment"]["id"] == att
                and sorted(v["label"] for v in o["variations"]) == sorted(formats),
            )
            outputs = {}
            for v in o["variations"]:
                label = v["label"]
                mime = "image/" + label
                tag = name + "-" + label
                check(
                    tag + "-metadata",
                    v["source_revision"] == rev
                    and v["mime"] == mime
                    and (v["width"], v["height"]) == (36, 24),
                )
                data = call(
                    tag + "-read",
                    "GET",
                    readpath(att, owner, public=True) + "&variation=" + label,
                    200,
                    guest=True,
                    assertion=lambda d, r: len(d) == v["size"]
                    and r.getheader("Content-Type") == mime,
                )
                with tempfile.NamedTemporaryFile(suffix="." + label) as f:
                    f.write(data)
                    f.flush()
                    imageinfo = subprocess.check_output(
                        [
                            os.environ["NVL_TEST_MAGICK"],
                            "identify",
                            "-format",
                            "%m %wx%h",
                            f.name,
                        ],
                        timeout=20,
                    ).decode()
                    check(
                        tag + "-decode",
                        imageinfo == label.upper() + " 36x24",
                        detail=imageinfo,
                    )
                outputs[label] = p.digest(data)
                delivery.verify(
                    p, check, name, label,
                    readpath(att, owner, public=True) + "&variation=" + label,
                    data, originals,
                )
            return outputs

        generate(1)
        first = verify_images("original", S, "one", x, 1)

        def issue(name, slot, att, ttl=60, want=200):
            result = call(
                name,
                "POST",
                slot + "/links",
                want,
                {"attachment_id": att, "ttl_seconds": ttl},
            )
            if want == 200:
                return result["url"]

        issue("app-ttl-ceiling", T, pin, 61, 400)
        issue("zero-ttl", S, x, 0, 400)
        short = issue("one-second", S, x, 1)
        time.sleep(1.1)
        call("expired-link", "GET", short, 404, guest=True)
        live = issue("live-link", S, x)
        fixed = issue("fixed-link", T, pin)
        call("signed-before", "GET", live, 200, guest=True, assertion=verifybytes(img))
        source = asset + "/source"
        call(
            "source-stale",
            "PUT",
            source + "?filename=stale.png&expected_revision=2",
            409,
            p.png(60),
        )
        call(
            "source-field-overlap",
            "PUT",
            source + "?expected_revision=1",
            400,
            *p.form(p.png(1), {"expected_revision": "1"}),
        )
        candidates = [p.png(159), p.png(239)]
        responses = concurrent(
            2,
            lambda i, bar: call(
                f"source-race-{i}",
                "PUT",
                source + f"?filename=rev{i}.png&expected_revision=1",
                (200, 409),
                candidates[i],
                {"X-Content-SHA256": p.digest(candidates[i])},
                sync=bar,
            ),
        )
        codes = [r[0] for r in responses]
        check("one-source-won", sorted(codes) == [200, 409])
        winner = codes.index(200)
        current = call("read-winning-source", "GET", asset, 200)
        check(
            "revision-once",
            current["revision"] == 2 and current["filename"] == f"rev{winner}.png",
        )
        call("signed-dynamic-retired", "GET", live, 404, guest=True)
        call(
            "signed-pin-retained",
            "GET",
            fixed,
            200,
            guest=True,
            assertion=verifybytes(img),
        )
        call(
            "dynamic-current",
            "GET",
            readpath(x),
            200,
            assertion=verifybytes(candidates[winner]),
        )
        call(
            "pin-still-first",
            "GET",
            readpath(pin, "two"),
            200,
            assertion=verifybytes(img),
        )
        call("no-old-variation", "GET", readpath(x) + "&variation=png", 404)
        call("update-current", "PATCH", asset, 200, {"metadata": {"edition": "summer"}})
        hist = call("read-pinned-metadata", "GET", T + "/media", 200)[0]["asset"]
        check(
            "pin-frozen",
            hist["filename"] == "été.png"
            and hist["presentation"]["metadata"] == {"edition": "spring"},
        )
        generate(2)
        latest = verify_images("latest", S, "one", x, 2)
        archive = verify_images("archive", T, "two", pin, 1)
        check(
            "history-byte-stable",
            archive == first and all(first[k] != latest[k] for k in formats),
        )
        call("remove-dynamic", "DELETE", attach + "/" + x, 204)
        call("pin-blocks-delete", "DELETE", asset, 409)
        call(
            "pinned-usage",
            "GET",
            asset + "/usages",
            200,
            assertion=lambda d, r: len(d) == 1 and d[0]["id"] == pin,
        )
        call(
            "public-pin-only",
            "GET",
            readpath(pin, "two", public=True),
            200,
            guest=True,
            assertion=verifybytes(img),
        )
        call("public-withdrawn", "GET", readpath(x, public=True), 404, guest=True)
        call(
            "final-logout", "POST", "/logout", 200, assertion=verifybytes(b"signed-out")
        )
        call("after-logout", "GET", T + "/media", 401)
    p.cli("nvl:media:drain")
    p.cli("nvl:media:reconcile")
    p.cli("nvl:media:doctor")
    check("no-spool-files", not any(t.is_file() for t in (p.root / "temp").rglob("*")))
    check("no-open-jobs", count("nvl_media_jobs", "state != 'succeeded'") == 0)
    check("catalog-committed-once", count("lab_editions") == 1)

"""Exercise the Laravel Go host with synthetic files in an isolated test schema."""

import argparse
from datetime import datetime
import sys
import scenarios
import base64
import re
import ssl
import csv
import hashlib
import http.client
import json
import os
import secrets
import signal
import struct
import subprocess
import tempfile
import time
import zlib
from contextlib import contextmanager, ExitStack

from http.cookies import SimpleCookie
from pathlib import Path
from urllib.parse import parse_qs, unquote, urlparse
from transport import exchange

try:
    from jsonschema import Draft202012Validator, FormatChecker
except ImportError:
    raise SystemExit(
        "Install internal/scripts/requirements-host.txt with the host's Python interpreter"
    )

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("binary", type=Path)
parser.add_argument("--csv", type=Path)
parser.add_argument(
    "--herd",
    action="store_true",
    help="Run over HTTPS through a local nvl-media.test proxy",
)
args = parser.parse_args()
spec = json.loads(
    (Path(__file__).resolve().parents[3] / "docs/laravel-openapi.json").read_text()
)


formats = FormatChecker(formats=["uuid"])


@formats.checks("date-time", raises=ValueError)
def utc_timestamp(text):
    """Go emits RFC3339Nano in UTC. Python 3.9 accepts only 3 or 6 fractional digits."""
    if not isinstance(text, str):
        return True
    if not re.fullmatch(
        r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,9})?Z", text
    ):
        return False
    datetime.fromisoformat(text[:19])
    return True


client_spec = json.loads(
    (Path(__file__).resolve().parents[3] / "docs/client-openapi.json").read_text()
)
client_operations = {
    verb.upper() + " " + path
    for path, methods in client_spec["paths"].items()
    for verb, op in methods.items() if op.get("x-nvl-client")
}
client_observed = set()


def conform(key, status, response, data, spec=spec):
    method, path = key.split(" ", 1)
    item = spec["paths"][path][method.lower()]["responses"].get(str(status))
    if item is None:
        return "undocumented status"
    if "content" not in item:
        return "ok" if not data else "unexpected body"
    if response.getheader("Content-Type", "").split(";")[0] != "application/json":
        return "non-JSON"
    schema = dict(
        item["content"]["application/json"]["schema"], components=spec["components"]
    )
    try:
        problems = list(
            Draft202012Validator(schema, format_checker=formats).iter_errors(
                json.loads(data)
            )
        )
    except ValueError:
        return "invalid JSON"
    if problems:
        err = problems[0]
        return (
            "schema "
            + str(err.validator)
            + " keys="
            + ",".join(
                k
                for k in ("message", "error", "errors", "status", "code")
                if isinstance(err.instance, dict) and k in err.instance
            )
        )
    return "ok"


binary = args.binary.resolve()
dsn = os.environ["NVL_TEST_POSTGRES_DSN"]
url = urlparse(dsn)
if url.scheme not in ("postgres", "postgresql") or "search_path" in parse_qs(url.query):
    parser.error("Use a disposable PostgreSQL test URL without a search path")
if args.csv and args.csv.exists():
    parser.error("Supply a new CSV path")
r2_check = os.getenv("NVL_R2_CHECK")
mode = "herd" if args.herd else "direct"
host, port = ("nvl-media.test", 443) if args.herd else ("127.0.0.1", 18495)
if args.herd and not os.getenv("NVL_TEST_CLAMD"):
    parser.error("Use make herd with a disposable ClamAV fixture")
origin = "https://" + host if args.herd else f"http://{host}:{port}"

sessionkey = "base64:" + base64.b64encode(secrets.token_bytes(32)).decode()
password = secrets.token_hex(18)
digest_password = subprocess.check_output(
    [binary, "fixture-hash"],
    env=dict(os.environ, FIXTURE_PASSWORD=password, GORACE="atexit_sleep_ms=0"),
    text=True,
)
contract = json.loads(
    (Path(__file__).resolve().parents[3] / "docs/http-api.json").read_text()
)
operations = {r["method"] + " " + r["path"] for r in contract}
observed = {}
routes = {}
sslctx = ssl.create_default_context(cafile=os.getenv("HERD_CA")) if args.herd else None
if len(operations) != len(contract) or len(operations) != 21:
    raise RuntimeError("Review the API catalog and expected operations")


def digest(b):
    return hashlib.sha256(b).hexdigest()


def png(n):
    def seg(k, b):
        return struct.pack(">I", len(b)) + k + b + struct.pack(">I", zlib.crc32(k + b))

    return (
        b"\x89PNG\r\n\x1a\n"
        + seg(b"IHDR", struct.pack(">IIBBBBB", 101, 5, 8, 2, 0, 0, 0))
        + seg(b"IDAT", zlib.compress((b"\0" + bytes([n, 14, 177]) * 101) * 5))
        + seg(b"IEND", b"")
    )


def form(data, fields):
    b = (
        b'--MediaForm\r\nContent-Disposition: form-data; name="file"; filename="logo.png"\r\nContent-Type: image/png\r\n\r\n'
        + data
        + b"\r\n"
    )
    for k, v in fields.items():
        b += (
            '--MediaForm\r\nContent-Disposition: form-data; name="'
            + k
            + '"\r\n\r\n'
            + v
            + "\r\n"
        ).encode()
    return b + b"--MediaForm--\r\n", {
        "Content-Type": "multipart/form-data; boundary=MediaForm"
    }


def sql(stmt):
    return subprocess.check_output(
        ["psql", dsn, "-XAt", "-v", "ON_ERROR_STOP=1", "-c", stmt],
        text=True,
        timeout=30,
        env=dict(os.environ, PGOPTIONS="-c client_min_messages=warning"),
    ).strip()


@contextmanager
def serve(api_mode="", *, executable=None):
    with tempfile.TemporaryFile() as logs:
        proc = subprocess.Popen(
            [executable or binary, "serve", "--host", "127.0.0.1", "--port", "18495"],
            cwd=root,
            env=dict(env, FIXTURE_API_MODE=api_mode),
            stdout=logs,
            stderr=subprocess.STDOUT,
        )
        try:
            for _ in range(100):
                if proc.poll() is not None:
                    raise RuntimeError("fixture did not start")
                try:
                    c = http.client.HTTPConnection("127.0.0.1", 18495, timeout=1)
                    c.request("GET", "/", headers={"Host": host})
                    response = c.getresponse()
                    if b"NVL integration host" in response.read():
                        break
                except OSError:
                    time.sleep(0.1)
                finally:
                    c.close()
            else:
                logs.seek(0)
                raise RuntimeError("local upstream unavailable")
            yield
        finally:
            if proc.poll() is None:
                proc.send_signal(signal.SIGINT)
            try:
                proc.wait(timeout=12)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise
            logs.seek(0)
            output = logs.read()
            if b"DATA RACE" in output or b"panic:" in output or proc.returncode:
                raise RuntimeError("Go fixture failed, exit " + str(proc.returncode))


class QueueUnavailable(RuntimeError):
    pass


def cli(*args, through=""):
    # Optionally use the actual previous executable to cross-check the fixture.
    legacy = (
        os.getenv(f"NVL_TEST_{through.upper()}_HOST")
        if through in ("step4", "step5")
        else None
    )
    result = subprocess.run(
        [legacy or binary, *args],
        stdout=subprocess.PIPE,
        cwd=root,
        env=dict(env, FIXTURE_SCHEMA="" if legacy else through),
        text=True,
        timeout=25,
        stderr=subprocess.STDOUT,
    )
    if result.returncode:
        if args[0] == "queue:work" and any(
            word in result.stdout.lower() for word in ("redis", "dial unix", "q.sock")
        ):
            raise QueueUnavailable("Redis queue unavailable")
        raise RuntimeError(
            "R2 host CLI failed" if r2_check else "CLI: " + result.stdout[-700:]
        )
    return result.stdout


def empty_disk(name):
    if r2_check:
        # The controller also requires a receipt for a write on this disk.
        return subprocess.run([r2_check, name], timeout=60).returncode == 0
    return not any(p.is_file() for p in (root / name).rglob("*"))


def check(name, ok, detail=""):
    rows.append([mode, name, "pass" if ok else "fail", str(detail)])
    if not ok:
        print(mode, name, "failed", detail, flush=True)


def req(
    name,
    method,
    path,
    want,
    b=None,
    h=None,
    *,
    auth=True,
    write=True,
    csrf="origin",
    test=None,
):
    if isinstance(b, dict):
        b = json.dumps(b).encode()
        h = {"Content-Type": "application/json", **(h or {})}
    headers = {"Accept": "application/json"}
    if auth and cookies:
        headers["Cookie"] = "; ".join(k + "=" + v.value for k, v in cookies.items())
    if write:
        headers["X-Lab-Write"] = "yes"
    if csrf == "origin":
        headers["Sec-Fetch-Site"] = "same-origin"
    elif csrf == "cookie":
        headers["Cookie"] = "; ".join(k + "=" + v.value for k, v in cookies.items())
        headers["X-XSRF-TOKEN"] = unquote(cookies["XSRF-TOKEN"].value)
    headers.update(h or {})
    c = (
        http.client.HTTPSConnection(host, port, timeout=25, context=sslctx)
        if args.herd
        else http.client.HTTPConnection(host, port, timeout=25)
    )
    try:
        try:
            r = exchange(c, method, path, b, headers)
        except (ConnectionResetError, http.client.RemoteDisconnected):
            check(name, False, "upstream closed before response")
            return b""
        data = r.read()
        if path == "/" or auth:
            for v in r.headers.get_all("Set-Cookie", []):
                cookies.load(v)
        status = r.status
        good = status == want
        client = name.startswith("client/")
        if path.startswith("/media/api/"):
            operation = method + " " + path[len("/media/api") :].split("?")[0]
            key = next(
                (
                    k
                    for k in (client_operations if client else operations)
                    if re.fullmatch(re.sub(r"{[^{}]+}", "[^/]+", k), operation)
                ),
                None,
            )
            if not key:
                raise RuntimeError("unregistered operation")
            routes[name] = key
            if not name.startswith("upgrade-"):
                schema_name = "client/schema-" + name[7:] if client else "schema-" + name
                routes[schema_name] = key
                outcome = conform(key, status, r, data, client_spec if client else spec)
                check(schema_name, outcome == "ok", outcome)
        if name == "login" and good:
            session = cookies["media_fixture_session"]
            check("secure-http-only", bool(session["secure"] and session["httponly"]))
        if good and test:
            good = test(r, data)
        if good and status // 100 == 2 and name in routes and client:
            client_observed.add(routes[name])
        elif good and status // 100 == 2 and name in routes:
            observed[routes[name]] = observed.get(routes[name], 0) + 1
        check(
            name,
            good,
            "HTTP "
            + str(status)
            + " expected "
            + str(want)
            + " length "
            + str(len(data)),
        )
        if "application/json" in r.getheader("Content-Type", "") and data:
            return json.loads(data)
        return data
    finally:
        c.close()


def response_cases(asset, attachment, session, begin, part):
    # Operation/status pairs that the ordinary scenarios do not reach.
    # Reuse a real authenticated session and live records across app restarts.
    values = dict(
        owner_type="team",
        owner_id="one",
        slot="docs",
        asset=asset,
        attachment=attachment,
        session=session,
        number="1",
        label="square",
    )
    missing = "00000000-0000-4000-8000-000000000001"
    cases = list(
        csv.DictReader(
            Path(__file__)
            .with_name("response-cases.csv")
            .open(newline="", encoding="utf-8")
        )
    )
    if len({(row["operation"], row["status"]) for row in cases}) != 96:
        raise RuntimeError("Incomplete operation/status matrix")
    for mode_name in sorted({row["fixture"] for row in cases}):
        with serve("" if mode_name == "missing" else mode_name):
            client_faults = {
                "denied": (403, "forbidden"),
                "hidden": (404, "not_found"),
                "conflict": (409, "conflict"),
                "quota": (413, "limit_exceeded"),
                "unavailable": (503, "media_unavailable"),
            }
            if mode_name in client_faults:
                status, code = client_faults[mode_name]
                for operation in sorted(client_operations):
                    method, template = operation.split(" ", 1)
                    op = client_spec["paths"][template][method.lower()]
                    path = "/media/api" + template.format(job=missing, **values)
                    req(
                        f"client/{op['operationId']}-{status}", method, path, status,
                        test=lambda r, d: json.loads(d) == {"error": code}
                        and r.getheader("Cache-Control") == "private, no-store",
                    )
            for row in cases:
                if row["fixture"] != mode_name:
                    continue
                method, template = row["operation"].split(" ", 1)
                op = spec["paths"][template][method.lower()]
                label = op["operationId"]
                status = int(row["status"])
                if str(status) not in op["responses"]:
                    raise RuntimeError("Undocumented operation/status pair")
                args = values.copy()
                if mode_name == "missing":
                    args.update(owner_id="missing", asset=missing, session=missing)
                path = "/media/api" + template.format(**args)
                headers = {}
                body = {
                    "attach": {"asset_id": asset},
                    "sync": {"attachments": []},
                    "reorder": {"attachment_ids": [attachment]},
                    "issueLink": {"attachment_id": attachment, "ttl_seconds": 30},
                    "beginMultipart": begin,
                    "updateMetadata": {"tags": ["test"]},
                    "completeMultipart": {},
                }.get(label)
                if label in ("upload", "replaceSource"):
                    path += "?filename=fixture.pdf"
                    if label == "replaceSource":
                        path += "&expected_revision=2"
                    body = b"%PDF-1.6\nfixture"
                if label == "putPart":
                    body = part
                    headers["X-Content-SHA256"] = digest(part)
                req(
                    f"concurrent-{label}-{status}",
                    method,
                    path,
                    status,
                    body,
                    headers,
                    csrf="cookie",
                    test=lambda r, d: json.loads(d) == {"error": row["code"]}
                    and r.getheader("Cache-Control") == "private, no-store",
                )


def exercise():
    base = "/media/api"
    slot = base + "/owners/team/one/slots/logos"
    docs = base + "/owners/team/one/slots/docs"

    def readpath(att, slot="logos", endpoint="download"):
        return (
            "/media/"
            + endpoint
            + "?owner_type=team&owner_id=one&slot="
            + slot
            + "&attachment="
            + att
        )

    a, b = png(12), png(29)

    def exact(b):
        return lambda r, d: d == b

    previous = os.getenv("NVL_TEST_PREVIOUS_HOST")
    if previous:
        if r2_check or not Path(previous).is_absolute():
            raise RuntimeError("The version drill needs a trusted absolute path to the previous binary and local disks")
        print("Version drill using the previous binary for the initial upload and rollback read")
    with ExitStack() as servers:
        servers.enter_context(serve(executable=previous))
        req(
            "identity",
            "GET",
            "/",
            200,
            auth=False,
            test=lambda r, d: (
                b"NVL integration host" in d
                and ("nginx" in r.getheader("Server", "")) == (mode == "herd")
            ),
        )
        req("no-actor", "GET", slot, 401, auth=False)
        req(
            "login",
            "POST",
            "/login",
            200,
            h={"X-Test-Password": password},
            test=exact(b"signed-in"),
        )
        req("slot", "GET", slot, 200)
        req(
            "csrf-rejected",
            "POST",
            slot + "/uploads?filename=x.png",
            403,
            a,
            csrf=None,
            test=lambda r, d: r.getheader("X-CSRF-Error") == "token-mismatch",
        )
        req(
            "mutation-guard",
            "POST",
            slot + "/uploads?filename=x.png",
            403,
            a,
            write=False,
        )
        req(
            "scanner-rejection",
            "POST",
            docs + "/uploads?filename=rejected.pdf",
            403,
            b"%PDF-1.4\nNVL_SCAN_TEST_MARKER",
        )
        req(
            "digest-mismatch",
            "POST",
            slot + "/uploads?filename=x.png",
            409,
            a,
            {"X-Content-SHA256": digest(b)},
        )
        req(
            "form-null",
            "POST",
            slot + "/uploads",
            400,
            *form(a, {"metadata": '{"value":null}'}),
        )
        req(
            "empty-after-rejection",
            "GET",
            slot + "/media",
            200,
            test=lambda r, d: json.loads(d) == [],
        )
        data = req(
            "form-attach",
            "POST",
            slot + "/uploads",
            201,
            *form(
                a,
                {
                    "presentation": '{"tags":["herd"]}',
                    "pin_revision": "true",
                    "sha256": digest(a),
                },
            ),
        )
        aid = data["asset"]["id"]
        att = data["attachment"]["id"]
        asset = base + "/assets/" + aid
        dl = readpath(att)
        pub = readpath(att, endpoint="public")
        check(
            "pin-and-metadata",
            data["attachment"]["pinned_revision"] == 1
            and data["asset"]["presentation"]["tags"] == ["herd"],
        )
        req("cookie-xsrf", "PATCH", asset, 200, {"filename": "café.png"}, csrf="cookie")
        req("patch-null", "PATCH", asset, 400, {"metadata": {"value": None}})
        req("patch-too-long", "PATCH", asset, 413, {"metadata": {"value": "a" * 65536}})
        req(
            "dedup",
            "POST",
            slot + "/uploads?filename=reuse.png&deduplicate=true",
            201,
            a,
            test=lambda r, d: json.loads(d)["asset"]["id"] == aid,
        )
        req("pending-thumbnail", "GET", dl + "&variation=square", 404)
        check(
            "single-queued-recipe",
            sql(
                "SELECT count(*) FROM "
                + schema
                + ".nvl_media_jobs WHERE state='pending'"
            )
            == "1",
        )
        req("dispatch", "POST", "/dispatch", 200, test=exact(b"queued"))
        check(
            "queue-async",
            sql(
                "SELECT count(*) FROM "
                + schema
                + ".nvl_media_jobs WHERE state='pending'"
            )
            == "1",
        )
        if previous:
            # Hand the persisted job, bytes and session to the v1 application.
            servers.close()
            servers.enter_context(serve())
        cli("queue:work", "--stop-when-empty", "--max-time=6")
        check(
            "drain-job-completed",
            sql(
                "SELECT count(*) FROM "
                + schema
                + ".nvl_media_jobs WHERE state='succeeded'"
            )
            == "1",
        )
        req(
            "thumbnail",
            "GET",
            dl + "&variation=square",
            200,
            test=lambda r, d: (
                d[:4] == b"\x89PNG" and struct.unpack(">II", d[16:24]) == (48, 48)
            ),
        )
        req("public", "GET", pub, 200, auth=False, test=exact(a))
        etags = []
        req(
            "download",
            "GET",
            dl,
            200,
            test=lambda r, d: (
                etags.append(r.getheader("ETag"))
                or d == a
                and "logo.png" in r.getheader("Content-Disposition", "")
                and r.getheader("X-Content-Type-Options") == "nosniff"
            ),
        )
        req(
            "head",
            "HEAD",
            dl,
            200,
            h={"Range": "bytes=1-3"},
            test=lambda r, d: r.getheader("Content-Length") == str(len(a)) and not d,
        )
        # Local files seek. The S3 adapter returns a stream, so the host
        # responds with the complete verified representation on range requests.
        req(
            "range",
            "GET",
            dl,
            200 if r2_check else 206,
            h={"Range": "bytes=1-3"},
            test=exact(a if r2_check else a[1:4]),
        )
        req(
            "suffix-range",
            "GET",
            dl,
            200 if r2_check else 206,
            h={"Range": "bytes=-5"},
            test=exact(a if r2_check else a[-5:]),
        )
        req(
            "range-unsatisfiable",
            "GET",
            dl,
            200 if r2_check else 416,
            h={"Range": "bytes=9999-"},
            test=exact(a) if r2_check else None,
        )
        req(
            "stale-if-range",
            "GET",
            dl,
            200,
            h={"Range": "bytes=0-5", "If-Range": '"older"'},
            test=exact(a),
        )
        req(
            "weak-cache",
            "GET",
            dl,
            304,
            h={"If-None-Match": "W/" + etags[0]},
            test=exact(b""),
        )
        req("stale-precondition", "GET", dl, 412, h={"If-Match": '"older"'})
        # Exercise each catalog operation through the same host as the success controls.
        values = dict(
            owner_type="team",
            owner_id="one",
            slot="logos",
            asset=aid,
            attachment=att,
            session="00000000-0000-4000-8000-000000000001",
            number="1",
            label="square",
        )
        for index, op in enumerate(contract):
            path = base + op["path"].format(**values)
            method = op["method"]
            prefix = f"op-{index+1:02d}-"
            body = {} if op["mutates"] else None
            req(prefix + "unknown-query", method, path + "?unknown=1", 400, body)
            req(prefix + "no-session", method, path, 401, body, auth=False)
            if op["mutates"]:
                req(prefix + "guard", method, path, 403, body, write=False)
        for label, query, code in [
            ("zero-pad", "limit=01", 200),
            ("max", "limit=100", 200),
            ("over", "limit=101", 400),
            ("negative", "limit=-1", 400),
            ("empty", "limit=", 400),
            ("duplicate", "limit=1&limit=2", 400),
            ("bad-cursor", "after=incorrect", 400),
            ("tail", "limit=1&after=" + aid, 200),
            ("first", "limit=1", 200),
            ("extra", "limit=2&extra=1", 400),
        ]:
            req(
                "upgrade-page-" + label,
                "GET",
                base + "/assets?" + query,
                code,
                test=lambda r, data: conform("GET /assets", r.status, r, data) == "ok",
            )
        for name, url in [("actor", dl), ("public", pub)]:
            for method in ["GET", "HEAD"]:
                last = len(a) - 1
                tag = etags[0]
                for label, rng, cond, status, body in [
                    ("zero", "bytes=0-0", {}, 206, a[:1]),
                    ("last", f"bytes={last}-", {}, 206, a[-1:]),
                    ("suffix-whole", f"bytes=-{len(a)+7}", {}, 206, a),
                    ("start-length", f"bytes={len(a)}-", {}, 416, None),
                    ("satisfiable", "bytes=1-4", {"If-Range": tag}, 206, a[1:5]),
                    ("cached", "bytes=0-3", {"If-None-Match": "W/" + tag}, 304, b""),
                    ("different", "bytes=0-3", {"If-Match": '"other"'}, 412, None),
                    ("changed", "bytes=0-3", {"If-Range": '"other"'}, 200, a),
                    (
                        "unsat-if-range",
                        f"bytes={len(a)}-",
                        {"If-Range": '"other"'},
                        200,
                        a,
                    ),
                ]:
                    if status in (206, 416) and (method == "HEAD" or r2_check):
                        status, body = 200, a
                    if method == "HEAD":
                        body = b""

                    def valid(r, data):
                        if body is not None and data != body:
                            return False
                        if status == 206:
                            start = {
                                "zero": 0,
                                "last": last,
                                "suffix-whole": 0,
                                "satisfiable": 1,
                            }[label]
                            return r.getheader(
                                "Content-Range"
                            ) == f"bytes {start}-{start+len(body)-1}/{len(a)}" and r.getheader(
                                "Content-Length"
                            ) == str(
                                len(body)
                            )
                        if status == 416:
                            return r.getheader("Content-Range") == f"bytes */{len(a)}"
                        if status == 200:
                            return (
                                r.getheader("Content-Length") == str(len(a))
                                and r.getheader("ETag") == tag
                            )
                        return True

                    req(
                        f"upgrade-{name}-{method}-{label}",
                        method,
                        url,
                        status,
                        h={"Range": rng, **cond},
                        auth=name == "actor",
                        test=valid,
                    )
        # Repeat query rejection with an actual cookie token, then exercise the
        # framework and package responses separately on every mutation.
        for index, op in enumerate(contract):
            path = base + op["path"].format(**values)
            method = op["method"]
            prefix = f"strict-op-{index+1:02d}-"
            body = {} if op["mutates"] else None
            req(
                prefix + "query",
                method,
                path + "?view=compact",
                400,
                body,
                csrf="cookie",
            )
            if op["mutates"]:
                req(
                    prefix + "csrf",
                    method,
                    path,
                    403,
                    body,
                    csrf=None,
                    test=lambda r, d: r.getheader("X-CSRF-Error") == "token-mismatch"
                    and set(json.loads(d)) == {"message"},
                )
                req(
                    prefix + "guard",
                    method,
                    path,
                    403,
                    body,
                    csrf="cookie",
                    write=False,
                    test=lambda r, d: set(json.loads(d)) == {"error"},
                )

        # A failed range request must preserve the application's delivery policy.
        def range_checks(name, path, auth):
            for method in ["GET", "HEAD"]:
                for label, rng, cond, status, start, stop in [
                    ("case", "Bytes=2-5", {}, 206, 2, 6),
                    ("caps", "BYTES=2-5", {}, 206, 2, 6),
                    ("other", "items=2-5", {}, 200, 0, len(a)),
                    ("unknown", "seconds=1-2", {}, 200, 0, len(a)),
                    ("zero", "bytes=-0", {}, 416, 0, 0),
                    ("zero-pad", "bytes=-000", {}, 416, 0, 0),
                    ("policy", f"bytes={len(a)+7}-", {}, 416, 0, 0),
                    ("whole-suffix", f"bytes=-{len(a)}", {}, 206, 0, len(a)),
                    ("clamp", f"bytes={len(a)-2}-99999", {}, 206, len(a) - 2, len(a)),
                    ("zero-start", "bytes=0000-0001", {}, 206, 0, 2),
                    ("one-padded", "bytes=-001", {}, 206, len(a) - 1, len(a)),
                    ("stale", "bytes=-0", {"If-Range": '"changed"'}, 200, 0, len(a)),
                    ("conditional", "bytes=1-4", {"If-None-Match": "*"}, 304, 0, 0),
                    ("strong", "bytes=0-1", {"If-Match": '"different"'}, 412, 0, 0),
                    (
                        "no-date",
                        "bytes=2-3",
                        {"If-Range": "Thu, 01 Jan 1970 00:00:00 GMT"},
                        200,
                        0,
                        len(a),
                    ),
                ]:
                    if status in (206, 416) and (method == "HEAD" or r2_check):
                        status, start, stop = 200, 0, len(a)

                    def check_delivery(r, data):
                        if status == 416:
                            return (
                                r.getheader("Content-Range") == f"bytes */{len(a)}"
                                and r.getheader("Cache-Control") == "private, no-store"
                                and not r.getheader("Content-Disposition")
                            )
                        if status in (304, 412):
                            return not data
                        if (
                            status == 206
                            and r.getheader("Content-Range")
                            != f"bytes {start}-{stop-1}/{len(a)}"
                        ):
                            return False
                        return data == (
                            b"" if method == "HEAD" else a[start:stop]
                        ) and r.getheader("Content-Length") == str(stop - start)

                    req(
                        f"exact-range-{name}-{method}-{label}",
                        method,
                        path,
                        status,
                        h={"Range": rng, **cond},
                        auth=auth,
                        test=check_delivery,
                    )

        range_checks("actor", dl, True)
        range_checks("public", pub, False)
        # Exact byte comparisons on the current pinned original and public route.
        tag = etags[0]
        for name, url in [("actor", dl), ("public", pub)]:
            for method in ["GET", "HEAD"]:
                for key, headers, code in [
                    ("match", {"If-Match": tag}, 200),
                    ("weak", {"If-Match": "W/" + tag}, 412),
                    ("any", {"If-Match": "*"}, 200),
                    ("cached", {"If-None-Match": "*"}, 304),
                    ("comma", {"If-None-Match": '"a,b", W/' + tag}, 304),
                    ("both", {"If-Match": '"old"', "If-None-Match": tag}, 412),
                    ("stale", {"If-None-Match": '"old"'}, 200),
                    ("order", {"If-Match": tag, "If-None-Match": tag}, 304),
                    ("last", {"If-Match": '"a,b", ' + tag}, 200),
                    (
                        "range",
                        {"Range": "bytes=0-0", "If-Range": tag},
                        206 if method == "GET" and not r2_check else 200,
                    ),
                    (
                        "suffix",
                        {"Range": "bytes=-1"},
                        206 if method == "GET" and not r2_check else 200,
                    ),
                    ("weak-range", {"Range": "bytes=0-0", "If-Range": "W/" + tag}, 200),
                    (
                        "miss-range",
                        {"Range": f"bytes={len(a)}-"},
                        416 if method == "GET" and not r2_check else 200,
                    ),
                    ("cached-range", {"Range": "bytes=1-2", "If-None-Match": tag}, 304),
                ]:
                    expected = (
                        (a[-1:] if key == "suffix" else a[:1]) if code == 206 else a
                    )
                    if method == "HEAD" or code == 304:
                        expected = b""
                    req(
                        f"edge-{name}-{method}-{key}",
                        method,
                        url,
                        code,
                        h=headers,
                        auth=name == "actor",
                        test=(
                            exact(expected) if code < 400 or method == "HEAD" else None
                        ),
                    )
        req(
            "source-replace",
            "PUT",
            asset + "/source?filename=second.png&expected_revision=1",
            200,
            b,
        )
        req(
            "source-stale",
            "PUT",
            asset + "/source?filename=stale.png&expected_revision=1",
            409,
            a,
        )
        req("historical-pin", "GET", dl, 200, test=exact(a))
        req(
            "unique-asset-follows-pin",
            "GET",
            "/media/download?owner_type=team&owner_id=one&slot=logos&asset=" + aid,
            200,
            test=exact(a),
        )
        req("current-unicode", "PATCH", asset, 200, {"metadata": {"place": "Αθήνα"}})
        req(
            "pinned-media",
            "GET",
            slot + "/media",
            200,
            test=lambda r, d: json.loads(d)[0]["asset"]["filename"] == "logo.png",
        )
        req("in-use", "DELETE", asset, 409)
        link = req(
            "signed-link",
            "POST",
            slot + "/links",
            200,
            {"attachment_id": att, "ttl_seconds": 55},
        )["url"]
        req("signed-get", "GET", link, 200, auth=False, test=exact(a))
        range_checks("signed", link, False)
        req("detach", "DELETE", slot + "/attachments/" + att, 204)
        req("signed-detach", "GET", link, 404, auth=False)
        req("public-detach", "GET", pub, 404, auth=False)
        req("delete-unused", "DELETE", asset, 204)
        cli("nvl:media:drain")
        req("tombstoned", "GET", asset, 404)
        # Exercise the remaining operations with actual persisted assets.
        ids = [
            req(
                "standalone-" + str(k),
                "POST",
                slot + "/uploads?mode=asset&filename=asset.png",
                201,
                png(k),
            )["asset"]["id"]
            for k in [47, 81]
        ]
        prefix = base + "/assets/" + ids[0]
        req(
            "asset-details",
            "GET",
            prefix,
            200,
            test=lambda r, d: json.loads(d)["id"] == ids[0],
        )
        x, y = [
            req(
                "attach-" + str(i),
                "POST",
                slot + "/attachments",
                200,
                {"asset_id": idx, "pin_revision": i == 0, "position": i + 1},
            )["id"]
            for i, idx in enumerate(ids)
        ]
        req(
            "reorder-duplicate", "PUT", slot + "/order", 400, {"attachment_ids": [x, x]}
        )
        req("reorder-missing", "PUT", slot + "/order", 409, {"attachment_ids": [x]})
        req("reorder", "PUT", slot + "/order", 204, {"attachment_ids": [y, x]})
        req(
            "ordered-list",
            "GET",
            slot + "/attachments",
            200,
            test=lambda r, d: [i["id"] for i in json.loads(d)] == [y, x],
        )
        req(
            "sync",
            "PUT",
            slot + "/attachments",
            200,
            {"attachments": [{"asset_id": ids[0], "metadata": {"label": "hero"}}]},
            test=lambda r, d: len(json.loads(d)) == 1
            and json.loads(d)[0]["id"] == x
            and json.loads(d)[0]["pinned_revision"] == 1,
        )
        req("sync-removed", "GET", readpath(y), 404)
        req(
            "usages",
            "GET",
            prefix + "/usages",
            200,
            test=lambda r, d: [i["id"] for i in json.loads(d)] == [x],
        )
        p = req("page-1", "GET", base + "/assets?limit=1", 200)
        q = req("page-2", "GET", base + "/assets?limit=1&after=" + p["next"], 200)
        check(
            "exact-pagination",
            sorted([p["assets"][0]["id"], q["assets"][0]["id"]]) == sorted(ids),
        )
        req("invalid-limit", "GET", base + "/assets?limit=0", 400)
        req("invalid-recipe", "POST", prefix + "/conversions/other", 400)
        queued = req(
            "queue-square",
            "POST",
            prefix + "/conversions/square",
            202,
            test=lambda r, d: bool(json.loads(d)["job_id"]),
        )
        status = slot + "/attachments/" + x + "/conversions/" + queued["job_id"]
        library = base + "/library"
        def client(name, path, want=200, **kw):
            return req("client/" + name, "GET", path, want, **kw)

        for name, path in (("slot", slot + "/resources"), ("limits",slot + "/limits"),
                           ("job",status), ("library",library)):
            client("anonymous-" + name, path, 401, auth=False)
        limits = client("limits", slot + "/limits")
        check("client/effective", limits["max_raw_bytes"] == 4 << 20
              and limits["max_multipart_bytes"] == 4 << 20
              and limits["max_part_bytes"] == 4 << 20)
        client("limits-unknown-query", slot + "/limits?x=1", 400)
        client("resources-unknown-query", slot + "/resources?x=1", 400)
        client("tenant-override", library + "?tenant=two", 400)
        client("duplicate", library + "?limit=1&limit=1", 400)
        bad = client("typed", library + "?limit=101", 400, h={"X-Media-Errors": "detailed"})
        check("client/field", bad.get("field") == "limit" and "details" in bad)
        query = library + "?q=ASSET.png&order=name&mime=image%2Fpng&limit=1"
        first = client("first", query)
        second = client("second", query + "&after=" + first["next"])
        check("client/pagination", sorted([first["items"][0]["asset"]["id"], second["items"][0]["asset"]["id"]]) == sorted(ids))
        unused = client("unused", library + "?unused=true&q=asset.png")
        check("client/unused-only", [a["asset"]["id"] for a in unused["items"]] == [ids[1]])
        # The unattached asset has no placement, only its origin scope.
        spare = unused["items"][0]
        check("client/library-origin", [spare["owner_type"], spare["owner_id"]] == slot.split("/")[-4:-2]
              and spare["slot"] == slot.split("/")[-1])
        req("client/library-original", "GET", spare["url"], 200, test=lambda r, d: d[:4] == b"\x89PNG")
        client("wrong-owner", status.replace("/one/", "/two/"), 404)
        client("invalid", status + "?x=1", 400)
        progress = client("queued", status)
        check("client/pending", progress["state"] == "pending")
        req("queue-wake", "POST", "/dispatch", 200, test=exact(b"queued"))
        cli("queue:work", "--stop-when-empty", "--max-time=6")
        done = client("finished", status)
        check("client/ready", done == {"state":"ready", "revision":1, "label":"square"})
        resources = client("resources", slot + "/resources")
        check("client/identity", len(resources) == 1 and resources[0]["attachment"]["id"] == x)
        req("client/original", "GET", resources[0]["url"], 200, test=exact(png(47)))
        ready = client("library-ready", library + "?q=ASSET.png")
        square = [i["variations"]["square"]["url"] for i in ready["items"] if i["asset"]["id"] == ids[0]]
        req("client/library-variant", "GET", square[0], 200, test=lambda r, d: d[:4] == b"\x89PNG")
        req("client/variant", "GET", resources[0]["variations"]["square"]["url"], 200,
            test=lambda r,d: d[:4] == b"\x89PNG")
        req(
            "converted-result",
            "GET",
            readpath(x) + "&variation=square",
            200,
            test=lambda r, d: d[:4] == b"\x89PNG",
        )
        req(
            "sync-none",
            "PUT",
            slot + "/attachments",
            200,
            {"attachments": []},
            test=lambda r, d: json.loads(d) == [],
        )
        for i, idx in enumerate(ids):
            req("remove-" + str(i), "DELETE", base + "/assets/" + idx, 204)
        cli("nvl:media:drain")
        pdf = b"%PDF-1.7\n" + b"x" * 131093
        parts = [pdf[n : n + 65536] for n in range(0, len(pdf), 65536)]
        begin = {
            "filename": "manual.pdf",
            "size": len(pdf),
            "part_size": 65536,
            "ttl_seconds": 1200,
            "sha256": digest(pdf),
        }
        sid = req("begin", "POST", docs + "/multipart", 201, begin)["id"]
        sess = base + "/multipart/" + sid
        req("incomplete", "POST", sess + "/complete", 409, {"placement": {}})
        for i, k in enumerate([2, 0, 2, 1]):
            req(
                "raw-part-" + str(i + 1),
                "PUT",
                sess + "/parts/" + str(k + 1),
                200,
                parts[k],
                {"X-Content-SHA256": digest(parts[k])},
            )
        req(
            "all-received",
            "GET",
            sess,
            200,
            test=lambda r, d: sorted(json.loads(d)["received"]) == [1, 2, 3],
        )
        req(
            "invalid-completion",
            "POST",
            sess + "/complete",
            400,
            {"placement": {"locale": None}},
        )
        result = req("finish", "POST", sess + "/complete", 200, {"placement": {}})
        req(
            "replay",
            "POST",
            sess + "/complete",
            200,
            {"placement": {}},
            test=lambda r, d: json.loads(d)["asset"]["id"] == result["asset"]["id"],
        )
        req(
            "different-replay",
            "POST",
            sess + "/complete",
            409,
            {"placement": {"position": 2}},
        )
        private = result["attachment"]["id"]
        req(
            "private-denied",
            "GET",
            readpath(private, "docs", "public"),
            404,
            auth=False,
        )
        req("private-bytes", "GET", readpath(private, "docs"), 200, test=exact(pdf))
        for size in [(2 << 20) - 1, 2 << 20, (2 << 20) + 1, 3 << 20, 4 << 20]:
            doc = b"%PDF-1.6\n" + b"y" * (size - 9)
            assert len(doc) == size
            req(
                "raw-" + str(size),
                "POST",
                docs + "/uploads?filename=large.pdf&mode=asset",
                201,
                doc,
            )
        # Also exercise limits without Content-Length. The inner media
        # handler must get to observe overflow and report 413.
        for size in [(4 << 20) - 1, 4 << 20, (4 << 20) + 1]:
            doc = b"%PDF-1.6\n" + b"q" * (size - 9)
            want = 201 if size <= 4 << 20 else 413
            if size != 4 << 20:
                req(
                    "raw-" + str(size),
                    "POST",
                    docs + "/uploads?filename=edge.pdf&mode=asset",
                    want,
                    doc,
                )
            req(
                "chunked-" + str(size),
                "POST",
                docs + "/uploads?filename=edge.pdf&mode=asset",
                want,
                iter([doc[:1024], doc[1024:]]),
            )
            payload, typ = form(doc, {"mode": "asset"})
            payload = payload.replace(b"logo.png", b"large.pdf").replace(
                b"image/png", b"application/pdf"
            )
            req("form-" + str(size), "POST", docs + "/uploads", want, payload, typ)
            req(
                "form-chunked-" + str(size),
                "POST",
                docs + "/uploads",
                want,
                iter([payload]),
                typ,
            )
        big = b"%PDF-1.7\n" + b"z" * (3 << 20)
        payload, typ = form(big, {"mode": "asset"})
        payload = payload.replace(b"logo.png", b"large.pdf").replace(
            b"image/png", b"application/pdf"
        )
        req("form-3m", "POST", docs + "/uploads", 201, payload, typ)
        req(
            "replace-3m",
            "PUT",
            base
            + "/assets/"
            + result["asset"]["id"]
            + "/source?filename=updated.pdf&expected_revision=1",
            200,
            big,
        )
        largeid = req(
            "large-part-begin",
            "POST",
            docs + "/multipart",
            201,
            dict(begin, size=len(big), sha256=digest(big), part_size=4 << 20),
        )["id"]
        req(
            "large-part",
            "PUT",
            base + "/multipart/" + largeid + "/parts/1",
            200,
            big,
            {"X-Content-SHA256": digest(big)},
        )
        req("large-part-abort", "DELETE", base + "/multipart/" + largeid, 204)
        other = req("abort-begin", "POST", docs + "/multipart", 201, begin)["id"]
        req("abort", "DELETE", base + "/multipart/" + other, 204)
        req(
            "aborted-part",
            "PUT",
            base + "/multipart/" + other + "/parts/1",
            409,
            parts[0],
            {"X-Content-SHA256": digest(parts[0])},
        )
        cli("nvl:media:reconcile")
        check("no-residual-temp", not list((root / "temp").iterdir()))
        check("stage-cleanup", empty_disk("parts"))
        check(
            "purge-originals-and-derivatives",
            empty_disk("pub"),
        )
        check(
            "all-live-confirmed",
            sql(
                "SELECT count(*) FROM "
                + schema
                + ".nvl_media_objects WHERE state='live' AND (NOT write_confirmed OR length(expected_sha256)<>64)"
            )
            == "0",
        )
    response_cases(result["asset"]["id"], private, sid, begin, parts[0])
    with serve(executable=previous):
        req(
            "restart-persistent-download",
            "GET",
            readpath(private, "docs"),
            200,
            test=exact(big),
        )

        req("restart-session", "GET", slot, 200)
        req("logout", "POST", "/logout", 200, test=exact(b"signed-out"))
        req("after-logout", "GET", slot, 401)
        check("all-operations", set(observed) == operations)


rows = []
try:
    schema = "media_host_" + secrets.token_hex(7)
    sql("CREATE SCHEMA " + schema)
    try:
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            env = dict(
                os.environ,
                FIXTURE_ORIGIN=origin,
                FIXTURE_CATALOG="",
                LAB_ROOT=tmp,
                APP_KEY=sessionkey,
                FIXTURE_HASH=digest_password,
                LAB_DSN=dsn + ("&" if url.query else "?") + "search_path=" + schema,
                LAB_ACCESS=secrets.token_hex(24),
                GORACE="atexit_sleep_ms=0",
            )
            cookies = SimpleCookie()
            check(
                "upgrade-legacy-three",
                "3 migrations ran" in cli("migrate", "--force", through="step3"),
            )

            def dbcheck(query):
                return sql("SET search_path TO " + schema + "; " + query).splitlines()[
                    -1
                ]

            def failed(*args):
                return (
                    subprocess.run(
                        [binary, *args],
                        cwd=root,
                        env=env,
                        stdout=subprocess.DEVNULL,
                        stderr=subprocess.DEVNULL,
                        timeout=25,
                    ).returncode
                    != 0
                )

            check(
                "upgrade-legacy-ledger",
                dbcheck("SELECT count(*) FROM migrations") == "3",
            )
            check("upgrade-doctor-before", failed("nvl:media:doctor"))
            stamp = "2038-01-19T03:14:07.999999999+05:45"
            uid = "00000000-0000-4000-8000-000000000033"
            zero = "0001-01-01T00:00:00Z"
            job = json.dumps(
                dict(
                    ID=uid,
                    State="pending",
                    RunAt=stamp,
                    LeaseUntil=zero,
                    Attempts=0,
                    MaxAttempts=3,
                )
            )
            upload = json.dumps(
                dict(ID=uid, State="completing", ExpiresAt=stamp, LeaseUntil=stamp)
            )
            dbcheck(
                f"INSERT INTO nvl_media_jobs VALUES ('{uid}','pending','{stamp}','{zero}','{job}')"
            )
            dbcheck(
                f"INSERT INTO nvl_media_upload_sessions VALUES ('{uid}','{stamp}','{upload.replace(stamp,'invalid')}')"
            )
            check("upgrade-invalid-fails", failed("migrate", "--force"))
            check(
                "upgrade-rollback-atomic",
                dbcheck(
                    "SELECT (SELECT count(*) FROM migrations)=3 AND NOT EXISTS (SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND column_name='run_at_ns')"
                )
                == "t",
            )
            dbcheck(f"UPDATE nvl_media_upload_sessions SET payload='{upload}'::jsonb")
            result = cli("migrate", "--force", through="step4")
            check("upgrade-one-upgrade", bool(re.search("1 migration", result)))
            check(
                "upgrade-four-recorded",
                dbcheck("SELECT count(*)=4 AND max(batch)=2 FROM migrations") == "t",
            )
            check(
                "migrate",
                dbcheck(
                    "SELECT count(*) FROM migrations WHERE migration='2026_12_20_000002_nvl_media_deadlines'"
                )
                == "1",
            )

            def precise(table, field):
                return (
                    dbcheck(
                        f"SELECT {field}='2038-01-18T21:29:07.999999Z'::timestamptz AND {field}_ns=999 FROM {table}"
                    )
                    == "t"
                )

            check("upgrade-jobs-exact", precise("nvl_media_jobs", "run_at"))
            check(
                "upgrade-sessions-exact",
                precise("nvl_media_upload_sessions", "expires_at")
                and precise("nvl_media_upload_sessions", "lease_until"),
            )
            check(
                "upgrade-all-indexes",
                dbcheck(
                    "SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname IN ('nvl_media_pending_run','nvl_media_running_lease','nvl_media_active_expiry')"
                )
                == "3",
            )
            check(
                "upgrade-payload-preserved",
                dbcheck(
                    f"SELECT j.payload='{job}'::jsonb AND u.payload='{upload}'::jsonb FROM nvl_media_jobs j JOIN nvl_media_upload_sessions u USING(id)"
                )
                == "t",
            )
            dbcheck(
                f"""INSERT INTO nvl_media_objects
                (disk,object_key,state,created_at,not_before,attempts)
                VALUES ('priv','old-fixture','protected','{zero}','{stamp}',0)"""
            )
            # Keep each alternate four-step ledger independent. Never mutate the main run.
            main_dsn = env["LAB_DSN"]
            for variant in ["nullable", "quoted", "index", "normal"]:
                scratch = "media_host_" + secrets.token_hex(7)
                sql("CREATE SCHEMA " + scratch)
                try:
                    env["LAB_DSN"] = main_dsn.replace(
                        "search_path=" + schema, "search_path=" + scratch
                    )
                    cli("migrate", "--force", through="step4")

                    def runsql(stmt):
                        return sql(
                            "SET search_path TO " + scratch + "; " + stmt
                        ).splitlines()[-1]

                    check(
                        "indexes-" + variant + "-old",
                        runsql("SELECT count(*) FROM migrations") == "4",
                    )
                    runsql(
                        """INSERT INTO nvl_media_objects (disk,object_key,state,created_at,not_before,attempts,write_confirmed)
                              VALUES ('priv','old-fixture','staging','2025-01-01','2026-01-01',0,true)"""
                    )
                    if variant == "nullable":
                        runsql(
                            "ALTER TABLE nvl_media_objects ADD COLUMN not_before_ns smallint"
                        )
                    elif variant == "quoted":
                        env["LAB_DSN"] += "&quote_all_identifiers=on"
                    elif variant == "index":
                        runsql(
                            "CREATE VIEW nvl_media_active_ready AS SELECT 1 AS marker"
                        )
                    blocked = failed("migrate", "--force")
                    count = runsql("SELECT count(*) FROM migrations")
                    if variant == "nullable":
                        usable = blocked and count == "4"
                        if not blocked:
                            usable = (
                                runsql(
                                    "SELECT not_before_ns IS NOT DISTINCT FROM 0 FROM nvl_media_objects WHERE object_key='old-fixture'"
                                )
                                == "t"
                            )
                        note = (
                            "blocked"
                            if blocked
                            else "ledger "
                            + count
                            + " legacy deadline valid "
                            + str(usable)
                        )
                        if not args.herd and not blocked:
                            note += " doctor failed " + str(failed("nvl:media:doctor"))
                        check("indexes-nullable-safe", usable, note)
                        if blocked:
                            runsql(
                                "ALTER TABLE nvl_media_objects DROP COLUMN not_before_ns"
                            )
                    elif variant == "index":
                        check("indexes-collision-blocked", blocked and count == "4")
                        check(
                            "indexes-collision-rollback",
                            runsql(
                                "SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='nvl_media_objects' AND column_name='not_before_ns'"
                            )
                            == "0",
                        )
                        runsql("DROP VIEW nvl_media_active_ready")
                    else:
                        check(
                            "indexes-" + variant + "-migrate",
                            not blocked and count == "7",
                            "ledger " + count,
                        )
                    env["LAB_DSN"] = main_dsn.replace(
                        "search_path=" + schema, "search_path=" + scratch
                    )
                    cli("migrate", "--force")
                    check(
                        "indexes-" + variant + "-retry-ledger",
                        runsql("SELECT count(*) FROM migrations") == "7",
                    )
                    check(
                        "indexes-" + variant + "-retry-data",
                        runsql(
                            "SELECT count(*) FROM nvl_media_objects WHERE write_confirmed AND (not_before,not_before_ns)<=('2026-01-01',0)"
                        )
                        == "1",
                    )
                finally:
                    env["LAB_DSN"] = main_dsn
                    sql("DROP SCHEMA " + scratch + " CASCADE")
            check("precision-doctor-before", failed("nvl:media:doctor"))
            result = cli("migrate", "--force", through="step5")
            check("precision-one-upgrade", bool(re.search("1 migration", result)))
            check(
                "precision-ledger",
                dbcheck(
                    "SELECT count(*)=5 AND max(batch)=3 AND bool_or(migration='2026_12_20_000003_nvl_media_journal_precision') FROM migrations"
                )
                == "t",
            )
            check(
                "precision-preserve-journal",
                dbcheck(
                    f"SELECT not_before_ns=0 AND not_before='{stamp}'::timestamptz AND state='protected' FROM nvl_media_objects WHERE object_key='old-fixture'"
                )
                == "t",
            )
            check(
                "precision-indexes",
                dbcheck(
                    "SELECT count(*) FROM pg_indexes WHERE schemaname=current_schema() AND indexname IN ('nvl_media_confirmed_due','nvl_media_active_ready')"
                )
                == "2",
            )
            # Emulate a database that recorded step five despite drift.
            dbcheck(
                "ALTER TABLE nvl_media_objects ALTER COLUMN not_before_ns DROP NOT NULL, ALTER COLUMN not_before_ns SET DEFAULT 9"
            )
            dbcheck(
                "UPDATE nvl_media_objects SET not_before_ns=NULL WHERE object_key='old-fixture'"
            )
            check("constraints-doctor-drift", failed("nvl:media:doctor"))
            check("constraints-unsafe-default", failed("migrate", "--force"))
            check(
                "constraints-failed-ledger", dbcheck("SELECT count(*) FROM migrations") == "5"
            )
            dbcheck(
                "ALTER TABLE nvl_media_objects ALTER COLUMN not_before_ns DROP DEFAULT"
            )
            check("constraints-doctor-nullable", failed("nvl:media:doctor"))
            result = cli("migrate", "--force")
            check("constraints-one-upgrade", bool(re.search("2 migrations", result)))
            check(
                "constraints-ledger",
                dbcheck(
                    "SELECT count(*)=7 AND max(batch)=4 AND bool_or(migration='2026_12_20_000004_nvl_media_journal_constraints') AND bool_or(migration='2026_12_22_000000_nvl_media_placeholders') FROM migrations"
                )
                == "t",
            )
            check(
                "constraints-repaired-deadline",
                dbcheck(
                    f"SELECT not_before_ns=0 AND not_before='{stamp}'::timestamptz FROM nvl_media_objects WHERE object_key='old-fixture'"
                )
                == "t",
            )
            dbcheck(
                "DELETE FROM nvl_media_objects WHERE object_key='old-fixture' AND disk='priv'"
            )
            check(
                "idempotent-migrate",
                "No pending migrations" in cli("migrate", "--force"),
            )
            check("doctor", "repository: true" in cli("nvl:media:doctor"))
            check(
                "upgrade-idempotent-data",
                precise("nvl_media_jobs", "run_at")
                and precise("nvl_media_upload_sessions", "expires_at"),
            )
            dbcheck(
                f"DELETE FROM nvl_media_jobs WHERE id='{uid}'; DELETE FROM nvl_media_upload_sessions WHERE id='{uid}'"
            )
            exercise()
    finally:
        sql("DROP SCHEMA " + schema + " CASCADE")
    # Keep baseline and catalog schemas separate. Both use the same tested host.
    scenarios.run(sys.modules[__name__])
finally:
    if args.csv:
        with args.csv.open("x", newline="") as f:
            out = csv.writer(f)
            out.writerow(["route", "case", "outcome", "observation", "operation"])
            out.writerows(r + [routes.get(r[1], "")] for r in rows)
    print(len(rows), "checks,", sum(x[2] == "fail" for x in rows), "failures")
print(len(observed), "operations", sorted(operations - set(observed)))
declared = {
    (method.upper() + " " + path, code)
    for path, methods in spec["paths"].items()
    for method, operation in methods.items()
    for code in operation["responses"]
}
received = {
    (routes[name], detail.split()[1])
    for _, name, outcome, detail in rows
    if not name.startswith(("catalog/", "client/"))
    and name in routes
    and outcome == "pass"
    and detail.startswith("HTTP ")
}
if declared != received or len(declared) != 182:
    raise SystemExit(
        f"Response coverage changed. Missing {declared - received}, extra {received - declared}"
    )
print(len(received), "operation/status pairs")
# Pin each check by name and endpoint, so removing one cannot pass silently.
with Path(__file__).with_name("checks.csv").open(newline="", encoding="utf-8") as file:
    expected = {row["case"]: row["operation"] for row in csv.DictReader(file)}
actual = {
    row[1]: routes.get(row[1], "") for row in rows if not row[1].startswith(("catalog/", "client/"))
}
extra = [r for r in rows if r[1].startswith("client/")]
print(len(extra), "client checks,", len(client_observed), "additional operations")
with Path(__file__).with_name("client-checks.csv").open(newline="", encoding="utf-8") as file:
    client_expected = {row["case"]: row["operation"] for row in csv.DictReader(file)}
client_declared = {
    (verb.upper() + " " + path, code)
    for path, methods in client_spec["paths"].items()
    for verb, op in methods.items() if op.get("x-nvl-client")
    for code in op["responses"]
}
client_received = {
    (routes[name], detail.split()[1])
    for _, name, outcome, detail in extra
    if name in routes and outcome == "pass" and detail.startswith("HTTP ")
}
if len(client_declared) != 32 or client_declared != client_received:
    raise SystemExit(f"Client response coverage changed. Missing {client_declared - client_received}")
print(len(client_received), "additional operation/status pairs")
if (len(extra) != 90 or len(client_expected) != 90
        or {r[1]: routes.get(r[1], "") for r in extra} != client_expected
        or client_observed != client_operations or len(client_operations) != 4):
    raise SystemExit("Client check coverage changed")
if actual != expected or len(expected) != 831 or len(rows) != len(expected) + 424 + len(extra):
    raise SystemExit(
        f"Unexpected check list. Missing {set(expected)-set(actual)}, extra {set(actual)-set(expected)}"
    )
if any(r[2] != "pass" for r in rows) or set(observed) != operations:
    raise SystemExit(1)

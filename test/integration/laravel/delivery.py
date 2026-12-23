"""Exercise file delivery for the catalog host without recording grants, URLs or tags."""
import http.client


def verify(p, record, stage, label, url, expected, originals):
    length = len(expected)
    stream = bool(p.r2_check)
    mime = "image/" + label
    missing = '"earlier"'

    def request(name, method, headers, want, body=None, span=None):
        client = (
            http.client.HTTPSConnection(p.host, p.port, context=p.sslctx, timeout=30)
            if p.args.herd
            else http.client.HTTPConnection(p.host, p.port, timeout=30)
        )
        problems = []
        try:
            client.request(method, url, headers=headers)
            r = client.getresponse()
            data = r.read()
            actual = r.status
            etag = r.getheader("ETag", "")
            if actual != want:
                problems.append("status")
            if body is not None and data != body:
                problems.append("content")
            if r.getheader("Content-Range") != span:
                problems.append("content-range")
            if want in (200, 206):
                if r.getheader("Content-Type") != mime:
                    problems.append("mime")
                if not etag.startswith('"') or not etag.endswith('"'):
                    problems.append("entity-tag")
                if method == "HEAD" and r.getheader("Content-Length") != str(length):
                    problems.append("head-length")
                if "no-store" not in r.getheader("Cache-Control", ""):
                    problems.append("cache")
            if name == "head":
                if stage == "original":
                    originals[label] = etag
                elif (stage == "archive") != (etag == originals[label]):
                    problems.append("revision-tag")
            elif want in (200, 206, 304) and etag != tag:
                problems.append("tag-changed")
            if want == 416 and (etag or r.getheader("Content-Disposition") or "no-store" not in r.getheader("Cache-Control", "")):
                problems.append("range-error-headers")
        finally:
            client.close()
        record(
            f"delivery/{stage}/{label}/{name}", not problems,
            method + " public variation", actual, str(want), len(data), " ".join(problems)
        )
        return etag

    tag = request("head", "HEAD", {}, 200, b"")
    request("head-range", "HEAD", {"Range":"bytes=0-6"}, 200, b"")
    request("fresh", "GET", {"If-None-Match":tag}, 304, b"")
    request("weak-list", "GET", {"If-None-Match":missing + ", W/" + tag}, 304, b"")
    request("precondition-order", "GET", {"If-Match":missing, "If-None-Match":tag}, 412, b"")
    request("weak-only", "GET", {"If-Match":"W/" + tag}, 412, b"")
    request("changed", "GET", {"If-None-Match":missing}, 200, expected)
    request("stale-range", "GET", {"If-Range":missing, "Range":"bytes=1-7"}, 200, expected)
    request("fresh-range", "GET", {"If-Range":tag, "Range":"bytes=1-7"}, 200 if stream else 206,
            expected if stream else expected[1:8], None if stream else f"bytes 1-7/{length}")
    request("suffix", "GET", {"Range":"ByTeS=-5"}, 200 if stream else 206,
            expected if stream else expected[-5:], None if stream else f"bytes {length-5}-{length-1}/{length}")
    request("empty-suffix", "GET", {"Range":"bytes=-0"}, 200 if stream else 416,
            expected if stream else None, None if stream else f"bytes */{length}")
    request("overshoot", "GET", {"Range":f"bytes={length}-"}, 200 if stream else 416,
            expected if stream else None, None if stream else f"bytes */{length}")

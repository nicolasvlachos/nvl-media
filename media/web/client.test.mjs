import { test } from "node:test";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createMediaClient, MediaError } from "./media.mjs";
const spec = JSON.parse(
  await readFile(new URL("../../docs/client-openapi.json", import.meta.url)),
);
const cases = Object.entries(spec.paths).flatMap(([path, ops]) =>
  Object.entries(ops).map(([method, op]) => ({ path, method, op })),
);

for (const { path, method, op } of cases)
  test(op.operationId, async () => {
    let called = 0;
    const args = {};
    for (const p of op.parameters)
      if (p.required) args[p.name] = p.name === "number" ? 2 : "a_9";
    const query = op.parameters.filter((p) => p["x-nvl-required-unless-form"]);
    for (const p of query) args[p.name] = 1;
    const content = op.requestBody?.content;
    if (content)
      args.body = content["application/json"] ? { x: true } : new Blob(["abc"]);
    const client = createMediaClient("/media/api", {
      headers: () => ({ "X-Token": "secret" }),
      fetch: async (url, init) => {
        called++;
        assert.equal(
          url,
          "/media/api" +
            path.replace(/{(\w+)}/g, (_, n) => args[n]) +
            (query.length ? "?" + query.map((p) => p.name + "=1") : ""),
        );
        assert.equal(init.method, method.toUpperCase());
        assert.equal(init.credentials, "same-origin");
        assert.equal(init.redirect, "error");
        assert.equal(init.headers.get("X-Token"), "secret");
        assert.equal(init.headers.get("X-Media-Errors"), "detailed");
        if (args["X-Content-SHA256"])
          assert.equal(init.headers.get("X-Content-SHA256"), "a_9");
        if (content?.["application/json"])
          assert.deepEqual(JSON.parse(init.body), args.body);
        else assert.equal(init.body, args.body);
        return op.responses[204]
          ? new Response(null, { status: 204 })
          : Response.json({ ok: true });
      },
    });
    assert.deepEqual(
      await client[op.operationId](args),
      op.responses[204] ? undefined : { ok: true },
    );
    assert.equal(called, 1);
  });
test("untrusted paths and missing inputs never fetch", async () => {
  for (const bad of ["//host/x", "/a/../x", "https://host", "/a?x=1"])
    assert.throws(() => createMediaClient(bad));
  const c = createMediaClient("/a", {
    fetch() {
      assert.fail("unexpected request");
    },
  });
  for (const asset of ["..", "", ".", undefined, "a/b"])
    await assert.rejects(c.readAsset({ asset }), TypeError);
  await assert.rejects(
    c.putPart({ number: 1, session: "a", body: new Blob() }),
    TypeError,
  );
  await assert.rejects(
    c.upload({ owner_type: "t", owner_id: "i", slot: "s" }),
    TypeError,
  );
});
test("query encoding, signal, detailed errors, no retry", async () => {
  let count = 0;
  const signal = new AbortController().signal;
  const c = createMediaClient("/api", {
    fetch: async (url, o) => {
      count++;
      assert.equal(
        new URL(url, "https://example.test").searchParams.get("q"),
        "a+b & ß",
      );
      assert.match(url, /unused=false/);
      assert.equal(o.signal, signal);
      return Response.json(
        {
          error: "invalid_request",
          field: "limit",
          details: { reason: "invalid_value" },
        },
        { status: 400 },
      );
    },
  });
  await assert.rejects(
    c.searchLibrary({ q: "a+b & ß", unused: false, signal }),
    (e) =>
      e instanceof MediaError &&
      e.status === 400 &&
      e.code === "invalid_request" &&
      e.field === "limit" &&
      e.details.reason === "invalid_value",
  );
  assert.equal(count, 1);
});
test("browser forms retain their boundary and non-JSON failures are safe", async () => {
  const body = new FormData();
  body.append("file", new Blob(["data"]), "a.jpg");
  const c = createMediaClient("/api", {
    fetch: async (url, o) => {
      assert.equal(o.headers.has("content-type"), false);
      assert.equal(o.body, body);
      return new Response("private upstream text", { status: 502 });
    },
  });
  await assert.rejects(
    c.upload({ owner_type: "t", owner_id: "i", slot: "s", body }),
    (e) =>
      e instanceof MediaError &&
      e.status === 502 &&
      !e.message.includes("private"),
  );
});
test("file uploads infer a filename, explicit names and forms keep precedence", async () => {
  const seen = [];
  const c = createMediaClient("/api", {
    fetch: async (url, opts) => {
      seen.push(
        new URL(url, "https://example.test").searchParams.get("filename"),
      );
      return Response.json({});
    },
  });
  const args = {
    owner_type: "team",
    owner_id: "one",
    slot: "gallery",
    body: new File(["abc"], "a+b café.jpg"),
  };
  await c.upload(args);
  await c.upload({ ...args, filename: "manual.jpg" });
  await c.upload({
    ...args,
    "Content-Disposition": "attachment; filename=demo.jpg",
  });
  const form = new FormData();
  form.set("file", args.body);
  await c.upload({ ...args, body: form });
  assert.deepEqual(seen, ["a+b café.jpg", "manual.jpg", null, null]);
});
test("source replacement never sends a request without a revision", async () => {
  const calls = [];
  const client = createMediaClient("/m", {
    fetch: async (url) => {
      calls.push(url);
      return Response.json({});
    },
  });
  const form = new FormData();
  for (const body of [new Blob(["x"]), new File(["x"], "x.png"), form])
    await assert.rejects(client.replaceSource({ asset: "a", body }), {
      name: "TypeError",
      message: "Missing expected_revision",
    });
  assert.equal(calls.length, 0);
  await client.replaceSource({ asset: "a", expected_revision: 2, body: form });
  form.set("expected_revision", "3");
  await client.replaceSource({ asset: "a", body: form });
  assert.deepEqual(calls, [
    "/m/assets/a/source?expected_revision=2",
    "/m/assets/a/source",
  ]);
});

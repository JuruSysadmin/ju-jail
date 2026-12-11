import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { once } from "node:events";
import type { IncomingMessage, ServerResponse } from "node:http";
import { createServer } from "node:http";
import { Readable, Writable } from "node:stream";
import { pipeline } from "node:stream/promises";
import type { TestContext } from "node:test";
import test from "node:test";
import type { ErrorKind } from "../src/index.js";
import { JuJailError, Sandbox } from "../src/index.js";

const id = `j${"a".repeat(26)}`;
const instance = `/v1/sandboxes/${id}`;
const snapshot = { id, state: "ready", expires_at: "2035-11-12T08:00:00Z" };
const streamPath = `${instance}/files/stream`;

function json(data: object, status = 200): Response {
  return Response.json(data, { status });
}

function problem(code: string, status: number): Response {
  return new Response(
    JSON.stringify({
      type: `urn:ju-jail:problem:${code}`,
      title: code,
      status,
      code,
      request_id: "request-1",
    }),
    { status, headers: { "Content-Type": "application/problem+json" } },
  );
}

function hasKind(kind: ErrorKind, detail?: string) {
  return (error: unknown): boolean =>
    error instanceof JuJailError &&
    error.kind === kind &&
    (detail === undefined || error.code === detail);
}

test("creates with an explicit or generated key, queries and never replays a mutation", async () => {
  const seen: Request[] = [];
  const fake: typeof fetch = async (input, init) => {
    const req = new Request(input, init);
    seen.push(req);
    return json(snapshot, req.method === "POST" ? 201 : 200);
  };
  const created = await Sandbox.create({
    fetch: fake,
    ttlSeconds: 40,
    idempotencyKey: "same-request",
  });
  const inspected = await Sandbox.get(id, { fetch: fake });
  await Sandbox.create({ fetch: fake });
  assert.equal(created.id, id);
  assert.equal(created.expiresAt, snapshot.expires_at);
  assert.equal(inspected.state, "ready");
  const [post, get, automatic] = seen;
  assert(post && get && automatic);
  assert.deepEqual(await post.json(), { profile: "offline", ttl_seconds: 40 });
  assert.equal(post.headers.get("Idempotency-Key"), "same-request");
  assert.equal(post.url, "http://127.0.0.1:8080/v1/sandboxes");
  assert.equal(get.url, `http://127.0.0.1:8080${instance}`);
  assert.match(
    automatic.headers.get("Idempotency-Key") ?? "",
    /^[0-9a-f-]{36}$/,
  );
  assert.equal(seen.length, 3);
});

test("decodes confirmed nonzero exit status, stdout and stderr without inserting a shell", async () => {
  const signal = new AbortController();
  const fake: typeof fetch = async (input, init) => {
    const req = new Request(input, init);
    if (req.method === "GET") return json(snapshot);
    assert.equal(new URL(req.url).pathname, `${instance}/exec`);
    assert.equal(req.method, "POST");
    assert.deepEqual(await req.json(), {
      path: "/bin/program",
      args: ["x; y"],
      dir: "/workspace",
      env: [{ name: "LANG", value: "C" }],
      timeout_ns: 250_000_000,
    });
    return json({
      exit_code: 17,
      stdout: Buffer.from([0x00, 0xff, 0x61]).toString("base64"),
      stderr: Buffer.from("warning").toString("base64"),
    });
  };
  const sandbox = await Sandbox.get(id, { fetch: fake });
  const result = await sandbox.runCommand("/bin/program", ["x; y"], {
    cwd: "/workspace",
    timeoutMs: 250,
    env: [{ name: "LANG", value: "C" }],
    signal: signal.signal,
  });
  assert.deepEqual(result, {
    exitCode: 17,
    stdout: Buffer.from([0, 255, 97]),
    stderr: Buffer.from("warning"),
  });
});

test("writes text and reads exact binary bytes; a pending stop requires an explicit repeat", async () => {
  let stops = 0;
  const fake: typeof fetch = async (input, init) => {
    const req = new Request(input, init);
    const url = new URL(req.url);
    if (url.pathname === instance && req.method === "GET")
      return json(snapshot);
    if (req.method === "DELETE") {
      stops++;
      return stops === 1
        ? new Response(null, { status: 202, headers: { "Retry-After": "1" } })
        : new Response(null, { status: 204 });
    }
    assert.equal(url.pathname, `${instance}/files`);
    assert.equal(url.searchParams.get("path"), "data/a + b.bin");
    if (req.method === "PUT") {
      assert.equal(req.headers.get("Content-Type"), "application/octet-stream");
      assert.equal(await req.text(), "ação");
      return new Response(null, { status: 204 });
    }
    return new Response(Buffer.from([0, 255, 3]), {
      headers: { "Content-Type": "application/octet-stream" },
    });
  };
  const sandbox = await Sandbox.get(id, { fetch: fake });
  await sandbox.writeFile("data/a + b.bin", "ação");
  assert.deepEqual(
    await sandbox.readFile("data/a + b.bin"),
    Buffer.from([0, 255, 3]),
  );
  await assert.rejects(
    sandbox.stop(),
    (error) =>
      error instanceof JuJailError &&
      error.kind === "cleanup_pending" &&
      error.retryAfterSeconds === 1,
  );
  assert.equal(stops, 1);
  await sandbox.stop();
  assert.equal(stops, 2);
});

test("preserves problem codes, correlation and indeterminate creation key", async () => {
  const cases = [
    ["capacity", 503, "capacity"],
    ["not_found", 404, "not_found"],
    ["deadline_exceeded", 504, "timeout"],
    ["canceled", 408, "cancelled"],
    ["size_limit", 413, "limit"],
    ["outcome_unknown", 502, "indeterminate"],
    ["guest_transport", 502, "transport"],
    ["file_integrity", 409, "protocol"],
    ["idempotency_conflict", 409, "http"],
  ] as const;
  for (const [code, status, kind] of cases) {
    await assert.rejects(
      Sandbox.create({
        fetch: async () => problem(code, status),
        idempotencyKey: "stable-key",
      }),
      (error) =>
        error instanceof JuJailError &&
        error.kind === kind &&
        error.code === code &&
        error.requestId === "request-1" &&
        error.status === status &&
        error.idempotencyKey === "stable-key" &&
        error.outcomeUnknown === (kind === "indeterminate"),
    );
  }
  let calls = 0;
  await assert.rejects(
    Sandbox.create({
      fetch: async () => {
        calls++;
        throw new Error("socket closed");
      },
      idempotencyKey: "stable-key",
    }),
    (error) =>
      error instanceof JuJailError &&
      error.kind === "transport" &&
      error.outcomeUnknown &&
      error.idempotencyKey === "stable-key",
  );
  assert.equal(calls, 1);
});

test("rejects invalid statuses, bodies and external destinations", async () => {
  for (const baseUrl of [
    "http://example.org",
    "https://127.0.0.1",
    "http://user@localhost:8000",
    "http://localhost/base",
  ]) {
    await assert.rejects(Sandbox.get(id, { baseUrl }), TypeError);
  }
  await assert.rejects(
    Sandbox.get(id, {
      fetch: async () => json({ ...snapshot, state: "invented" }),
    }),
    hasKind("protocol"),
  );
  await assert.rejects(
    Sandbox.create({ fetch: async () => json(snapshot, 202) }),
    hasKind("protocol"),
  );
  await assert.rejects(
    Sandbox.get(id, {
      fetch: async () => new Response("<html>", { status: 503 }),
    }),
    hasKind("protocol"),
  );
  await assert.rejects(
    Sandbox.get(id, {
      fetch: async () =>
        new Response("{oops", {
          headers: { "Content-Type": "application/json" },
        }),
    }),
    hasKind("protocol"),
  );
  const sandbox = await Sandbox.get(id, {
    fetch: async (input) =>
      String(input).endsWith("/exec")
        ? json({ exit_code: 0, stdout: "??" })
        : json(snapshot),
  });
  await assert.rejects(sandbox.runCommand("/bin/echo"), hasKind("protocol"));
});

test("pre-aborted mutation sends nothing and is not indeterminate", async () => {
  const stop = new AbortController();
  stop.abort();
  let sent = 0;
  await assert.rejects(
    Sandbox.create({
      signal: stop.signal,
      fetch: async () => {
        sent++;
        return json(snapshot, 201);
      },
    }),
    (error) =>
      error instanceof JuJailError &&
      error.kind === "cancelled" &&
      !error.outcomeUnknown,
  );
  assert.equal(sent, 0);
});

async function localServer(
  t: TestContext,
  handler: (
    request: IncomingMessage,
    response: ServerResponse,
  ) => void | Promise<void>,
): Promise<string> {
  const server = createServer((request, response) => {
    Promise.resolve()
      .then(() => handler(request, response))
      .catch((cause: unknown) =>
        response.destroy(
          cause instanceof Error ? cause : new Error("fixture error"),
        ),
      );
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(async () => {
    server.close();
    server.closeAllConnections();
    await once(server, "close");
  });
  const address = server.address();
  assert(address && typeof address !== "string");
  return `http://127.0.0.1:${address.port}`;
}

function sendSnapshot(response: ServerResponse): void {
  response.writeHead(200, { "Content-Type": "application/json" });
  response.end(JSON.stringify(snapshot));
}

const totalBytes = 30 * 1024 * 1024;
const chunkSize = 64 * 1024;

function* fixture(): IterableIterator<Buffer> {
  for (let offset = 0; offset < totalBytes; offset += chunkSize) {
    yield Buffer.alloc(chunkSize, (offset / chunkSize) % 251);
  }
}

test("streams 30 MiB both ways and verifies the real HTTP trailer", async (t) => {
  const expected = createHash("sha256");
  for (const chunk of fixture()) expected.update(chunk);
  const digest = expected.digest("hex");
  let uploaded = 0;
  let uploadedDigest = "";
  const baseUrl = await localServer(t, async (req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    if (url.pathname === instance) {
      sendSnapshot(res);
      return;
    }
    assert.equal(url.pathname, streamPath);
    assert.equal(url.searchParams.get("path"), "project/a #.bin");
    if (req.method === "PUT") {
      assert.equal(req.headers["transfer-encoding"], "chunked");
      const hash = createHash("sha256");
      for await (const chunk of req) {
        assert(Buffer.isBuffer(chunk));
        uploaded += chunk.length;
        hash.update(chunk);
      }
      uploadedDigest = hash.digest("hex");
      res.writeHead(204).end();
    } else {
      res.writeHead(200, {
        "Content-Type": "application/octet-stream",
        Trailer: "Ju-Jail-Result",
      });
      res.addTrailers({ "Ju-Jail-Result": "ok" });
      await pipeline(Readable.from(fixture()), res);
    }
  });
  const sandbox = await Sandbox.get(id, { baseUrl });
  await sandbox.upload("project/a #.bin", Readable.from(fixture()));
  assert.equal(uploaded, totalBytes);
  assert.equal(uploadedDigest, digest);

  let downloaded = 0;
  const hash = createHash("sha256");
  await sandbox.download(
    "project/a #.bin",
    new Writable({
      write(chunk, _encoding, done) {
        assert(Buffer.isBuffer(chunk));
        downloaded += chunk.length;
        hash.update(chunk);
        done();
      },
    }),
  );
  assert.equal(downloaded, totalBytes);
  assert.equal(hash.digest("hex"), digest);
});

test("rejects missing and negative trailers, accepts Web streams for small binary transfers", async (t) => {
  const baseUrl = await localServer(t, async (req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    if (url.pathname === instance) {
      sendSnapshot(res);
      return;
    }
    if (req.method === "PUT") {
      const parts: Buffer[] = [];
      for await (const chunk of req) {
        assert(Buffer.isBuffer(chunk));
        parts.push(chunk);
      }
      assert.deepEqual(Buffer.concat(parts), Buffer.from([0, 0xff]));
      res.writeHead(204).end();
      return;
    }
    res.writeHead(200, {
      "Content-Type": "application/octet-stream",
      Trailer: "Ju-Jail-Result",
    });
    const path = url.searchParams.get("path");
    if (path === "bad") res.addTrailers({ "Ju-Jail-Result": "file_integrity" });
    if (path === "ok") res.addTrailers({ "Ju-Jail-Result": "ok" });
    res.end(Buffer.from([0, 0xff]));
  });
  const sandbox = await Sandbox.get(id, { baseUrl });
  await sandbox.upload(
    "ok",
    new ReadableStream({
      start(controller) {
        controller.enqueue(Uint8Array.of(0, 255));
        controller.close();
      },
    }),
  );
  const output: Uint8Array[] = [];
  await sandbox.download(
    "ok",
    new WritableStream({
      write(chunk) {
        output.push(chunk);
      },
    }),
  );
  assert.deepEqual(Buffer.concat(output), Buffer.from([0, 255]));
  for (const path of ["bad", "missing"]) {
    await assert.rejects(
      sandbox.download(
        path,
        new Writable({
          write(_chunk, _encoding, done) {
            done();
          },
        }),
      ),
      hasKind("protocol", path === "bad" ? "file_integrity" : undefined),
    );
  }
});

test("cancels a download after its first chunk and applies the HTTP deadline to a stalled response", async (t) => {
  const baseUrl = await localServer(t, (req, res) => {
    const url = new URL(req.url ?? "/", "http://127.0.0.1");
    if (url.pathname === instance) {
      sendSnapshot(res);
      return;
    }
    if (url.searchParams.get("path") === "stall") return;
    res.writeHead(200, {
      "Content-Type": "application/octet-stream",
      Trailer: "Ju-Jail-Result",
    });
    res.write("started");
  });
  const sandbox = await Sandbox.get(id, { baseUrl });
  const controller = new AbortController();
  await assert.rejects(
    sandbox.download(
      "cancel",
      new Writable({
        write(_chunk, _encoding, done) {
          controller.abort();
          done();
        },
      }),
      { signal: controller.signal },
    ),
    hasKind("cancelled"),
  );
  // Configure the watchdog only after the first healthy connection exists.
  const bounded = await Sandbox.get(id, { baseUrl, timeoutMs: 1000 });
  await assert.rejects(bounded.readFile("stall"), hasKind("timeout"));
});

test("an early upload rejection closes a pending source and retains a known result", async (t) => {
  const baseUrl = await localServer(t, async (req, res) => {
    if (req.method === "GET") {
      sendSnapshot(res);
      return;
    }
    await once(req, "data");
    const rejection = problem("size_limit", 413);
    res.writeHead(413, { "Content-Type": "application/problem+json" });
    res.end(await rejection.text());
  });
  const sandbox = await Sandbox.get(id, { baseUrl, timeoutMs: 3000 });
  let destroyed = false;
  const source = new Readable({
    read() {},
    destroy(err, done) {
      destroyed = true;
      done(err);
    },
  });
  source.push(Buffer.alloc(chunkSize));
  await assert.rejects(
    sandbox.upload("proof.bin", source),
    (error) =>
      error instanceof JuJailError &&
      error.kind === "limit" &&
      error.code === "size_limit" &&
      !error.outcomeUnknown,
  );
  assert(destroyed);
});

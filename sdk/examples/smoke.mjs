import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { Readable, Writable } from "node:stream";
import { JuJailError, Sandbox } from "../dist/index.js";

const baseUrl = process.argv[2];
if (!baseUrl || process.getuid?.() === 0) {
  throw new Error(
    "Run the SDK smoke with a loopback base URL as a non-root user",
  );
}

const options = { baseUrl, ttlSeconds: 60 };
const sandbox = await Sandbox.create(options);
try {
  const script = "printf 'sdk stdout\\n'; printf 'sdk stderr\\n' >&2; exit 7\n";
  await sandbox.writeFile("sdk-smoke.sh", script);
  const result = await sandbox.runCommand("/bin/sh", [
    "/run/ju-jail-files/workspace/sdk-smoke.sh",
  ]);
  assert.equal(result.exitCode, 7);
  assert.equal(result.stdout.toString(), "sdk stdout\n");
  assert.equal(result.stderr.toString(), "sdk stderr\n");

  const expectedBytes = 30 * 1024 * 1024;
  const chunk = Buffer.alloc(64 * 1024);
  for (let i = 0; i < chunk.length; i++) chunk[i] = i % 251;
  const expectedHash = createHash("sha256");
  function* source() {
    for (let offset = 0; offset < expectedBytes; offset += chunk.length) {
      expectedHash.update(chunk);
      yield chunk;
    }
  }
  await sandbox.upload(
    "proof.bin",
    Readable.from(source(), { objectMode: false }),
  );
  const actualHash = createHash("sha256");
  let actualBytes = 0;
  await sandbox.download(
    "proof.bin",
    new Writable({
      write(data, _encoding, done) {
        actualHash.update(data);
        actualBytes += data.length;
        done();
      },
    }),
  );
  assert.equal(actualBytes, expectedBytes);
  const digest = expectedHash.digest("hex");
  assert.equal(actualHash.digest("hex"), digest);
  const guestHash = await sandbox.runCommand("/usr/bin/sha256sum", [
    "/run/ju-jail-files/workspace/proof.bin",
  ]);
  assert.equal(guestHash.exitCode, 0);
  assert.equal(guestHash.stdout.toString().split(" ", 1)[0], digest);

  const controller = new AbortController();
  await assert.rejects(
    sandbox.download(
      "proof.bin",
      new Writable({
        write(_data, _encoding, done) {
          controller.abort();
          done();
        },
      }),
      { signal: controller.signal },
    ),
    (error) => error instanceof JuJailError && error.kind === "cancelled",
  );
  console.log(
    "SDK command, 30 MiB transfer, SHA-256 and cancellation verified",
  );
} finally {
  await sandbox.stop();
}

const replacement = await Sandbox.create(options);
try {
  assert.notEqual(replacement.id, sandbox.id);
  await assert.rejects(
    replacement.readFile("proof.bin"),
    (error) => error instanceof JuJailError && error.kind === "not_found",
  );
  console.log("SDK admission slot reused and replacement workspace verified");
} finally {
  await replacement.stop();
}

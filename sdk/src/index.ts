import { randomUUID } from "node:crypto";
import type { ErrorKind } from "./errors.js";
import { isRecord, JuJailError, parseJSON, retryAfter } from "./errors.js";
import type { operations, paths } from "./generated/openapi.js";
import type {
  DownloadDestination,
  FileContents,
  UploadSource,
} from "./streams.js";
import { downloadStream, uploadStream } from "./streams.js";
import type { ClientOptions, RequestOptions } from "./transport.js";
import {
  expectMedia,
  expectStatus,
  responseBytes,
  Transport,
} from "./transport.js";

export type {
  ClientOptions,
  DownloadDestination,
  ErrorKind,
  FileContents,
  RequestOptions,
  UploadSource,
};
export { JuJailError };

type WireCreate =
  operations["createSandbox"]["requestBody"]["content"]["application/json"];
type WireSandbox =
  operations["getSandbox"]["responses"][200]["content"]["application/json"];
type WireCommand =
  operations["executeSandboxCommand"]["requestBody"]["content"]["application/json"];
type WireResult =
  operations["executeSandboxCommand"]["responses"][200]["content"]["application/json"];

const collection = "/v1/sandboxes" satisfies keyof paths;
const instance = "/v1/sandboxes/{id}" satisfies keyof paths;
const execPath = "/v1/sandboxes/{id}/exec" satisfies keyof paths;
const files = "/v1/sandboxes/{id}/files" satisfies keyof paths;
const streams = "/v1/sandboxes/{id}/files/stream" satisfies keyof paths;
const octetStream = "application/octet-stream";

export type SandboxState = WireSandbox["state"];

export interface CreateOptions extends RequestOptions {
  readonly profile?: WireCreate["profile"];
  readonly ttlSeconds?: number;
  readonly idempotencyKey?: string;
}

export interface CommandOptions extends RequestOptions {
  readonly cwd?: WireCommand["dir"];
  readonly env?: WireCommand["env"];
  /** Guest execution timeout in milliseconds, independent of the HTTP deadline. */
  readonly timeoutMs?: number;
}

export interface CommandResult {
  readonly exitCode: WireResult["exit_code"];
  readonly stdout: Buffer;
  readonly stderr: Buffer;
}

const states = {
  ready: true,
  closing: true,
  released: true,
} satisfies Record<SandboxState, true>;

function isWireSandbox(value: unknown): value is WireSandbox {
  return (
    isRecord(value) &&
    typeof value.id === "string" &&
    value.id.length > 0 &&
    typeof value.state === "string" &&
    Object.hasOwn(states, value.state) &&
    (value.expires_at === undefined ||
      (typeof value.expires_at === "string" &&
        Number.isFinite(Date.parse(value.expires_at))))
  );
}

function isWireResult(value: unknown): value is WireResult {
  return (
    isRecord(value) &&
    typeof value.exit_code === "number" &&
    Number.isSafeInteger(value.exit_code) &&
    (value.stdout === undefined || typeof value.stdout === "string") &&
    (value.stderr === undefined || typeof value.stderr === "string")
  );
}

function decodedOutput(value: string | undefined): Buffer {
  if (value === undefined) return Buffer.alloc(0);
  const decoded = Buffer.from(value, "base64");
  if (decoded.toString("base64") !== value) {
    throw new JuJailError("protocol", "Invalid Base64 command output");
  }
  return decoded;
}

function withID(
  route: typeof instance | typeof execPath | typeof files | typeof streams,
  id: string,
): string {
  if (id === "" || id === "." || id === "..")
    throw new TypeError("Expected an opaque sandbox ID");
  return route.replace("{id}", encodeURIComponent(id));
}

function fileURL(
  route: typeof files | typeof streams,
  id: string,
  path: string,
): string {
  return `${withID(route, id)}?${new URLSearchParams({ path })}`;
}

async function sandboxResponse(
  transport: Transport,
  path: string,
  init: RequestInit,
  status: number,
  signal: AbortSignal,
): Promise<WireSandbox> {
  const response = await transport.fetch(path, init, signal);
  await expectStatus(response, status);
  await expectMedia(response, "application/json");
  const value = parseJSON(await responseBytes(response));
  if (!isWireSandbox(value))
    throw new JuJailError("protocol", "Invalid sandbox response");
  return value;
}

/** A server-side handle backed by the local Runtime. State describes the last snapshot. */
export class Sandbox {
  readonly id: string;
  readonly state: SandboxState;
  readonly expiresAt: string | undefined;
  readonly #transport: Transport;

  private constructor(transport: Transport, snapshot: WireSandbox) {
    this.#transport = transport;
    this.id = snapshot.id;
    this.state = snapshot.state;
    this.expiresAt = snapshot.expires_at;
  }

  static async create(
    options: CreateOptions & ClientOptions = {},
  ): Promise<Sandbox> {
    const transport = new Transport(options);
    const key = options.idempotencyKey ?? randomUUID();
    const body: WireCreate = {
      profile: options.profile ?? "offline",
      ...(options.ttlSeconds !== undefined && {
        ttl_seconds: options.ttlSeconds,
      }),
    };
    const snapshot = await transport.run(
      options,
      { mutable: true, idempotencyKey: key },
      (signal) =>
        sandboxResponse(
          transport,
          collection,
          {
            method: "POST",
            headers: {
              "Content-Type": "application/json",
              "Idempotency-Key": key,
            },
            body: JSON.stringify(body),
          },
          201,
          signal,
        ),
    );
    return new Sandbox(transport, snapshot);
  }

  static async get(
    id: string,
    options: RequestOptions & ClientOptions = {},
  ): Promise<Sandbox> {
    const transport = new Transport(options);
    const path = withID(instance, id);
    const snapshot = await transport.run(options, {}, (signal) =>
      sandboxResponse(transport, path, { method: "GET" }, 200, signal),
    );
    if (snapshot.id !== id)
      throw new JuJailError(
        "protocol",
        "Ju-Jail returned a different sandbox ID",
      );
    return new Sandbox(transport, snapshot);
  }

  async runCommand(
    executable: string,
    args: readonly string[] = [],
    options: CommandOptions = {},
  ): Promise<CommandResult> {
    const timeout =
      options.timeoutMs === undefined
        ? undefined
        : options.timeoutMs * 1_000_000;
    if (timeout !== undefined && !Number.isSafeInteger(timeout)) {
      throw new RangeError(
        "Command timeout must be representable in integer nanoseconds",
      );
    }
    const body: WireCommand = {
      path: executable,
      args: [...args],
      ...(options.cwd !== undefined && { dir: options.cwd }),
      ...(options.env !== undefined && { env: options.env }),
      ...(timeout !== undefined && { timeout_ns: timeout }),
    };
    const path = withID(execPath, this.id);
    return this.#transport.run(options, { mutable: true }, async (signal) => {
      const response = await this.#transport.fetch(
        path,
        {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        },
        signal,
      );
      await expectStatus(response, 200);
      await expectMedia(response, "application/json");
      const result = parseJSON(await responseBytes(response));
      if (!isWireResult(result))
        throw new JuJailError("protocol", "Invalid command result");
      return {
        exitCode: result.exit_code,
        stdout: decodedOutput(result.stdout),
        stderr: decodedOutput(result.stderr),
      };
    });
  }

  async writeFile(
    path: string,
    contents: FileContents,
    options: RequestOptions = {},
  ): Promise<void> {
    const url = fileURL(files, this.id, path);
    const body =
      typeof contents === "string" ? contents : Uint8Array.from(contents);
    await this.#transport.run(options, { mutable: true }, async (signal) => {
      const response = await this.#transport.fetch(
        url,
        {
          method: "PUT",
          headers: { "Content-Type": octetStream },
          body,
        },
        signal,
      );
      await expectStatus(response, 204);
    });
  }

  async readFile(path: string, options: RequestOptions = {}): Promise<Buffer> {
    const url = fileURL(files, this.id, path);
    return this.#transport.run(options, {}, async (signal) => {
      const response = await this.#transport.fetch(
        url,
        { method: "GET" },
        signal,
      );
      await expectStatus(response, 200);
      await expectMedia(response, octetStream);
      return responseBytes(response);
    });
  }

  async upload(
    path: string,
    source: UploadSource,
    options: RequestOptions = {},
  ): Promise<void> {
    const url = new URL(fileURL(streams, this.id, path), this.#transport.base);
    return this.#transport.run(options, { mutable: true }, (signal) =>
      uploadStream(url, source, signal),
    );
  }

  async download(
    path: string,
    destination: DownloadDestination,
    options: RequestOptions = {},
  ): Promise<void> {
    const url = new URL(fileURL(streams, this.id, path), this.#transport.base);
    return this.#transport.run(options, {}, (signal) =>
      downloadStream(url, destination, signal),
    );
  }

  async stop(options: RequestOptions = {}): Promise<void> {
    const url = withID(instance, this.id);
    return this.#transport.run(options, { mutable: true }, async (signal) => {
      const response = await this.#transport.fetch(
        url,
        { method: "DELETE" },
        signal,
      );
      if (response.status === 202) {
        const requestId = response.headers.get("x-request-id");
        const seconds = retryAfter(response.headers.get("retry-after"));
        await response.body?.cancel();
        throw new JuJailError(
          "cleanup_pending",
          "Sandbox cleanup is still pending",
          {
            status: 202,
            ...(requestId !== null && { requestId }),
            ...(seconds !== undefined && { retryAfterSeconds: seconds }),
          },
        );
      }
      await expectStatus(response, 204);
    });
  }
}

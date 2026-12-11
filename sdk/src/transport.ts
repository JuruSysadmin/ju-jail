import { JuJailError, mediaType, problemError, retryAfter } from "./errors.js";

export interface ClientOptions {
  /** The Phase 8 API stays on loopback. Defaults to http://127.0.0.1:8080. */
  readonly baseUrl?: string | URL;
  /** HTTP deadline in milliseconds, including streaming. Defaults to 135000. */
  readonly timeoutMs?: number;
  /** Optional replacement for fetch on JSON and small-file operations. */
  readonly fetch?: typeof globalThis.fetch;
}

export interface RequestOptions {
  readonly signal?: AbortSignal;
}

interface Operation {
  readonly mutable?: boolean;
  readonly idempotencyKey?: string;
}

const responseLimit = 256 * 1024;

function localBase(input: string | URL = "http://127.0.0.1:8080"): URL {
  const url = new URL(input);
  if (url.hostname === "localhost") url.hostname = "127.0.0.1";
  if (
    url.protocol !== "http:" ||
    !/^(?:127(?:\.\d{1,3}){3}|\[::1\])$/.test(url.hostname) ||
    url.username ||
    url.password ||
    url.pathname !== "/" ||
    url.search ||
    url.hash
  ) {
    throw new TypeError(
      "baseUrl must be a loopback HTTP origin, with no credentials or path",
    );
  }
  return url;
}

export class Transport {
  readonly base: URL;
  readonly #timeoutMs: number;
  readonly #fetch: typeof globalThis.fetch;

  constructor(opts: ClientOptions) {
    this.base = localBase(opts.baseUrl);
    this.#timeoutMs = opts.timeoutMs ?? 135_000;
    if (
      !Number.isSafeInteger(this.#timeoutMs) ||
      this.#timeoutMs < 1 ||
      this.#timeoutMs > 2_147_483_647
    ) {
      throw new RangeError(
        "timeoutMs must be a positive integer within Node's timer range",
      );
    }
    this.#fetch = opts.fetch ?? globalThis.fetch;
  }

  async run<T>(
    opts: RequestOptions,
    operation: Operation,
    request: (signal: AbortSignal) => Promise<T>,
  ): Promise<T> {
    const timeout = AbortSignal.timeout(this.#timeoutMs);
    const signal = opts.signal
      ? AbortSignal.any([opts.signal, timeout])
      : timeout;
    let submitted = false;
    try {
      signal.throwIfAborted();
      submitted = true;
      return await request(signal);
    } catch (cause) {
      const previous = cause instanceof JuJailError ? cause : undefined;
      const potentiallyApplied = submitted && operation.mutable === true;
      const metadata = {
        ...(operation.idempotencyKey !== undefined && {
          idempotencyKey: operation.idempotencyKey,
        }),
        cause,
      };
      if (
        signal.aborted &&
        (!previous ||
          (previous.kind === "transport" && previous.code === undefined))
      ) {
        const timedOut = timeout.aborted && signal.reason === timeout.reason;
        throw new JuJailError(
          timedOut ? "timeout" : "cancelled",
          timedOut ? "HTTP deadline exceeded" : "Operation cancelled",
          {
            ...metadata,
            outcomeUnknown: potentiallyApplied,
          },
        );
      }
      if (previous) {
        throw new JuJailError(previous.kind, previous.message, {
          ...metadata,
          ...(previous.code !== undefined && { code: previous.code }),
          ...(previous.status !== undefined && { status: previous.status }),
          ...(previous.requestId !== undefined && {
            requestId: previous.requestId,
          }),
          ...(previous.retryAfterSeconds !== undefined && {
            retryAfterSeconds: previous.retryAfterSeconds,
          }),
          outcomeUnknown:
            previous.outcomeUnknown ||
            (potentiallyApplied &&
              previous.code === undefined &&
              (previous.kind === "protocol" || previous.kind === "transport")),
        });
      }
      throw new JuJailError("transport", "Connection to Ju-Jail failed", {
        ...metadata,
        outcomeUnknown: potentiallyApplied,
      });
    }
  }

  async fetch(
    path: string,
    init: RequestInit,
    signal: AbortSignal,
  ): Promise<Response> {
    return this.#fetch(new URL(path, this.base), {
      ...init,
      signal,
      redirect: "manual",
    });
  }
}

export async function boundedBody(
  source: AsyncIterable<Uint8Array>,
): Promise<Buffer> {
  let bytes = 0;
  const chunks: Uint8Array[] = [];
  for await (const chunk of source) {
    bytes += chunk.byteLength;
    if (bytes > responseLimit) {
      throw new JuJailError(
        "protocol",
        "Ju-Jail response exceeded the buffered response limit",
      );
    }
    chunks.push(chunk);
  }
  return Buffer.concat(chunks, bytes);
}

export async function responseBytes(response: Response): Promise<Buffer> {
  return response.body ? boundedBody(response.body) : Buffer.alloc(0);
}

export async function expectStatus(
  response: Response,
  expected: number,
): Promise<void> {
  if (response.status === expected) return;
  if (response.status >= 200 && response.status < 300) {
    await response.body?.cancel();
    throw new JuJailError(
      "protocol",
      `Unexpected HTTP ${response.status} from Ju-Jail`,
      { status: response.status },
    );
  }
  throw problemError(
    response.status,
    mediaType(response.headers.get("content-type")),
    await responseBytes(response),
    response.headers.get("x-request-id") ?? undefined,
    retryAfter(response.headers.get("retry-after")),
  );
}

export async function expectMedia(
  response: Response,
  expected: string,
): Promise<void> {
  if (mediaType(response.headers.get("content-type")) === expected) return;
  await response.body?.cancel();
  throw new JuJailError("protocol", `Expected ${expected} from Ju-Jail`, {
    status: response.status,
  });
}

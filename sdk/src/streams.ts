import type { ClientRequest, IncomingMessage } from "node:http";
import { request } from "node:http";
import { Readable, Writable } from "node:stream";
import { pipeline } from "node:stream/promises";
import type { ReadableStream, WritableStream } from "node:stream/web";
import {
  JuJailError,
  kindForCode,
  mediaType,
  problemError,
  retryAfter,
} from "./errors.js";
import { boundedBody } from "./transport.js";

export type FileContents = string | Uint8Array;
export type UploadSource = FileContents | Readable | ReadableStream<Uint8Array>;
export type DownloadDestination = Writable | WritableStream<Uint8Array>;

const octetStream = "application/octet-stream";
const resultTrailer = "ju-jail-result";

function openRequest(
  url: URL,
  method: "GET" | "PUT",
  signal: AbortSignal,
  headers: Record<string, string>,
): { outgoing: ClientRequest; incoming: Promise<IncomingMessage> } {
  const outgoing = request(url, { method, headers, signal, agent: false });
  const incoming = new Promise<IncomingMessage>((resolve, reject) => {
    outgoing.once("response", resolve);
    outgoing.on("error", reject);
  });
  return { outgoing, incoming };
}

async function streamResponse(
  response: IncomingMessage,
  expected: number,
): Promise<void> {
  const status = response.statusCode ?? 0;
  if (status === expected) return;
  if (status < 300) {
    throw new JuJailError(
      "protocol",
      `Unexpected HTTP ${status} from Ju-Jail`,
      { status },
    );
  }
  const correlation = response.headers["x-request-id"];
  throw problemError(
    status,
    mediaType(response.headers["content-type"]),
    await boundedBody(response),
    typeof correlation === "string" ? correlation : undefined,
    retryAfter(response.headers["retry-after"]),
  );
}

export async function uploadStream(
  url: URL,
  input: UploadSource,
  signal: AbortSignal,
): Promise<void> {
  const headers: Record<string, string> = { "Content-Type": octetStream };
  let source: Readable;
  if (typeof input === "string" || input instanceof Uint8Array) {
    headers["Content-Length"] = String(
      typeof input === "string" ? Buffer.byteLength(input) : input.byteLength,
    );
    source = Readable.from([input], { objectMode: false });
  } else {
    source = input instanceof Readable ? input : Readable.fromWeb(input);
  }

  const { outgoing, incoming } = openRequest(url, "PUT", signal, headers);
  // A server may send a typed limit error before the last request chunk.
  // Observe the response and keep an observer on the pipeline immediately.
  const sent = pipeline(source, outgoing, { signal }).then(
    () => ({ ok: true as const }),
    (cause: unknown) => ({ ok: false as const, cause }),
  );
  try {
    const response = await incoming;
    await streamResponse(response, 204);
    await boundedBody(response);
    const result = await sent;
    if (!result.ok) throw result.cause;
  } finally {
    outgoing.destroy();
    await sent;
  }
}

export async function downloadStream(
  url: URL,
  target: DownloadDestination,
  signal: AbortSignal,
): Promise<void> {
  const { outgoing, incoming } = openRequest(url, "GET", signal, {
    Accept: octetStream,
  });
  outgoing.end();
  try {
    const response = await incoming;
    await streamResponse(response, 200);
    if (mediaType(response.headers["content-type"]) !== octetStream) {
      throw new JuJailError(
        "protocol",
        "Expected a binary download from Ju-Jail",
        { status: 200 },
      );
    }

    // Node closes the destination at EOF or on a stream failure. The caller
    // should only publish a local file after we validate the trailer.
    const destination =
      target instanceof Writable ? target : Writable.fromWeb(target);
    await pipeline(response, destination, { signal });
    const result = response.trailers[resultTrailer];
    if (result === "ok") return;
    if (typeof result === "string" && result !== "") {
      throw new JuJailError(
        kindForCode(result),
        "Ju-Jail did not verify the download",
        { code: result, status: 200 },
      );
    }
    throw new JuJailError(
      "protocol",
      "Missing Ju-Jail download integrity trailer",
      { status: 200 },
    );
  } finally {
    outgoing.destroy();
  }
}

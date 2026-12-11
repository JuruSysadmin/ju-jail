import type { components } from "./generated/openapi.js";

export type ErrorKind =
  | "capacity"
  | "not_found"
  | "timeout"
  | "cancelled"
  | "limit"
  | "indeterminate"
  | "transport"
  | "cleanup_pending"
  | "protocol"
  | "http";

type Problem = components["schemas"]["Problem"];

export interface ErrorDetails {
  readonly code?: string;
  readonly status?: number;
  readonly requestId?: string;
  readonly retryAfterSeconds?: number;
  readonly idempotencyKey?: string;
  readonly outcomeUnknown?: boolean;
  readonly cause?: unknown;
}

export class JuJailError extends Error {
  override readonly name = "JuJailError";
  readonly kind: ErrorKind;
  readonly code: string | undefined;
  readonly status: number | undefined;
  readonly requestId: string | undefined;
  readonly retryAfterSeconds: number | undefined;
  readonly idempotencyKey: string | undefined;
  readonly outcomeUnknown: boolean;

  constructor(kind: ErrorKind, message: string, details: ErrorDetails = {}) {
    super(message, { cause: details.cause });
    this.kind = kind;
    this.code = details.code;
    this.status = details.status;
    this.requestId = details.requestId;
    this.retryAfterSeconds = details.retryAfterSeconds;
    this.idempotencyKey = details.idempotencyKey;
    this.outcomeUnknown = details.outcomeUnknown ?? kind === "indeterminate";
  }
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function isProblem(value: unknown): value is Problem {
  return (
    isRecord(value) &&
    typeof value.type === "string" &&
    typeof value.title === "string" &&
    typeof value.status === "number" &&
    typeof value.code === "string" &&
    typeof value.request_id === "string"
  );
}

export function mediaType(value: string | null | undefined): string {
  return value?.split(";", 1)[0]?.trim().toLowerCase() ?? "";
}

export function parseJSON(data: Uint8Array): unknown {
  try {
    const parsed: unknown = JSON.parse(Buffer.from(data).toString("utf8"));
    return parsed;
  } catch (cause) {
    throw new JuJailError("protocol", "Invalid JSON response from Ju-Jail", {
      cause,
    });
  }
}

export function retryAfter(
  value: string | null | undefined,
): number | undefined {
  if (!value || !/^\d+$/.test(value)) return undefined;
  const seconds = Number(value);
  return Number.isSafeInteger(seconds) ? seconds : undefined;
}

export function problemError(
  status: number,
  contentType: string,
  body: Uint8Array,
  requestId: string | undefined,
  retryAfterSeconds: number | undefined,
): JuJailError {
  const responseDetails = {
    status,
    ...(requestId !== undefined && { requestId }),
    ...(retryAfterSeconds !== undefined && { retryAfterSeconds }),
  };
  if (contentType !== "application/problem+json") {
    return new JuJailError(
      "protocol",
      `Expected a Ju-Jail problem response, got HTTP ${status}`,
      responseDetails,
    );
  }
  let value: unknown;
  try {
    value = parseJSON(body);
  } catch (cause) {
    return new JuJailError("protocol", "Invalid Ju-Jail problem response", {
      ...responseDetails,
      cause,
    });
  }
  if (!isProblem(value) || value.status !== status) {
    return new JuJailError(
      "protocol",
      "Invalid Ju-Jail problem response",
      responseDetails,
    );
  }
  return new JuJailError(kindForCode(value.code), value.title, {
    ...responseDetails,
    code: value.code,
    requestId: value.request_id,
  });
}

export function kindForCode(code: string): ErrorKind {
  switch (code) {
    case "capacity":
      return "capacity";
    case "not_found":
    case "sandbox_closed":
      return "not_found";
    case "deadline_exceeded":
      return "timeout";
    case "canceled":
      return "cancelled";
    case "size_limit":
    case "request_limit":
    case "storage_quota":
    case "output_limit":
      return "limit";
    case "outcome_unknown":
      return "indeterminate";
    case "guest_transport":
      return "transport";
    case "file_integrity":
      return "protocol";
    default:
      return "http";
  }
}

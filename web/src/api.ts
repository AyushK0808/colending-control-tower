// Typed client for the control tower API.
//
// The session lives in an HttpOnly cookie, so there is no token to hold here
// and nothing for page script to leak. Every request is same-origin with
// credentials, and the server remains the sole authority on what a role may
// do — the `can` map exists so the UI can avoid offering a button the server
// will refuse, not to decide anything.

export type Role = "operator" | "approver" | "auditor";
export type Permission = "read" | "act" | "approve" | "close";

export interface Identity {
  user_id: string;
  display_name: string;
  role: Role;
}

export interface Session {
  user: Identity;
  expires_at?: string;
  can: Partial<Record<Permission, boolean>>;
}

export interface AuditEntry {
  seq: number;
  occurred_at: string;
  actor: string;
  action: string;
  subject_type: string;
  subject_id: string;
  reason: string;
  prev_hash: string;
  hash: string;
  before_state: unknown;
  after_state: unknown;
}

export interface ChainVerification {
  chain_id: string;
  rows: number;
  ok: boolean;
  break_at_seq?: number;
  detail?: string;
}

export class ApiError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  let res: Response;
  try {
    res = await fetch(path, {
      credentials: "same-origin",
      ...init,
      headers: { Accept: "application/json", ...(init?.headers ?? {}) },
    });
  } catch {
    throw new ApiError(0, "the server is unreachable");
  }

  const body = await res.text();
  let parsed: unknown = null;
  if (body) {
    try {
      parsed = JSON.parse(body);
    } catch {
      throw new ApiError(res.status, "the server returned a malformed response");
    }
  }

  if (!res.ok) {
    const message =
      parsed && typeof parsed === "object" && "error" in parsed
        ? String((parsed as { error: unknown }).error)
        : `request failed (${res.status})`;
    throw new ApiError(res.status, message);
  }
  return parsed as T;
}

function postJSON<T>(path: string, payload: unknown): Promise<T> {
  return request<T>(path, {
    method: "POST",
    // The server requires this content type on state-changing requests. A
    // cross-site form cannot set it, which together with the SameSite=Strict
    // session cookie is the CSRF defence.
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  });
}

export const api = {
  me: () => request<Session>("/api/auth/me"),

  login: (user_id: string, password: string) =>
    postJSON<Session>("/api/auth/login", { user_id, password }),

  logout: () => postJSON<{ status: string }>("/api/auth/logout", {}),

  users: () => request<{ users: Identity[] }>("/api/users"),

  audit: () => request<{ entries: AuditEntry[]; limit: number }>("/api/audit"),

  verifyChain: () => request<ChainVerification>("/api/audit/verify"),
};

/** Formats a timestamp for display: seconds precision, no locale surprises. */
export function formatTs(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  const p = (n: number) => String(n).padStart(2, "0");
  return (
    `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ` +
    `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`
  );
}

/** Abbreviates a hash for display. The full value is always available on hover. */
export function shortHash(hash: string): string {
  return hash.length > 12 ? hash.slice(0, 12) : hash;
}

/**
 * Formats rupees with Indian digit grouping — ₹8,43,29,110.00, not ₹84,329,110.00.
 * Lakh and crore separators are what this product's users actually read.
 */
export function formatINR(amount: number): string {
  return new Intl.NumberFormat("en-IN", {
    style: "currency",
    currency: "INR",
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
  }).format(amount);
}

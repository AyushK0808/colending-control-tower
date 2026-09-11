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

export interface LedgerBatch {
  batch_key: string;
  partner: string;
  source: string;
  accepted_count: number;
  accepted_inr: string;
  quarantined_count: number;
  matched_count: number;
  matched_inr: string;
  pending_count: number;
  pending_inr: string;
  unresolved_count: number;
  unresolved_inr: string;
  reversal_count: number;
  reversal_inr: string;
  unaccounted_count: number;
  unaccounted_inr: string;
  snapshotted_at: string;
}

export interface LedgerResponse {
  batches: LedgerBatch[];
  totals: {
    accepted_count: number;
    matched_count: number;
    pending_count: number;
    unresolved_count: number;
    unaccounted_count: number;
    balanced: boolean;
  };
  query: string;
}

export interface Batch {
  batch_key: string;
  batch_id: string;
  partner: string;
  source: string;
  business_date: string | null;
  received_count: number;
  received_inr: string;
  accepted_count: number;
  accepted_inr: string;
  quarantined_count: number;
  control_total_assertable: boolean;
  control_total_ok: boolean | null;
  sealed: boolean;
}

export interface QuarantineRow {
  quarantine_id: number;
  reason_code: string;
  detail: string;
  raw_location: string;
  raw_line: string;
  quarantined_at: string;
}

export type ExceptionStatus = "open" | "owned" | "pending_approval" | "overridden" | "resolved";

export interface ExceptionRecord {
  ExceptionID: string;
  Classification: string;
  BusinessEventID: string;
  PartnerCode: string;
  Amount: string;
  Currency: string;
  BusinessDate: string;
  DetectedAt: string;
  Priority: "low" | "medium" | "high";
  SLADueAt: string;
  Evidence: Record<string, unknown>;
  RuleOrModel: string;
  RuleVersion: string;
  Cause: string;
  CauseConfidence: "confirmed" | "inferred";
  Owner: string;
  NextAction: string;
  EscalationPath: string;
  Status: ExceptionStatus;
  OwnedBy: string;
  Overridable: boolean;
  CreatedRunID: string;
  CreatedAt: string;
  UpdatedAt: string;
  Members?: { Type: string; ID: string }[];
}

export interface ExceptionComment {
  comment_id: number;
  exception_id: string;
  actor: string;
  body: string;
  attachment_ref: string;
  created_at: string;
}

export interface ExceptionDetail {
  exception: ExceptionRecord;
  comments: ExceptionComment[];
  history: AuditEntry[];
}

export interface CloseDecision {
  CloseID: string;
  BusinessDate: string;
  Decision: "close" | "hold";
  BlockingItems: { ExceptionID: string; Classification: string; Amount: string; Overridable: boolean }[] | null;
  BlockingTotal: string;
  NoOp: boolean;
}

export type AISource = "model" | "fallback" | "disabled";

export interface AIStatus {
  enabled: boolean;
  provider: string;
  model: string;
  mode: string;
  stats: { calls: number; transport_errors: number; schema_failures: number; policy_rejects: number };
}

export interface Narrative {
  exception_id: string;
  summary: string;
  likely_cause: string;
  suggested_action: string;
  confidence: number;
  source: AISource;
  provider: string;
  model: string;
  latency_ms: number;
  detail?: string;
}

export interface Cluster {
  theme: string;
  rationale: string;
  exception_ids: string[];
  partner_code?: string;
  classification?: string;
}

export interface ClusterSet {
  clusters: Cluster[];
  input_count: number;
  source: AISource;
  provider: string;
  model: string;
  latency_ms: number;
  detail?: string;
}

export interface PriorityFactor {
  name: string;
  raw: string;
  scaled: number;
  weight: number;
  contribution: number;
}

export interface PriorityExplanation {
  exception_id: string;
  score: number;
  share: number;
  factors: PriorityFactor[];
  config_hash: string;
}

export interface RankedException extends ExceptionRecord {
  Ranking: PriorityExplanation;
}

export interface PriorityModel {
  name: string;
  config_hash: string;
  weights: Record<string, number>;
  max_score: number;
  factors: string[];
}

export interface PriorityComparison {
  above: string;
  below: string;
  delta: number;
  by_factor: { name: string; above_raw: string; below_raw: string; contribution: number }[];
  config_hash: string;
  summary: string;
}

export interface PartnerTrend {
  partner_code: string;
  total: number;
  open: number;
  total_inr: string;
  open_inr: string;
  by_classification: { classification: string; total: number; open: number; inr: string }[];
  by_business_date: { business_date: string; count: number; inr: string }[];
  repeat_classifications: string[];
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

  ledger: () => request<LedgerResponse>("/api/ledger"),

  batches: () => request<{ batches: Batch[] }>("/api/batches"),

  batchQuarantine: (batchKey: string) =>
    request<{ quarantine: QuarantineRow[] }>(`/api/batches/${encodeURIComponent(batchKey)}/quarantine`),

  exceptions: (filter?: { status?: string; classification?: string; business_date?: string }) => {
    const qs = new URLSearchParams();
    if (filter?.status) qs.set("status", filter.status);
    if (filter?.classification) qs.set("classification", filter.classification);
    if (filter?.business_date) qs.set("business_date", filter.business_date);
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return request<{ exceptions: ExceptionRecord[] }>(`/api/exceptions${suffix}`);
  },

  exceptionsRanked: (filter?: { status?: string; classification?: string; business_date?: string }) => {
    const qs = new URLSearchParams();
    if (filter?.status) qs.set("status", filter.status);
    if (filter?.classification) qs.set("classification", filter.classification);
    if (filter?.business_date) qs.set("business_date", filter.business_date);
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return request<{ exceptions: RankedException[]; model: PriorityModel }>(`/api/exceptions/ranked${suffix}`);
  },

  exceptionCompare: (a: string, b: string) =>
    request<PriorityComparison>(`/api/exceptions/compare?a=${encodeURIComponent(a)}&b=${encodeURIComponent(b)}`),

  partnerTrends: () => request<{ partners: PartnerTrend[] }>("/api/trends/partners"),

  exceptionDetail: (id: string) => request<ExceptionDetail>(`/api/exceptions/${encodeURIComponent(id)}`),

  exceptionComment: (id: string, body: string, attachmentRef?: string) =>
    postJSON<ExceptionComment>(`/api/exceptions/${encodeURIComponent(id)}/comment`, {
      body,
      attachment_ref: attachmentRef ?? "",
    }),

  exceptionOverride: (id: string, reason: string, approverUserId?: string) =>
    postJSON<{ ExceptionID: string; RequiredApprover: boolean; ApproverUserID: string }>(
      `/api/exceptions/${encodeURIComponent(id)}/override`,
      { reason, approver_user_id: approverUserId ?? "" },
    ),

  aiStatus: () => request<AIStatus>("/api/ai/status"),

  exceptionNarrative: (id: string) => request<Narrative>(`/api/exceptions/${encodeURIComponent(id)}/narrative`),

  exceptionClusters: (status?: string) =>
    request<ClusterSet>(`/api/exceptions/clusters${status ? `?status=${encodeURIComponent(status)}` : ""}`),

  close: (businessDate: string) => postJSON<CloseDecision>("/api/close", { business_date: businessDate }),

  scorecard: (seed?: string) => request<unknown>(`/api/scorecard${seed ? `?seed=${encodeURIComponent(seed)}` : ""}`),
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

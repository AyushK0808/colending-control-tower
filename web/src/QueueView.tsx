import { useCallback, useEffect, useState } from "react";

import {
  ApiError,
  api,
  formatINR,
  formatTs,
  type AIStatus,
  type ClusterSet,
  type ExceptionDetail,
  type ExceptionRecord,
  type Narrative,
  type Session,
} from "./api";

/**
 * The exception queue: classification, INR exposure, age vs SLA, partner,
 * owner and priority — brief §7's minimum exception record, and the highest-
 * value screen in this build alongside the detail panel below it.
 */
export function QueueView({ session, onOpenExceptionsChanged }: { session: Session; onOpenExceptionsChanged?: () => void }) {
  const [exceptions, setExceptions] = useState<ExceptionRecord[] | null>(null);
  const [status, setStatus] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [selected, setSelected] = useState<string | null>(null);
  const [ai, setAi] = useState<AIStatus | null>(null);

  useEffect(() => {
    api.aiStatus().then(setAi).catch(() => setAi(null));
  }, []);

  const load = useCallback(async () => {
    try {
      setExceptions((await api.exceptions(status ? { status } : undefined)).exceptions);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not read the exception queue");
    }
  }, [status]);

  useEffect(() => {
    void load();
  }, [load]);

  const refreshAll = useCallback(() => {
    void load();
    onOpenExceptionsChanged?.();
  }, [load, onOpenExceptionsChanged]);

  return (
    <>
      <h1>Exception queue</h1>
      <p className="page-lede">
        Every unresolved record and control-total break, owned, prioritised, and carrying the
        evidence and rule that produced it. Nothing here disappears from a total by being shown
        here — see the Ledger.
      </p>

      {error && (
        <div className="notice error" role="alert">
          {error}
        </div>
      )}

      <div className="panel">
        <div className="panel-head">
          <h2>Queue</h2>
          <div className="row">
            <select value={status} onChange={(e) => setStatus(e.target.value)}>
              <option value="">all statuses</option>
              <option value="open">open</option>
              <option value="owned">owned</option>
              <option value="pending_approval">pending approval</option>
              <option value="overridden">overridden</option>
              <option value="resolved">resolved</option>
            </select>
            <p className="dim small" style={{ margin: 0 }}>
              {exceptions?.length ?? 0} exceptions
            </p>
          </div>
        </div>
        <div className="panel-body flush">
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>classification</th>
                  <th>partner</th>
                  <th className="num">amount</th>
                  <th>priority</th>
                  <th>status</th>
                  <th>owner</th>
                  <th>cause</th>
                  <th>SLA due</th>
                </tr>
              </thead>
              <tbody>
                {exceptions?.map((e) => (
                  <tr
                    key={e.ExceptionID}
                    className={selected === e.ExceptionID ? "expanded" : undefined}
                    onClick={() => setSelected(selected === e.ExceptionID ? null : e.ExceptionID)}
                    style={{ cursor: "pointer" }}
                  >
                    <td className="mono">{e.Classification}</td>
                    <td className="mono">{e.PartnerCode}</td>
                    <td className="num mono">{formatINR(Number(e.Amount))}</td>
                    <td>
                      <span className={`badge priority-${e.Priority}`}>{e.Priority}</span>
                    </td>
                    <td className="mono">{e.Status}</td>
                    <td className="dim">{e.Owner}</td>
                    <td>
                      <span className={`badge ${e.CauseConfidence === "confirmed" ? "role-approver" : "role-auditor"}`}>
                        {e.CauseConfidence}
                      </span>
                    </td>
                    <td className="mono dim ts">{formatTs(e.SLADueAt)}</td>
                  </tr>
                ))}
                {exceptions?.length === 0 && (
                  <tr>
                    <td colSpan={8} className="dim">
                      No exceptions match. Run <code>ctl exceptions sync --actor you</code>.
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
        </div>
      </div>

      <ThemesPanel ai={ai} onPick={(id) => setSelected(id)} />

      {selected && <ExceptionDetailPanel id={selected} session={session} onChanged={refreshAll} ai={ai} />}
    </>
  );
}

/**
 * AI provenance line, brief §6: model name, version, latency, confidence —
 * and, when there is no model, exactly that.
 */
function AIProvenance({
  source,
  provider,
  model,
  latency_ms,
  detail,
}: {
  source: string;
  provider: string;
  model: string;
  latency_ms: number;
  detail?: string;
}) {
  if (source === "disabled") {
    return <p className="dim small">AI disabled — deterministic mode. Shown: the engine's own recorded cause.</p>;
  }
  return (
    <p className="dim small">
      <span className={`badge ${source === "model" ? "role-approver" : "role-auditor"}`}>{source}</span>{" "}
      {source === "model" ? (
        <>
          {provider} · <code>{model}</code> · {latency_ms} ms
        </>
      ) : (
        <>
          deterministic fallback
          {model ? (
            <>
              {" "}
              (asked {provider} · <code>{model}</code>, {latency_ms} ms)
            </>
          ) : null}
          {detail && <> — {detail}</>}
        </>
      )}
    </p>
  );
}

/**
 * Job 2: themes over the open queue. With a model configured the themes are
 * the model's, validated (every id must be one it was shown, none twice);
 * without one they are the same (partner, classification) grouping the
 * partner-trend view aggregates on.
 */
function ThemesPanel({ ai, onPick }: { ai: AIStatus | null; onPick: (id: string) => void }) {
  const [set, setSet] = useState<ClusterSet | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const run = useCallback(async () => {
    setBusy(true);
    setError(null);
    try {
      setSet(await api.exceptionClusters("open"));
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not cluster the queue");
    } finally {
      setBusy(false);
    }
  }, []);

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>Themes across open exceptions</h2>
        <div className="row">
          <p className="dim small" style={{ margin: 0 }}>
            {ai ? (ai.enabled ? `${ai.provider} · ${ai.model}` : "AI disabled — deterministic mode") : ""}
          </p>
          <button onClick={run} disabled={busy}>
            {busy ? "clustering…" : set ? "Re-cluster" : "Cluster open exceptions"}
          </button>
        </div>
      </div>
      {(set || error) && (
        <div className="panel-body">
          {error && (
            <div className="notice error" role="alert">
              {error}
            </div>
          )}
          {set && (
            <>
              <AIProvenance {...set} />
              {set.clusters.length === 0 && <p className="dim small">No open exceptions to cluster.</p>}
              <ul>
                {set.clusters.map((c) => (
                  <li key={c.theme} className="small">
                    <b>{c.theme}</b> <span className="dim">({c.exception_ids.length})</span> — {c.rationale}
                    <div className="mono small">
                      {c.exception_ids.map((id) => (
                        <button key={id} className="link" onClick={() => onPick(id)} style={{ marginRight: 6 }}>
                          {id}
                        </button>
                      ))}
                    </div>
                  </li>
                ))}
              </ul>
            </>
          )}
        </div>
      )}
    </div>
  );
}

/** Job 1: root-cause narration for one exception, from minimised input. */
function NarrativePanel({ id, ai }: { id: string; ai: AIStatus | null }) {
  const [n, setN] = useState<Narrative | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const run = useCallback(async () => {
    setBusy(true);
    setError(null);
    try {
      setN(await api.exceptionNarrative(id));
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not narrate");
    } finally {
      setBusy(false);
    }
  }, [id]);

  useEffect(() => {
    setN(null);
    setError(null);
  }, [id]);

  return (
    <>
      <h3>AI-assisted narration</h3>
      <p className="dim small">
        The model sees a minimised, structured view of this exception — never a raw record — and its
        answer is validated against a typed schema and policy gates before it is shown. It is
        commentary beside the engine's cause, never a decision.
      </p>
      {!n && (
        <button onClick={run} disabled={busy}>
          {busy ? "asking…" : ai?.enabled ? `Narrate with ${ai.provider}` : "Show deterministic narration"}
        </button>
      )}
      {error && (
        <div className="notice error" role="alert">
          {error}
        </div>
      )}
      {n && (
        <>
          <AIProvenance {...n} />
          <p>
            <b>Summary</b>: {n.summary}
          </p>
          <p>
            <b>Likely cause</b>: {n.likely_cause}
          </p>
          <p>
            <b>Suggested check</b>: {n.suggested_action}
          </p>
          <p className="dim small">confidence {n.confidence.toFixed(2)}</p>
        </>
      )}
    </>
  );
}

function ExceptionDetailPanel({
  id,
  session,
  onChanged,
  ai,
}: {
  id: string;
  session: Session;
  onChanged: () => void;
  ai: AIStatus | null;
}) {
  const [detail, setDetail] = useState<ExceptionDetail | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [comment, setComment] = useState("");
  const [reason, setReason] = useState("");
  const [approver, setApprover] = useState("");
  const [busy, setBusy] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setDetail(await api.exceptionDetail(id));
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not load exception detail");
    }
  }, [id]);

  useEffect(() => {
    setDetail(null);
    setError(null);
    setNotice(null);
    void load();
  }, [load]);

  const submitComment = useCallback(async () => {
    if (!comment.trim()) return;
    setBusy(true);
    try {
      await api.exceptionComment(id, comment);
      setComment("");
      await load();
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not add comment");
    } finally {
      setBusy(false);
    }
  }, [comment, id, load]);

  const submitOverride = useCallback(async () => {
    if (!reason.trim()) {
      setError("a reason is required to override");
      return;
    }
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const res = await api.exceptionOverride(id, reason, approver || undefined);
      setNotice(
        res.RequiredApprover
          ? `Overridden — approved by ${res.ApproverUserID} (above the exposure threshold, an approver distinct from the operator was required)`
          : "Overridden directly (below the exposure threshold; no approver was required)",
      );
      setReason("");
      setApprover("");
      await load();
      onChanged();
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "override failed");
    } finally {
      setBusy(false);
    }
  }, [approver, id, load, onChanged, reason]);

  if (error && !detail) {
    return (
      <div className="notice error" role="alert">
        {error}
      </div>
    );
  }
  if (!detail) {
    return <p className="dim small">loading exception…</p>;
  }

  const ex = detail.exception;
  const canOverride = session.can.act && ex.Status !== "overridden" && ex.Status !== "resolved";

  return (
    <div className="panel">
      <div className="panel-head">
        <h2>{ex.ExceptionID}</h2>
        <p>
          {ex.Classification} · {ex.PartnerCode} · {formatINR(Number(ex.Amount))} {ex.Currency}
        </p>
      </div>
      <div className="panel-body">
        {error && (
          <div className="notice error" role="alert">
            {error}
          </div>
        )}
        {notice && <div className="notice">{notice}</div>}

        <h3>Evidence and cause</h3>
        <p>
          <b>Cause</b> ({ex.CauseConfidence}): {ex.Cause}
        </p>
        <p>
          <b>Rule/model</b>: {ex.RuleOrModel} (rule version {ex.RuleVersion.slice(0, 12)})
        </p>
        <p>
          <b>Recommended next action</b>: {ex.NextAction}
        </p>
        <p>
          <b>Escalation path</b>: {ex.EscalationPath}
        </p>
        <p>
          <b>Overridable</b>: {ex.Overridable ? "yes" : "NO — close remains blocked (brief §7 ownership table)"}
        </p>
        <pre className="mono small">{JSON.stringify(ex.Evidence, null, 2)}</pre>

        <NarrativePanel id={id} ai={ai} />

        <h3>Affected records</h3>
        <ul>
          {ex.Members?.map((m) => (
            <li key={`${m.Type}-${m.ID}`} className="mono small">
              {m.Type}: {m.ID}
            </li>
          ))}
        </ul>

        <h3>Comments</h3>
        {detail.comments.length === 0 && <p className="dim small">No comments yet.</p>}
        <ul>
          {detail.comments.map((c) => (
            <li key={c.comment_id} className="small">
              <span className="mono dim">{formatTs(c.created_at)}</span> <b>{c.actor}</b>: {c.body}
              {c.attachment_ref && (
                <span className="dim">
                  {" "}
                  · <code>{c.attachment_ref}</code>
                </span>
              )}
            </li>
          ))}
        </ul>
        {session.can.act && (
          <div className="row">
            <input
              placeholder="add a comment…"
              value={comment}
              onChange={(e) => setComment(e.target.value)}
              style={{ flex: 1 }}
            />
            <button onClick={submitComment} disabled={busy || !comment.trim()}>
              Comment
            </button>
          </div>
        )}

        <h3>Status and override history</h3>
        <ul>
          {detail.history.map((h) => (
            <li key={h.seq} className="mono small">
              {formatTs(h.occurred_at)} — {h.actor}: {h.action} {h.reason && `(${h.reason})`}
            </li>
          ))}
        </ul>

        {canOverride && (
          <>
            <h3>Override</h3>
            <p className="dim small">
              At or below the configured exposure threshold, you may override directly. Above it, an
              approver distinct from you is required — segregation of duties refuses self-approval,
              and the refusal itself is audited.
            </p>
            <div className="row">
              <input placeholder="reason (required)" value={reason} onChange={(e) => setReason(e.target.value)} />
              <input
                placeholder="approver user_id (only above threshold)"
                value={approver}
                onChange={(e) => setApprover(e.target.value)}
              />
              <button onClick={submitOverride} disabled={busy}>
                Override
              </button>
            </div>
          </>
        )}
      </div>
    </div>
  );
}

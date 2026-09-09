import { useCallback, useEffect, useState } from "react";

import {
  ApiError,
  api,
  formatTs,
  shortHash,
  type AuditEntry,
  type ChainVerification,
} from "./api";

/**
 * The audit chain viewer.
 *
 * This is the first screen built because everything else writes to the chain:
 * every state change records a row in the same transaction as the change
 * itself, so a working chain is the precondition for trusting anything the rest
 * of the product will eventually claim.
 *
 * Verification is offered as an action rather than a badge. A green tick that
 * nobody can re-derive is decoration; a button that walks every row and reports
 * the first break by sequence number is a control.
 */
export function AuditView() {
  const [entries, setEntries] = useState<AuditEntry[] | null>(null);
  const [check, setCheck] = useState<ChainVerification | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [verifying, setVerifying] = useState(false);
  const [open, setOpen] = useState<number | null>(null);

  const load = useCallback(async () => {
    try {
      setEntries((await api.audit()).entries);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not read the audit log");
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const verify = useCallback(async () => {
    setVerifying(true);
    setError(null);
    try {
      setCheck(await api.verifyChain());
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "verification failed");
    } finally {
      setVerifying(false);
    }
  }, []);

  return (
    <>
      <h1>Audit chain</h1>
      <p className="page-lede">
        Append-only and tamper-evident. Each row commits to its predecessor, so altering any
        historical field invalidates every hash after it. Authentication events use the wall clock;
        financial transitions will use the simulated clock.
      </p>

      {error && (
        <div className="notice error" role="alert">
          {error}
        </div>
      )}

      <div className="panel">
        <div className="panel-head">
          <h2>Integrity</h2>
          <div className="row">
            {check && (
              <span className={`mono small ${check.ok ? "chain-ok" : "chain-broken"}`}>
                {check.ok
                  ? `intact · ${check.rows} rows verified`
                  : `BROKEN at seq ${check.break_at_seq} · ${check.detail ?? ""}`}
              </span>
            )}
            <button onClick={verify} disabled={verifying}>
              {verifying ? "Verifying…" : "Verify chain"}
            </button>
          </div>
        </div>
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>Recent entries</h2>
          <p>
            {entries ? `${entries.length} most recent` : "loading…"} · newest first · click a row for
            before/after state
          </p>
        </div>
        <div className="panel-body flush">
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th className="num" style={{ width: 64 }}>
                    seq
                  </th>
                  <th style={{ width: 168 }}>occurred</th>
                  <th style={{ width: 132 }}>actor</th>
                  <th style={{ width: 176 }}>action</th>
                  <th style={{ width: 200 }}>subject</th>
                  <th style={{ width: 120 }}>hash</th>
                  <th>reason</th>
                </tr>
              </thead>
              <tbody>
                {entries?.map((e) => (
                  <ChainRow
                    key={e.seq}
                    entry={e}
                    expanded={open === e.seq}
                    onToggle={() => setOpen(open === e.seq ? null : e.seq)}
                  />
                ))}
                {entries?.length === 0 && (
                  <tr>
                    <td colSpan={7} className="dim">
                      The chain is empty. Seed the directory or sign in to write the first entry.
                    </td>
                  </tr>
                )}
              </tbody>
            </table>
          </div>
        </div>
      </div>
    </>
  );
}

function ChainRow({
  entry,
  expanded,
  onToggle,
}: {
  entry: AuditEntry;
  expanded: boolean;
  onToggle: () => void;
}) {
  const hasDetail = entry.before_state != null || entry.after_state != null;

  return (
    <>
      <tr className={expanded ? "expanded" : undefined} onClick={onToggle} style={{ cursor: "pointer" }}>
        <td className="num mono">{entry.seq}</td>
        <td className="mono ts">{formatTs(entry.occurred_at)}</td>
        <td className="mono">{entry.actor}</td>
        <td className="mono">{entry.action}</td>
        <td className="mono dim">
          {entry.subject_type}
          {entry.subject_id && `:${entry.subject_id}`}
        </td>
        <td className="mono hash dim" title={entry.hash}>
          {shortHash(entry.hash)}
        </td>
        <td className="dim">{entry.reason}</td>
      </tr>

      {expanded && hasDetail && (
        <tr>
          <td className="detail-cell" colSpan={7}>
            <pre className="mono">
              {JSON.stringify(
                {
                  prev_hash: entry.prev_hash,
                  hash: entry.hash,
                  before_state: entry.before_state,
                  after_state: entry.after_state,
                },
                null,
                2,
              )}
            </pre>
          </td>
        </tr>
      )}
    </>
  );
}

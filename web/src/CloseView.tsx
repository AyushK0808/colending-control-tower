import { useCallback, useState } from "react";

import { ApiError, api, formatINR, type CloseDecision, type Session } from "./api";

/**
 * Close: the reproducible close-or-hold decision. A hold identifies the
 * exact blocking records and value (brief §7) — never a bare boolean.
 * Requesting close is PermClose-only, which only the approver role holds —
 * a close decision is exactly the kind of material action §8 segregation of
 * duties is about.
 */
export function CloseView({ session }: { session: Session }) {
  const [businessDate, setBusinessDate] = useState("");
  const [decision, setDecision] = useState<CloseDecision | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const decide = useCallback(async () => {
    if (!businessDate) {
      setError("a business date is required");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      setDecision(await api.close(businessDate));
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not decide close");
    } finally {
      setBusy(false);
    }
  }, [businessDate]);

  return (
    <>
      <h1>Close</h1>
      <p className="page-lede">
        A reproducible close-or-hold decision for one business date. Same inputs — the same open
        exceptions, the same close policy, the same rule version — produce the same decision id;
        calling this twice with nothing changed is a provable no-op.
      </p>

      {!session.can.close && (
        <div className="notice">
          Your role ({session.user.role}) does not hold the close permission. Only an approver may
          decide close.
        </div>
      )}

      <div className="panel">
        <div className="panel-head">
          <h2>Decide</h2>
        </div>
        <div className="panel-body">
          <div className="row">
            <input
              type="date"
              value={businessDate}
              onChange={(e) => setBusinessDate(e.target.value)}
              disabled={!session.can.close}
            />
            <button onClick={decide} disabled={busy || !session.can.close}>
              {busy ? "Deciding…" : "Decide close"}
            </button>
          </div>

          {error && (
            <div className="notice error" role="alert" style={{ marginTop: 12 }}>
              {error}
            </div>
          )}

          {decision && (
            <div style={{ marginTop: 16 }}>
              <p>
                <span className={`badge ${decision.Decision === "close" ? "role-approver" : "role-operator"}`}>
                  {decision.Decision.toUpperCase()}
                </span>{" "}
                for {decision.BusinessDate} — <span className="mono dim">{decision.CloseID}</span>
                {decision.NoOp && <span className="dim"> (no-op: already decided with unchanged evidence)</span>}
              </p>

              {decision.Decision === "hold" && (
                <>
                  <p>
                    Blocked by {decision.BlockingItems?.length ?? 0} exception(s), totalling{" "}
                    {formatINR(Number(decision.BlockingTotal))}:
                  </p>
                  <table>
                    <thead>
                      <tr>
                        <th>exception</th>
                        <th>classification</th>
                        <th className="num">amount</th>
                        <th>overridable</th>
                      </tr>
                    </thead>
                    <tbody>
                      {decision.BlockingItems?.map((it) => (
                        <tr key={it.ExceptionID}>
                          <td className="mono">{it.ExceptionID}</td>
                          <td className="mono">{it.Classification}</td>
                          <td className="num mono">{formatINR(Number(it.Amount))}</td>
                          <td>{it.Overridable ? "yes" : "NO — close remains blocked"}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </>
              )}
            </div>
          )}
        </div>
      </div>
    </>
  );
}

import { Fragment, useCallback, useEffect, useState } from "react";

import { ApiError, api, formatINR, formatTs, type Batch, type QuarantineRow } from "./api";

/**
 * The ingestion log: every batch, sealed or not, with the declared-vs-
 * received control-total verdict shown honestly. A batch whose partner
 * declared no total at all is never reported as balanced —
 * control_total_assertable = false is a distinct, visible state from "OK".
 */
export function BatchesView() {
  const [batches, setBatches] = useState<Batch[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [openBatch, setOpenBatch] = useState<string | null>(null);
  const [quarantine, setQuarantine] = useState<Record<string, QuarantineRow[]>>({});

  const load = useCallback(async () => {
    try {
      setBatches((await api.batches()).batches);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not read batches");
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const toggle = useCallback(
    async (batchKey: string) => {
      if (openBatch === batchKey) {
        setOpenBatch(null);
        return;
      }
      setOpenBatch(batchKey);
      if (!quarantine[batchKey]) {
        try {
          const res = await api.batchQuarantine(batchKey);
          setQuarantine((q) => ({ ...q, [batchKey]: res.quarantine }));
        } catch (e) {
          setError(e instanceof ApiError ? e.message : "could not read quarantine");
        }
      }
    },
    [openBatch, quarantine],
  );

  return (
    <>
      <h1>Batches</h1>
      <p className="page-lede">
        Every sealed batch, its declared-vs-received control total, and the quarantine rows behind
        it — the untouched line a partner sent, and the reason it could not be used.
      </p>

      {error && (
        <div className="notice error" role="alert">
          {error}
        </div>
      )}

      <div className="panel">
        <div className="panel-body flush">
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>batch</th>
                  <th>partner</th>
                  <th>source</th>
                  <th>date</th>
                  <th className="num">received</th>
                  <th className="num">accepted</th>
                  <th className="num">quarantined</th>
                  <th>control total</th>
                  <th>sealed</th>
                </tr>
              </thead>
              <tbody>
                {batches?.map((b) => (
                  <Fragment key={b.batch_key}>
                    <tr
                      onClick={() => void toggle(b.batch_key)}
                      style={{ cursor: b.quarantined_count > 0 ? "pointer" : "default" }}
                    >
                      <td className="mono dim">{b.batch_id}</td>
                      <td className="mono">{b.partner}</td>
                      <td className="mono">{b.source}</td>
                      <td className="mono dim">{b.business_date ?? "—"}</td>
                      <td className="num mono">
                        {b.received_count} · {formatINR(Number(b.received_inr))}
                      </td>
                      <td className="num mono">
                        {b.accepted_count} · {formatINR(Number(b.accepted_inr))}
                      </td>
                      <td className="num mono">{b.quarantined_count}</td>
                      <td>
                        {!b.control_total_assertable ? (
                          <span className="badge role-auditor">not assertable</span>
                        ) : b.control_total_ok ? (
                          <span className="badge role-approver">balanced</span>
                        ) : (
                          <span className="badge role-operator">MISMATCH</span>
                        )}
                      </td>
                      <td>{b.sealed ? "yes" : "no"}</td>
                    </tr>
                    {openBatch === b.batch_key && (
                      <tr>
                        <td colSpan={9} className="detail-cell">
                          {(() => {
                            const rows = quarantine[b.batch_key];
                            if (!rows) return <p className="dim small">loading…</p>;
                            if (rows.length === 0) return <p className="dim small">No quarantined rows for this batch.</p>;
                            return (
                              <table>
                                <thead>
                                  <tr>
                                    <th>reason</th>
                                    <th>detail</th>
                                    <th>location</th>
                                    <th>raw line</th>
                                    <th>quarantined</th>
                                  </tr>
                                </thead>
                                <tbody>
                                  {rows.map((q) => (
                                    <tr key={q.quarantine_id}>
                                      <td className="mono">{q.reason_code}</td>
                                      <td className="dim">{q.detail}</td>
                                      <td className="mono dim">{q.raw_location}</td>
                                      <td className="mono">{q.raw_line}</td>
                                      <td className="mono dim ts">{formatTs(q.quarantined_at)}</td>
                                    </tr>
                                  ))}
                                </tbody>
                              </table>
                            );
                          })()}
                        </td>
                      </tr>
                    )}
                  </Fragment>
                ))}
                {batches?.length === 0 && (
                  <tr>
                    <td colSpan={9} className="dim">
                      No batches yet. Run <code>ctl ingest --dir data/seed-a --actor you</code>.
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

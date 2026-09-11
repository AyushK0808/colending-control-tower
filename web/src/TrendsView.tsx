import { useEffect, useState } from "react";

import { ApiError, api, formatINR, type PartnerTrend } from "./api";

/**
 * Partner trends — brief §2's partner-management question: which partner or
 * integration repeatedly creates exceptions, by class, over business dates.
 * One GROUP BY and a fold on the server; every figure here reconciles
 * exactly to the exception queue.
 */
export function TrendsView() {
  const [partners, setPartners] = useState<PartnerTrend[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api
      .partnerTrends()
      .then((r) => setPartners(r.partners))
      .catch((e) => setError(e instanceof ApiError ? e.message : "could not load partner trends"));
  }, []);

  const maxByDate = Math.max(1, ...(partners ?? []).flatMap((p) => p.by_business_date.map((d) => d.count)));

  return (
    <>
      <h1>Partner trends</h1>
      <p className="page-lede">
        Which partner repeatedly creates exceptions, in which class, and when. A classification a
        partner has produced three or more times is marked as a repeat — a pattern to raise with the
        partner, not an incident to work one row at a time.
      </p>

      {error && (
        <div className="notice error" role="alert">
          {error}
        </div>
      )}
      {partners === null && !error && <p className="dim small">loading…</p>}
      {partners?.length === 0 && <p className="dim small">No exceptions recorded yet.</p>}

      {partners?.map((p) => (
        <div className="panel" key={p.partner_code}>
          <div className="panel-head">
            <h2>{p.partner_code}</h2>
            <p>
              {p.total} exception{p.total === 1 ? "" : "s"} · {p.open} open · {formatINR(Number(p.open_inr))} open of{" "}
              {formatINR(Number(p.total_inr))}
            </p>
          </div>
          <div className="panel-body">
            {p.repeat_classifications.length > 0 && (
              <p>
                <b>Repeats:</b>{" "}
                {p.repeat_classifications.map((c) => (
                  <span key={c} className="badge priority-high" style={{ marginRight: 6 }}>
                    {c}
                  </span>
                ))}
              </p>
            )}
            <div className="table-scroll">
              <table>
                <thead>
                  <tr>
                    <th>classification</th>
                    <th className="num">total</th>
                    <th className="num">open</th>
                    <th className="num">INR</th>
                  </tr>
                </thead>
                <tbody>
                  {p.by_classification.map((c) => (
                    <tr key={c.classification}>
                      <td className="mono">{c.classification}</td>
                      <td className="num mono">{c.total}</td>
                      <td className="num mono">{c.open}</td>
                      <td className="num mono">{formatINR(Number(c.inr))}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <h3>By business date</h3>
            <div className="table-scroll">
              <table>
                <tbody>
                  {p.by_business_date.map((d) => (
                    <tr key={d.business_date}>
                      <td className="mono" style={{ width: 120 }}>
                        {d.business_date}
                      </td>
                      <td>
                        <div
                          className="trend-bar"
                          style={{ width: `${Math.max(2, (d.count / maxByDate) * 100)}%` }}
                          title={`${d.count} exception(s), ${formatINR(Number(d.inr))}`}
                        />
                      </td>
                      <td className="num mono" style={{ width: 60 }}>
                        {d.count}
                      </td>
                      <td className="num mono dim" style={{ width: 160 }}>
                        {formatINR(Number(d.inr))}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        </div>
      ))}
    </>
  );
}

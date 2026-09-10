import { useCallback, useEffect, useState } from "react";

import { ApiError, api, formatINR, formatTs, type Identity, type LedgerResponse, type Session } from "./api";

/**
 * The control equation is the hero of the product: one line that must
 * balance, on every screen, drillable to the rows behind every term.
 *
 * Every figure here is read back from control_total_snapshot — the same
 * numbers `ctl reconcile` printed and committed — never recomputed on the
 * fly by the browser. The "query" line under the table is the literal SQL
 * that produced it, per the M9 exit gate that every tile reveal its query.
 */
export function LedgerView() {
  const [data, setData] = useState<LedgerResponse | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setData(await api.ledger());
    } catch (e) {
      setError(e instanceof ApiError ? e.message : "could not read the ledger");
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const t = data?.totals;

  return (
    <>
      <h1>Ledger</h1>
      <p className="page-lede">
        Every source record is matched, pending within policy, quarantined, or represented in the
        unresolved queue. Nothing else is a valid state, and the difference must be exactly zero in
        both count and value.
      </p>

      {error && (
        <div className="notice error" role="alert">
          {error}
        </div>
      )}

      <div className="panel">
        <div className="panel-head">
          <h2>Control equation</h2>
          <p>accepted = matched + pending + unresolved, across every batch</p>
        </div>
        <div className="panel-body">
          {!data ? (
            <p className="dim small">loading…</p>
          ) : (
            <>
              <div className="equation">
                <div>
                  <span className="lbl">accepted </span>
                  <span className="mono">{t?.accepted_count}</span>
                </div>
                <div>
                  <span className="op">= </span>
                  <span className="lbl">matched </span>
                  <span className="mono">{t?.matched_count}</span>
                  <span className="op"> + </span>
                  <span className="lbl">pending </span>
                  <span className="mono">{t?.pending_count}</span>
                  <span className="op"> + </span>
                  <span className="lbl">unresolved </span>
                  <span className="mono">{t?.unresolved_count}</span>
                </div>
                <div>
                  <span className="op">→ </span>
                  <span className="lbl">unaccounted </span>
                  <span className={`mono ${t?.balanced ? "" : "unaccounted-nonzero"}`}>{t?.unaccounted_count}</span>
                  {t && (
                    <span className={`badge ${t.balanced ? "role-approver" : "role-operator"}`} style={{ marginLeft: 8 }}>
                      {t.balanced ? "balanced" : "UNBALANCED"}
                    </span>
                  )}
                </div>
              </div>
              <p className="dim small mono" style={{ marginTop: 12, marginBottom: 0 }}>
                {data.query}
              </p>
            </>
          )}
        </div>
      </div>

      <div className="panel">
        <div className="panel-head">
          <h2>Per batch</h2>
          <p>{data?.batches.length ?? 0} batches with a reconciliation snapshot</p>
        </div>
        <div className="panel-body flush">
          <div className="table-scroll">
            <table>
              <thead>
                <tr>
                  <th>batch</th>
                  <th>partner</th>
                  <th>source</th>
                  <th className="num">accepted</th>
                  <th className="num">matched</th>
                  <th className="num">pending</th>
                  <th className="num">unresolved</th>
                  <th className="num">reversals</th>
                  <th className="num">unaccounted</th>
                  <th className="num">snapshotted</th>
                </tr>
              </thead>
              <tbody>
                {data?.batches.map((b) => (
                  <tr key={b.batch_key}>
                    <td className="mono dim">{b.batch_key}</td>
                    <td className="mono">{b.partner}</td>
                    <td className="mono">{b.source}</td>
                    <td className="num mono">
                      {b.accepted_count} · {formatINR(Number(b.accepted_inr))}
                    </td>
                    <td className="num mono">
                      {b.matched_count} · {formatINR(Number(b.matched_inr))}
                    </td>
                    <td className="num mono">{b.pending_count}</td>
                    <td className="num mono">
                      {b.unresolved_count} · {formatINR(Number(b.unresolved_inr))}
                    </td>
                    <td className="num mono dim">
                      {b.reversal_count} · {formatINR(Number(b.reversal_inr))}
                    </td>
                    <td className={`num mono ${b.unaccounted_count !== 0 ? "unaccounted-nonzero" : ""}`}>
                      {b.unaccounted_count} · {formatINR(Number(b.unaccounted_inr))}
                    </td>
                    <td className="num mono dim ts">{formatTs(b.snapshotted_at)}</td>
                  </tr>
                ))}
                {data?.batches.length === 0 && (
                  <tr>
                    <td colSpan={10} className="dim">
                      No reconciliation snapshots yet. Run <code>ctl reconcile --actor you</code>.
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

/**
 * The operator directory. Roles are shown because segregation of duties is
 * only meaningful if you can see who holds which capability — an approver
 * cannot authorise their own action, so knowing who else can matters.
 */
export function UsersView({ session }: { session: Session }) {
  const [users, setUsers] = useState<Identity[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    api
      .users()
      .then((r) => live && setUsers(r.users))
      .catch((e) => live && setError(e instanceof ApiError ? e.message : "could not load the directory"));
    return () => {
      live = false;
    };
  }, []);

  const approvers = users?.filter((u) => u.role === "approver").length ?? 0;

  return (
    <>
      <h1>Directory</h1>
      <p className="page-lede">
        Seeded from <code>config/users.yaml</code>. There is no external identity provider: the
        clean-environment run must not depend on a third party.
      </p>

      {error && (
        <div className="notice error" role="alert">
          {error}
        </div>
      )}

      <div className="panel">
        <div className="panel-head">
          <h2>Users</h2>
          <p>
            {approvers} approver{approvers === 1 ? "" : "s"} — at least two are required for
            segregation of duties to be demonstrable
          </p>
        </div>
        <div className="panel-body flush">
          <table>
            <thead>
              <tr>
                <th style={{ width: "22%" }}>User</th>
                <th style={{ width: "34%" }}>Name</th>
                <th style={{ width: "16%" }}>Role</th>
                <th>Capabilities</th>
              </tr>
            </thead>
            <tbody>
              {users?.map((u) => (
                <tr key={u.user_id}>
                  <td className="mono">
                    {u.user_id}
                    {u.user_id === session.user.user_id && <span className="dim"> · you</span>}
                  </td>
                  <td>{u.display_name}</td>
                  <td>
                    <span className={`badge role-${u.role}`}>{u.role}</span>
                  </td>
                  <td className="dim small">{capabilities(u.role)}</td>
                </tr>
              ))}
              {users?.length === 0 && (
                <tr>
                  <td colSpan={4} className="dim">
                    No users. Run <code>go run ./cmd/ctl users seed --actor you</code>.
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
      </div>
    </>
  );
}

function capabilities(role: Identity["role"]): string {
  switch (role) {
    case "approver":
      return "read, act, approve overrides, decide close — never their own approval";
    case "operator":
      return "read, act, request approval";
    case "auditor":
      return "read only";
  }
}

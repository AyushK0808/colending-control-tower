import { useEffect, useState } from "react";

import { ApiError, api, type Identity, type Session } from "./api";

/**
 * The control equation is the hero of the product: one line that must balance,
 * on every screen, drillable to the rows behind every term.
 *
 * It is rendered here in its unpopulated form on purpose. The terms arrive with
 * the reconciliation engine in M5; showing invented numbers in the meantime
 * would be exactly the failure this system exists to prevent.
 */
export function LedgerView() {
  return (
    <>
      <h1>Ledger</h1>
      <p className="page-lede">
        Every source record is matched, pending within policy, quarantined, or represented in the
        unresolved queue. Nothing else is a valid state, and the difference must be exactly zero in
        both count and value.
      </p>

      <div className="panel">
        <div className="panel-head">
          <h2>Control equation</h2>
          <p>per source system and batch</p>
        </div>
        <div className="panel-body">
          <div className="equation">
            <div>
              <span className="lbl">ingested </span>
              <span className="placeholder">—</span>
              <span className="lbl"> · </span>
              <span className="placeholder">—</span>
            </div>
            <div>
              <span className="op">= </span>
              <span className="lbl">matched </span>
              <span className="placeholder">—</span>
              <span className="op"> + </span>
              <span className="lbl">pending </span>
              <span className="placeholder">—</span>
              <span className="op"> + </span>
              <span className="lbl">unresolved </span>
              <span className="placeholder">—</span>
              <span className="op"> + </span>
              <span className="lbl">quarantined </span>
              <span className="placeholder">—</span>
            </div>
            <div>
              <span className="op">→ </span>
              <span className="lbl">unaccounted </span>
              <span className="placeholder">—</span>
            </div>
          </div>

          <p className="dim small" style={{ marginTop: 12, marginBottom: 0 }}>
            Populated by the reconciliation engine in milestone M5. Reversals surface as their own
            term rather than being folded silently into the matched value.
          </p>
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

import { useState, type FormEvent } from "react";

import { ApiError, api, type Session } from "./api";

// Seeded fixtures from config/users.yaml, shown so a reviewer can sign in from
// a clean clone without reading the source. These are synthetic assessment
// credentials, published deliberately; nothing here resembles a real one.
const FIXTURES: ReadonlyArray<{ user: string; role: string; password: string }> = [
  { user: "priya.ops", role: "operator", password: "operator-demo-2026" },
  { user: "anita.fin", role: "approver", password: "approver-demo-2026" },
  { user: "sameer.audit", role: "auditor", password: "auditor-demo-2026" },
];

export function Login({ onSignedIn }: { onSignedIn: (s: Session) => void }) {
  const [userId, setUserId] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      onSignedIn(await api.login(userId.trim(), password));
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "sign-in failed");
      setPassword("");
    } finally {
      setBusy(false);
    }
  }

  function fill(user: string, pass: string) {
    setUserId(user);
    setPassword(pass);
    setError(null);
  }

  return (
    <div className="login-wrap">
      <div className="login">
        <div className="panel">
          <div className="panel-head">
            <div>
              <h1>Co-lending Control Tower</h1>
              <p className="dim small">Sign in to continue</p>
            </div>
          </div>

          <div className="panel-body">
            <form onSubmit={submit}>
              <div className="field">
                <label htmlFor="user_id">User</label>
                <input
                  id="user_id"
                  className="mono"
                  autoComplete="username"
                  autoFocus
                  value={userId}
                  onChange={(e) => setUserId(e.target.value)}
                  placeholder="priya.ops"
                />
              </div>

              <div className="field">
                <label htmlFor="password">Password</label>
                <input
                  id="password"
                  type="password"
                  className="mono"
                  autoComplete="current-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>

              {error && (
                <div className="notice error" role="alert">
                  {error}
                </div>
              )}

              <div className="actions">
                <button className="primary" type="submit" disabled={busy || !userId || !password}>
                  {busy ? "Signing in…" : "Sign in"}
                </button>
                <span className="dim small">
                  Refused attempts are recorded in the audit chain.
                </span>
              </div>
            </form>

            <div className="hint">
              Seeded accounts — click to fill.
              <table>
                <tbody>
                  {FIXTURES.map((f) => (
                    <tr key={f.user}>
                      <td className="mono">
                        <button type="button" className="link" onClick={() => fill(f.user, f.password)}>
                          {f.user}
                        </button>
                      </td>
                      <td className="dim">{f.role}</td>
                      <td className="mono dim">{f.password}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}

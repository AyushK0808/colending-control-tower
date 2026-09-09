import { useCallback, useEffect, useState } from "react";

import { ApiError, api, type Session } from "./api";
import { Login } from "./Login";
import { Shell } from "./Shell";

type Boot = { state: "loading" } | { state: "out" } | { state: "in"; session: Session };

export function App() {
  const [boot, setBoot] = useState<Boot>({ state: "loading" });

  // Resolve the session from the cookie on load. A 401 here is the normal
  // signed-out case, not an error worth showing.
  const refresh = useCallback(async () => {
    try {
      setBoot({ state: "in", session: await api.me() });
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setBoot({ state: "out" });
        return;
      }
      setBoot({ state: "out" });
    }
  }, []);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  const signOut = useCallback(async () => {
    try {
      await api.logout();
    } finally {
      setBoot({ state: "out" });
    }
  }, []);

  if (boot.state === "loading") {
    return (
      <div className="login-wrap">
        <p className="dim small mono">loading…</p>
      </div>
    );
  }

  if (boot.state === "out") {
    return <Login onSignedIn={(session) => setBoot({ state: "in", session })} />;
  }

  return <Shell session={boot.session} onSignOut={signOut} />;
}

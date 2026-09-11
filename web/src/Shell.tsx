import { useState } from "react";

import type { Session } from "./api";
import { AuditView } from "./AuditView";
import { BatchesView } from "./BatchesView";
import { CloseView } from "./CloseView";
import { MetricsView } from "./MetricsView";
import { QueueView } from "./QueueView";
import { TrendsView } from "./TrendsView";
import { LedgerView, UsersView } from "./views";

type ViewId = "ledger" | "batches" | "queue" | "close" | "trends" | "audit" | "users" | "metrics";

interface NavEntry {
  id: ViewId;
  label: string;
  /** The milestone that delivers this view, for anything not yet built. */
  pending?: string;
}

// The navigation states plainly what exists and what does not. A disabled item
// labelled with its milestone is more useful — and more honest — than a live
// link to an empty screen.
const NAV: ReadonlyArray<{ group: string; items: NavEntry[] }> = [
  {
    group: "Reconciliation",
    items: [
      { id: "ledger", label: "Ledger" },
      { id: "batches", label: "Batches" },
      { id: "queue", label: "Exception queue" },
      { id: "close", label: "Close" },
      { id: "trends", label: "Partner trends" },
    ],
  },
  {
    group: "Control",
    items: [
      { id: "audit", label: "Audit chain" },
      { id: "users", label: "Directory" },
      { id: "metrics", label: "Metrics" },
    ],
  },
];

export function Shell({ session, onSignOut }: { session: Session; onSignOut: () => void }) {
  const [view, setView] = useState<ViewId>("audit");

  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <b>Co-lending Control Tower</b>
          <span className="mono">phase 1 gate · phase 2 stretch</span>
        </div>

        <div className="who">
          <span className="mono">{session.user.user_id}</span>
          <span className={`badge role-${session.user.role}`}>{session.user.role}</span>
          <button onClick={onSignOut}>Sign out</button>
        </div>
      </header>

      <nav className="sidebar" aria-label="Sections">
        {NAV.map((group) => (
          <div key={group.group}>
            <div className="nav-group">{group.group}</div>
            {group.items.map((item) => (
              <button
                key={item.id}
                className="nav-item"
                aria-current={view === item.id ? "page" : undefined}
                disabled={Boolean(item.pending)}
                title={item.pending ? `Delivered by milestone ${item.pending}` : undefined}
                onClick={() => setView(item.id)}
              >
                <span>{item.label}</span>
                {item.pending && <span className="pending-tag">{item.pending}</span>}
              </button>
            ))}
          </div>
        ))}
      </nav>

      <main className="main">
        {view === "audit" && <AuditView />}
        {view === "users" && <UsersView session={session} />}
        {view === "ledger" && <LedgerView />}
        {view === "batches" && <BatchesView />}
        {view === "queue" && <QueueView session={session} />}
        {view === "close" && <CloseView session={session} />}
        {view === "trends" && <TrendsView />}
        {view === "metrics" && <MetricsView />}
      </main>
    </div>
  );
}

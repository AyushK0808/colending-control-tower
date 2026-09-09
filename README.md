# Co-lending Control Tower

An operational control for co-lending reconciliation: every rupee traceable,
every break owned, every close decision supported by evidence.

> **The invariant.** No financial outcome may depend on message arrival order or
> wall-clock time. Ordering comes from stored fields and an explicit `ORDER BY`.
> Time comes from the simulated clock.

**Status: in build.** The audit chain, the operator directory, authentication
and the UI shell are working. Generation, ingestion, reconciliation, the
exception queue and close control are not yet built — the navigation labels each
unbuilt view with the milestone that delivers it, and `ctl` reports the same for
every unimplemented command. See [docs/BUILD-PHASES.md](docs/BUILD-PHASES.md).

---

## Run it

**Prerequisites:** Go 1.25+, Docker.

```bash
cp .env.example .env          # optional; the defaults work
docker compose up -d          # Postgres 16 and Redis 7

go run ./cmd/ctl migrate                     # apply the schema
go run ./cmd/ctl users seed --actor <you>    # seed the directory from config/users.yaml
go run ./cmd/ctl serve                       # http://localhost:8080
```

If ports 5432 or 6379 are already bound, set `POSTGRES_PORT` / `REDIS_PORT` in
`.env` and update `DATABASE_URL` to match.

Sign in with any seeded account — they are listed on the sign-in screen, and in
`config/users.yaml`:

| User | Role | Password |
|---|---|---|
| `priya.ops` | operator | `operator-demo-2026` |
| `anita.fin` | approver | `approver-demo-2026` |
| `sameer.audit` | auditor | `auditor-demo-2026` |

These are synthetic assessment fixtures, published deliberately so the product
can be run from a clean clone. Nothing here is or resembles a real credential.

### Commands

```
go run ./cmd/ctl version               build identity
go run ./cmd/ctl doctor                check that configured dependencies are reachable
go run ./cmd/ctl migrate               apply forward-only schema migrations
go run ./cmd/ctl users seed --actor …  seed the operator directory
go run ./cmd/ctl verify chain          verify the audit hash chain
go run ./cmd/ctl serve --addr :8080    serve the API and embedded UI
```

`go run ./cmd/ctl` with no arguments lists every command, including the ones not
yet implemented and the milestone that will deliver them.

### Tests

```bash
go test ./...
```

The suite runs with no external dependency: no database, no Redis, no model
backend. That is deliberate — the deterministic path is the one that must always
be exercisable.

### Frontend

The built UI is committed under `web/dist` and embedded into the binary, so a
clean clone can `go build` and serve the whole product with no Node toolchain
present. To change it:

```bash
cd web && npm ci && npm run build      # rebuild dist/, then rebuild the Go binary
cd web && npm run dev                  # or develop against a running `ctl serve`
```

---

## What is built today

### Audit chain

Append-only and tamper-evident. Each row commits to its predecessor:

```
hash = sha256(prev_hash || canonical_json(content))
```

Every state change writes an audit row **in the same transaction as the change
itself** — no transition, no state change. That is what will later let control
totals be recomputed as a fold over the log, independently of the tables holding
current state, so a disagreement between the two localises a missing transition
to a range of sequence numbers.

Writers serialise on a transaction-scoped advisory lock over the chain, because
reading the tip and appending after it must be atomic or two writers fork the
chain.

```bash
go run ./cmd/ctl verify chain
# chain "global" intact: 15 rows verified
```

Tamper with any historical field and verification reports the first break by
sequence number and exits non-zero.

Two constraints are worth knowing:

- **Payloads may not contain floating-point numbers.** JSON round-trips
  reformat them unpredictably, which would make a correct chain fail
  verification. Amounts go in as exact decimal strings, which is the right
  representation for money anyway. The rule is enforced, not documented-and-hoped.
- **Timestamps are truncated to microseconds** before hashing, matching what
  Postgres `timestamptz` actually stores. Hashing nanosecond precision the
  column cannot hold makes every row fail verification on read-back.

A single global chain serialises every write behind one lock and will not
survive Phase 2 scale. The replacement — per-partition chains with a daily
Merkle root — is in the design note.

### Authentication and roles

| Role | Capabilities |
|---|---|
| `operator` | read, act, request approval |
| `approver` | everything an operator can do, plus authorising overrides and deciding close — **never their own** |
| `auditor` | read only |

- **argon2id** password hashing (64 MiB, t=3, p=2), PHC-encoded, parameters read
  from the hash so a future cost increase does not invalidate stored hashes.
- **Unknown users and wrong passwords are indistinguishable**, by response and by
  timing: a failed lookup still burns an equivalent verification, so latency
  cannot enumerate the directory.
- **Sessions are HS256 JWTs in an HttpOnly, SameSite=Strict cookie.** The signing
  algorithm is pinned; a token declaring `alg: none` is rejected, and there is a
  test for it. Page script cannot read the token.
- **CSRF** is defended by the SameSite cookie plus a required
  `Content-Type: application/json` on every state-changing request — a
  cross-site form cannot set that header.
- **Login throttling** after 5 failures per user+IP, which also bounds how fast a
  caller can grow the audit log with refused attempts.
- **There is no default signing secret.** Unset, `ctl serve` generates a random
  one and warns. A baked-in default would give every deployment that forgot to
  override it a forgeable session.
- **Refused attempts are recorded.** A failed login writes an audit row. So will
  a refused self-approval, once the override flow exists — a denied action that
  still leaves evidence is the point.

Segregation of duties is enforced by `authz.CheckSegregationOfDuties`, kept as a
free function so every call site is greppable: the control is only as good as
the guarantee that no approval path bypasses it.

`ctl users seed` is idempotent. A user already matching the spec is left
untouched and writes no audit row — re-running a seed must not manufacture a
trail of changes that did not happen.

### Directory

Seeded from `config/users.yaml`. No external identity provider: the
clean-environment run must not depend on a third party. `AuthProvider` is the
seam where a real IdP would attach.

The seed **refuses a file with fewer than two enabled approvers**. With one,
every approval would necessarily be a self-approval, and segregation of duties
would appear to pass only because nothing could ever be approved.

---

## Design notes

**Configuration is split deliberately.** The environment (`.env`) selects
infrastructure — which database, which transport, which model provider — and can
never change a rupee. Financial rules live in hashed, versioned, actor-activated
rulesets. If a value can change a rupee, it does not belong in the environment.

**One artefact to run.** The UI is embedded in the Go binary. There is no
Makefile: `make` is not universally present, and requiring it would add an
undocumented prerequisite to the clean-environment check. `go run ./cmd/ctl` is
the entry point.

**The palette reserves one colour.** `--signal` orange appears in exactly one
circumstance across the entire product: money the system cannot account for.
When the control equation balances, there is no orange anywhere on screen.

---

## Known limitations

- Reconciliation, ingestion, the generator, the exception queue and close
  control are not built yet. Views for them are visible but disabled, labelled
  with their milestone.
- The login throttle is in-process, which is the right scope for one binary and
  the wrong scope for several.
- No database-backed integration tests yet; the current suite is unit-level.
- Session role is carried in the token, so a role change takes effect at expiry
  rather than immediately. A session table would reverse that trade if
  revocation mattered more.

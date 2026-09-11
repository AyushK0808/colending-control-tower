# Decision log

Trade-offs made, alternatives rejected, and what would come next — brief
§10's stretch-submission requirement. Ordered roughly by when each decision
landed (M0 → M13), not by importance.

## Trade-offs and rejected alternatives

**One binary, embedded UI, vs. a separate frontend deployment.**
Chose one Go binary that embeds the built React app (`go:embed`). Rejected: a
separately deployed SPA talking to a separate API service. The brief's "run
from a clean environment" requirement is the deciding factor — a second
deployable is a second thing that can be misconfigured, and for an
individual-scale assessment (or, honestly, for most co-lending partner
volumes short of the Phase 2 numbers) the operational simplicity outweighs
the independent-scaling benefit a split deployment would buy.

**A single global audit chain vs. partitioned chains from the start.**
Chose one global hash chain with an advisory lock, documented as a known,
named limitation rather than solved speculatively. Rejected: building
per-partition chains in Phase 1. At Phase 1's actual data volume the global
chain's serialisation point is not a real bottleneck, and building the
partitioned version without a workload that exercises it would be guessing at
an interface nobody could validate. The Phase 2 design
([PHASE2-SCALE.md](PHASE2-SCALE.md)) specifies the replacement in enough
detail to build against instead.

**Deterministic matching before any probabilistic logic.**
The brief's matching hierarchy (exact → composite → timing → probable →
unresolved) is taken literally: M11's probable matching (level 4) is planned
to be disabled by default, trained only on Seed A ground truth, and required
to leave every Phase 1 number bit-identical whether it is on or off. Rejected:
blending a probability score into the deterministic result even as a
tie-breaker. The brief's critical rule — "a probable match is not a
reconciled transaction unless it crosses a documented, approved policy
threshold" — only means something if the deterministic result is provably
unaffected by the model's mere presence, which is why that bit-identical
property is written as an exit-gate test, not left as a design intention.

**Exceptions derived from existing facts, not a second classification
pass.** M6's exception queue classifies from what `internal/ingest` and
`internal/match` already recorded (an unmapped status, a duplicate-event
finding, the control equation's own assertion) rather than re-deriving root
cause independently. Rejected: a separate rules engine that re-inspects raw
records to guess a cause. Two systems independently guessing at "why" would
disagree eventually, and reconciling that disagreement is worse than the
honest alternative: label most causes `inferred` rather than manufacture
false confidence (`internal/exception`'s `cause_confidence` field, and the
build-plan trap it exists to close).

**Close policy and ownership as separate, hashed YAML files, not columns in
the ruleset.** `config/close-policy.yaml` and `config/ownership.yaml` are
loaded and hashed independently of `config/ruleset.*.yaml`. Rejected: folding
them into the ruleset file. A rule version changes a *financial* result; a
close-policy or ownership change decides *who is told* and *when a date may
close* — different questions, and conflating them would mean a routing typo
fix forces a full ruleset re-hash and re-activation, muddying what "same rule
version" is supposed to mean.

**Evaluation harness reads ground truth; nothing else does, ever.**
`internal/evaluate` is the one package in this codebase permitted to import
ground truth. Rejected: passing ground truth labels into the generator's own
output pipeline for convenience, or reading them from reconciliation code
paths "just for debugging." The brief's fairness rule depends entirely on
this boundary holding, so it holds structurally (a separate package, a
separate directory `truth/` never read by `ctl ingest`/`canonicalize`/
`reconcile`), not by convention.

**One OpenAI-compatible client for every model backend, not one adapter
per vendor (M12).** OpenRouter, Groq and Ollama all accept the same
chat-completions shape, so `internal/llm` has one HTTP client and three
configurations. Rejected: a per-provider adapter each with its own
request/response types. The reviewer's zero-cost `ollama` path and the
demo's hosted path now exercise byte-identical code, which is the only way
"it works without a key" is a claim about the same software rather than a
sibling of it. The cost is that a vendor-specific feature (structured
outputs with a JSON schema, say) is not used — and it is not needed, because
every reply is schema-validated on this side of the wire regardless.

**Model output is validated and gated in Go, never trusted from the prompt
(M12).** The system prompt tells the model not to recommend altering a
source record; `internal/assist.gateNarrative` refuses the reply if it does
anyway. The prompt asks for JSON of one shape; `decodeStrict` refuses
unknown fields and trailing prose. Rejected: relying on prompt compliance
and a lenient parser. A prompt is a request; a gate is a control. The
brief's phrase is "deterministic policy gates", and a policy that lives only
in a prompt is neither deterministic nor a gate.

**The AI packages have no path to a database write, proven by the
toolchain (M12).** `TestNoDatabaseDependency` runs `go list -deps` over
`internal/llm` and `internal/assist` and fails on any dependency that is
pgx, `internal/store`, `internal/audit`, or any package with a write path.
Rejected: a code-review convention ("don't import pgx there"). Conventions
drift; an indirect import through a helper package is invisible to grep and
visible to the dependency graph.

**AI results are commentary beside the engine's cause, never a replacement
for it.** The exception detail panel shows `cause`, `cause_confidence` and
`next_action` from `internal/exception` first, and the narration below it
labelled with its source, provider, model and latency. Rejected: letting a
high-confidence narration replace the engine's text, or feeding narration
into `cause`. A model's confidence number is its own opinion of itself, and
the brief's separation rule is that Phase 2 output must be visibly separate
from Phase 1 output, which a merged field would violate.

**Priority is computed on read from the config file, not stored (M13).**
`ListRanked` re-reads `config/priority.yaml` on every request and scores
the whole matching set in memory before applying any limit. Rejected: a
stored `priority_score` column updated at sync time. At Phase 1 volume the
read-time cost is nil, and the brief's exit gate — change a weight, the
queue reorders, no code change — is then true on the very next page load
with no re-score job and nothing to get stale. The trade is deliberate and
bounded: [PRIORITY.md](PRIORITY.md) names the point at which this flips
(materialise the score, keep recurrence as a counter, re-rank age on the
clock) and why nothing about the model changes when it does.

**A linear model with six weights, and the refusal to learn them (M13).**
The prioritisation model is a weighted sum. Rejected: fitting the weights
from operator behaviour (which exceptions were resolved first), or any
non-linear model. A learned priority encodes the team's habits — including
leaving hard items for last — and stops being explainable as a table a
reviewer can read and argue with. Brief §7 says transparent and
configurable; that constrains the model class, not just the display. The
per-classification `customer_impact` and `regulatory_relevance` tables are
stated judgements in the file for the same reason: code that derived the
same numbers would be the same judgement, less visibly.

**Partner trends are a GROUP BY, not an analysis (M13).** `PartnerTrends`
is one aggregate query and a fold, and the DB test asserts its series sum
back to the queue exactly. Rejected: a trend model (moving averages,
anomaly detection on the series). The question brief §2 asks —
"which partner repeatedly creates exceptions" — is answered by counting,
and a count that reconciles to the queue is worth more to a partner
conversation than a smoothed line that does not.

## What would be built next (in priority order)

1. **Per-partition audit chains + daily Merkle root** — specified in
   [PHASE2-SCALE.md](PHASE2-SCALE.md); the first thing to build once a real
   multi-tenant workload exists to validate the partition boundary against.
2. **A real second approver-selection UX** — the override flow today accepts
   an approver's `user_id` as a text field; a picker constrained to identities
   holding the approve permission (excluding the acting operator) would close
   the last rough edge in the segregation-of-duties flow.
3. **A UI surface for level-4 proposals** — `ctl proposals list|confirm`
   is the only path today; an approver-gated screen would let the confirm
   flow be demonstrated without a terminal.

## Security, privacy, model-risk and abuse (brief §10, stretch)

**Security.** Sessions are HttpOnly, `SameSite=Strict` JWTs signed with an
HMAC secret that must be explicitly configured in anything but local
development (`cmd/ctl` refuses to default one). CSRF is defended by the
combination of `SameSite=Strict` and a hard `Content-Type:
application/json` requirement on every state-changing route — a cross-site
form submission can set neither. A login throttle
(`internal/httpapi.loginThrottle`) rate-limits credential stuffing per
`(user_id, client_ip)` pair. The content-security policy is `default-src
'self'` with no third-party origin permitted at all, because the UI is built
and embedded rather than loaded from a CDN. At Phase 2 scale, the API layer
would additionally sit behind a WAF and the session secret would move to a
managed secret store with rotation, neither of which changes the
application-level contract described above.

**Privacy.** Brief §8: "use only synthetic data; minimise and mask any
fields presented as sensitive." The generator produces no real personal,
customer, employee, or borrower data — every identifier is synthetic and
generated (`internal/generator`). `customer_surrogate` is a one-way SHA-256
derivation over configured fields, never a received identifier, so no
canonical row carries anything that could be reversed to an actual person
even in a Phase 2 deployment against real partner data. The UI does not
currently mask `customer_surrogate` on the exception detail panel (D8) — a
known gap: it is a derived, non-reversible value, so it is lower-severity
than an unmasked raw identifier, but the honest next step (M9 follow-up) is
to truncate it for display the same way audit hashes are already truncated.

**Model risk (M11, built).** The one place any statistical model touches this
system: a logistic-regression scorer (`internal/match/level4.go`), disabled
by default (`matching.level4.enabled: false` in `config/ruleset.baseline.yaml`),
with an explicit `accept_threshold` and `propose_threshold` that are ruleset
values — versioned, hashed, and changeable only through the same audited
`ctl ruleset activate --actor <you>` path as every other financial rule.
Below `propose_threshold` an item stays unresolved. Between the two
thresholds it becomes a `match_proposal` row that **requires an approver's
explicit confirmation** (`match.ConfirmProposal`) and never silently enters
`match_member` — enforced structurally (a below-accept pair is written to a
different table than an accepted one, so `persistGroups` never even sees
it), not merely by convention, and checked directly by
`TestBelowThresholdProposalNeverReachesMatchMember` and its database
counterpart `TestConfirmedProposalEntersMatchMemberOnlyAfterConfirmation`.
At or above `accept_threshold` it auto-accepts but is tagged `L4_PROBABLE`
everywhere — visible in the ledger, the exception trace, and the scorecard —
so it can never be mistaken for, or silently counted as, a Phase 1
deterministic match.

The model itself is trained on Seed A's own canonical-event linkage
(`TestTrainLevel4OnSeedA` — a permanent regression test, not a one-off
script: it reproduces the exact weights committed in
`config/ruleset.baseline.yaml`), never on the generator's separate
`ground-truth.jsonl`, which brief §4 requires stay isolated from anything
the reconciliation runtime reads. `TestLevel4ToggleLeavesPhase1BitIdentical`
is the model-risk backstop the brief's critical rule demands in checkable
form: toggling the model off changes not one Phase 1 group, by construction
— level 4 only ever re-examines what levels 1–3 already finalised as
unresolved, so a level-1/2/3 acceptance can never be affected by whether
level 4 runs at all. Precision and recall
(`internal/evaluate.probableMatchStats`) are reported in the `phase2`
scorecard block only, computed against canonical-event business-event
linkage rather than ground truth for the same isolation reason, and are
`null` until level 4 has produced at least one proposal or acceptance to
measure.

**Known limitation, honestly flagged.** There is no UI surface yet for
listing or confirming level-4 proposals — only `ctl proposals list` and
`ctl proposals confirm --id <id> --actor <approver>`. The confirmation path
itself is fully built, tested, and audited; only its operator-facing screen
is future work.

**Model risk (M12, built).** The second and last place a model touches the
system, and the only place a *language* model does: `internal/assist`'s two
jobs. Full detail is in [AI-DISCLOSURE.md](../AI-DISCLOSURE.md). The risk
posture in one paragraph: the model cannot write (structural, tested),
cannot be shown a raw record (the minimisation function is one reviewable
function, `httpapi.minimiseException`), cannot reach a screen unvalidated
(typed schema, policy gates, fallback), cannot hide its provenance (source,
provider, model, latency, confidence on every result), and cannot be
depended on (the `null` provider is the default, and every test runs under
it). What remains is the residual risk any narration carries: a fluent,
plausible, wrong explanation that an operator believes. The mitigation is
placement and labelling — the engine's own cause is always shown first and
the narration is always marked as a model's — and the honest statement
that this is a mitigation, not an elimination.

**Abuse.** The exception override and close-decision endpoints are the two
surfaces with real leverage over a business outcome, and both are role-gated
server-side (`internal/httpapi.requirePermission`), never trusted from a
client-supplied role claim. Segregation of duties
(`authz.CheckSegregationOfDuties`) refuses a self-approval at the handler,
not the UI, so a scripted client hitting the API directly gets the same
refusal a browser user would — and the refusal itself is audited, so a
scripted abuse attempt leaves the same evidence trail a manual one would.
The login throttle bounds how fast a hostile client can grow the audit log
with refused attempts. No endpoint accepts a raw SQL fragment, a file path
outside a fixed set of directories, or an amount that bypasses
`internal/money`'s exact-decimal parsing — the class of abuse this system is
most exposed to is a malformed or adversarial *partner file*, which is
exactly what `internal/ingest`'s quarantine path exists to absorb without
losing evidence or corrupting other batches.

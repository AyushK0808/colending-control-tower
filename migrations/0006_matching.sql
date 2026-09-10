-- 0006: matching, the state machine, and the control equation's structural
-- layer.
--
-- D5's authoritative column lives here: canonical_event.recon_state. It is
-- the single mutable field that decides which side of the control equation a
-- canonical event sits on. Everything else in this file exists to constrain
-- how that column may change and to make the constraint a database property
-- rather than a claim.

-- ---------------------------------------------------------------------------
-- recon_state — the authoritative column
-- ---------------------------------------------------------------------------
ALTER TABLE canonical_event ADD COLUMN recon_state text NOT NULL DEFAULT 'unresolved';
ALTER TABLE canonical_event ADD CONSTRAINT canonical_event_recon_state
    CHECK (recon_state IN ('unresolved', 'pending', 'matched'));
-- expires_at is set only while recon_state = 'pending': the moment a level 3
-- timing item stops being merely absent and becomes something a person must
-- see. NULL otherwise, enforced below so a matched or already-unresolved
-- event cannot carry a stale expiry that means nothing.
ALTER TABLE canonical_event ADD COLUMN expires_at timestamptz;
ALTER TABLE canonical_event ADD CONSTRAINT canonical_event_expiry_only_while_pending
    CHECK ((recon_state = 'pending') = (expires_at IS NOT NULL));

CREATE INDEX canonical_event_recon_state_idx ON canonical_event (recon_state, business_date, partner_code);
CREATE INDEX canonical_event_pending_expiry_idx ON canonical_event (expires_at) WHERE recon_state = 'pending';

COMMENT ON COLUMN canonical_event.recon_state IS
    'D5''s single authoritative reconciliation-state column. Every control total downstream is a fold over this column, never a query that reconstructs it from match tables.';

-- ---------------------------------------------------------------------------
-- Match groups and members
--
-- A group is one accepted match: level 1 exact (one originator, one LMS, one
-- bank leg) or level 2 composite (one side split or netted across several
-- legs). match_group_id is derived — sha256 over (level, sorted member
-- canonical_ids) — never allocated, so recomputing the same match from zero
-- produces the same id and `verify full` can compare hashes rather than rows.
-- ---------------------------------------------------------------------------
CREATE TABLE match_group (
    match_group_id char(20)    PRIMARY KEY,
    level           text        NOT NULL,
    business_event_id char(20),
    evidence        jsonb       NOT NULL,
    rule_version    char(64)    NOT NULL,
    accepted_at     timestamptz NOT NULL,
    match_run_id    text        NOT NULL,

    CONSTRAINT match_group_level CHECK (level IN ('L1_EXACT', 'L2_COMPOSITE_REFERENCED', 'L2_COMPOSITE_UNREFERENCED'))
);

CREATE INDEX match_group_business_event_idx ON match_group (business_event_id) WHERE business_event_id IS NOT NULL;

-- THE single most important line of SQL in this build (per the build plan).
-- It converts "we do not create false double-matches" from a claim into a
-- constraint: a canonical event can be a member of at most one match_group,
-- structurally, regardless of what application code does or fails to do.
CREATE TABLE match_member (
    match_group_id  char(20)    NOT NULL REFERENCES match_group(match_group_id),
    canonical_id    char(20)    NOT NULL UNIQUE REFERENCES canonical_event(canonical_id),
    role            text        NOT NULL,

    PRIMARY KEY (match_group_id, canonical_id),
    CONSTRAINT match_member_role CHECK (role IN ('originator', 'lms', 'bank_leg'))
);

COMMENT ON CONSTRAINT match_member_canonical_id_key ON match_member IS
    'one_accepted_match_per_event. A canonical_id can appear in match_member at most once across all of history — the database refuses a second acceptance outright.';

-- ---------------------------------------------------------------------------
-- Match trace — the why-declined evidence
--
-- Level 5's fallback is only better than a black box if a person can see why
-- each earlier level declined. One row per level actually evaluated for a
-- subject that did not end up matched; nothing is written for a level that
-- matched (its evidence lives in match_group instead).
-- ---------------------------------------------------------------------------
CREATE TABLE match_trace (
    trace_id      bigserial   PRIMARY KEY,
    subject_type  text        NOT NULL,
    subject_id    text        NOT NULL,
    level         text        NOT NULL,
    decision      text        NOT NULL,
    detail        text        NOT NULL,
    evidence      jsonb       NOT NULL DEFAULT '{}'::jsonb,
    recorded_at   timestamptz NOT NULL,
    match_run_id  text        NOT NULL,

    CONSTRAINT match_trace_subject_type CHECK (subject_type IN ('business_event', 'canonical_event')),
    CONSTRAINT match_trace_decision CHECK (decision IN ('declined', 'pending', 'possible_composite', 'unresolved'))
);

CREATE INDEX match_trace_subject_idx ON match_trace (subject_type, subject_id);

COMMENT ON TABLE match_trace IS
    'The difference between an exception queue and a black box. Every level a subject was evaluated against and declined by, in order, so "why is this unresolved" never requires re-running the matcher to answer.';

-- ---------------------------------------------------------------------------
-- Reconciliation runs
-- ---------------------------------------------------------------------------
CREATE TABLE recon_run (
    run_id         text        PRIMARY KEY,
    started_at     timestamptz NOT NULL,
    finished_at    timestamptz,
    actor          text        NOT NULL,
    business_date  date,                    -- NULL for a run over the whole unresolved set
    rule_version   char(64)    NOT NULL,
    groups_formed  integer     NOT NULL DEFAULT 0,
    pending_count  integer     NOT NULL DEFAULT 0,
    expired_count  integer     NOT NULL DEFAULT 0,
    unresolved_count integer   NOT NULL DEFAULT 0
);

-- ---------------------------------------------------------------------------
-- Control-total snapshots
--
-- The assertion layer: a post-run equation, per (source_system, batch_id),
-- recorded so a failure names the offending batch and the exact delta rather
-- than a bare boolean.
--
-- The equation is over what entered the reconciliation state machine —
-- accepted_count/accepted_total, exactly source_batch's own figures, which M3
-- already proves equal (total rows) − quarantined for that batch. What M5
-- adds is the fold that must exhaust it:
--
--   accepted = matched + pending + unresolved
--
-- quarantined_count rides along for context (D10's "for every batch and
-- relevant source" transparency) but is not part of the arithmetic that must
-- zero out: quarantine's own accounting is M3's concern and was proved there.
-- Reversals surface as their own term per D10, a subset of matched rather than
-- folded invisibly into it.
-- ---------------------------------------------------------------------------
CREATE TABLE control_total_snapshot (
    batch_key       text        NOT NULL REFERENCES source_batch(batch_key),
    match_run_id    text        NOT NULL REFERENCES recon_run(run_id),

    accepted_count  integer        NOT NULL,
    accepted_total  numeric(18,2)  NOT NULL,
    quarantined_count integer      NOT NULL,

    matched_count      integer     NOT NULL,
    matched_total       numeric(18,2) NOT NULL,
    pending_count        integer   NOT NULL,
    pending_total         numeric(18,2) NOT NULL,
    unresolved_count       integer NOT NULL,
    unresolved_total        numeric(18,2) NOT NULL,

    -- The reversal term, surfaced separately per D10 rather than folded
    -- invisibly into matched: how many matched-side records are reversals,
    -- and their net value.
    reversal_count  integer        NOT NULL,
    reversal_total  numeric(18,2)  NOT NULL,

    unaccounted_count integer      NOT NULL,
    unaccounted_total  numeric(18,2) NOT NULL,

    snapshotted_at  timestamptz    NOT NULL,

    PRIMARY KEY (batch_key, match_run_id),
    CONSTRAINT control_total_snapshot_equation
        CHECK (accepted_count = matched_count + pending_count + unresolved_count)
);

COMMENT ON TABLE control_total_snapshot IS
    'The assertion layer of the control equation, per (source_system, batch_id): accepted = matched + pending + unresolved, with reversals shown as their own D10 term. unaccounted_count/total must be exactly zero on every row for a reconciliation run to pass; the CHECK constraint additionally makes the count side of the equation a database property, not just an assertion in application code.';

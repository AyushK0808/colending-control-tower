-- 0007: the exception record, ownership, comments/attachments, and the close
-- decision.
--
-- Brief §7 minimum exception record: unique ID and classification; affected
-- source records, business event, partner and INR value; detected time, age,
-- priority and policy/SLA clock; evidence and the rule/model that produced the
-- classification; likely cause labelled confirmed or inferred; owner,
-- recommended next action and escalation path; comments/attachments or
-- evidence references; complete status and override history. Age, and the
-- override/status history, are deliberately NOT columns here: age is
-- detected_at compared against the caller's clock, and override/status
-- history is the audit_log rows carrying subject_type = 'exception' — the
-- same ledger every other transition in this system is recorded in, not a
-- second, competing log.

-- ---------------------------------------------------------------------------
-- exception
--
-- exception_id is derived — sha256(classification | primary subject) — never
-- allocated, so re-syncing an unchanged unresolved set writes nothing new:
-- the same idempotency shape as match_group and canonical_id.
-- ---------------------------------------------------------------------------
CREATE TABLE exception (
    exception_id      char(20)      PRIMARY KEY,
    classification    text          NOT NULL,
    business_event_id char(20),
    partner_code      text          NOT NULL,
    amount            numeric(18,2) NOT NULL,
    currency          text          NOT NULL,
    -- The business date the affected record(s) belong to. Denormalised onto
    -- the exception row (rather than joined through exception_member every
    -- time) because the close decision's blocking query runs on every close
    -- attempt and must not depend on which member type an exception carries.
    business_date     date          NOT NULL,

    detected_at       timestamptz   NOT NULL,
    priority          text          NOT NULL,
    sla_due_at        timestamptz   NOT NULL,

    evidence          jsonb         NOT NULL,
    rule_or_model     text          NOT NULL,
    rule_version      char(64)      NOT NULL,

    -- Brief §7: "likely cause clearly labelled confirmed or inferred". Honest
    -- by construction: cause_confidence is 'confirmed' only where the cause is
    -- a database fact (an arithmetic control-total break, a duplicate
    -- business-event key, a status literally absent from the ruleset's
    -- status_map). Everything else — "no corroborating record arrived by
    -- cut-off plus grace" does not prove *why* — is 'inferred', even when the
    -- engine is confident.
    cause             text          NOT NULL,
    cause_confidence  text          NOT NULL,

    owner             text          NOT NULL,
    next_action       text          NOT NULL,
    escalation_path   text          NOT NULL,

    status            text          NOT NULL DEFAULT 'open',
    owned_by          text,
    -- FALSE for a control-total mismatch: brief §7 ownership table states
    -- "Control-total mismatch -> Finance; close remains blocked" verbatim, and
    -- that must be a property no override endpoint can route around.
    overridable       boolean       NOT NULL DEFAULT true,

    created_run_id    text          NOT NULL,
    created_at        timestamptz   NOT NULL,
    updated_at        timestamptz   NOT NULL,

    CONSTRAINT exception_classification CHECK (classification IN (
        'missing_or_malformed_partner_event',
        'duplicate_business_event',
        'amount_or_allocation_mismatch',
        'status_mismatch',
        'orphan_reversal',
        'schema_or_contract_breach',
        'control_total_mismatch',
        'unresolved_unclassified'
    )),
    CONSTRAINT exception_cause_confidence CHECK (cause_confidence IN ('confirmed', 'inferred')),
    CONSTRAINT exception_priority CHECK (priority IN ('low', 'medium', 'high')),
    CONSTRAINT exception_status CHECK (status IN ('open', 'owned', 'pending_approval', 'overridden', 'resolved')),
    -- An overridden exception is, by definition, one that was overridable.
    CONSTRAINT exception_overridden_only_if_overridable
        CHECK (status != 'overridden' OR overridable)
);

CREATE INDEX exception_status_idx         ON exception (status, priority, sla_due_at);
CREATE INDEX exception_classification_idx ON exception (classification);
CREATE INDEX exception_business_event_idx ON exception (business_event_id) WHERE business_event_id IS NOT NULL;
CREATE INDEX exception_business_date_idx  ON exception (business_date, status);

COMMENT ON TABLE exception IS
    'Brief §7''s minimum exception record. Status and override history live in audit_log (subject_type=''exception''), not as a second log here.';

-- ---------------------------------------------------------------------------
-- exception_member — the affected source records / canonical events / batch
-- ---------------------------------------------------------------------------
CREATE TABLE exception_member (
    exception_id char(20) NOT NULL REFERENCES exception(exception_id),
    member_type  text     NOT NULL,
    member_id    text     NOT NULL,

    PRIMARY KEY (exception_id, member_type, member_id),
    CONSTRAINT exception_member_type CHECK (member_type IN ('canonical_event', 'source_record', 'batch'))
);

-- ---------------------------------------------------------------------------
-- exception_comment — comments, attachments or evidence references
--
-- Brief §7 explicitly requires this and the original build plan omitted it;
-- see docs/BUILD-PHASES.md M6 traps.
-- ---------------------------------------------------------------------------
CREATE TABLE exception_comment (
    comment_id     bigserial   PRIMARY KEY,
    exception_id   char(20)    NOT NULL REFERENCES exception(exception_id),
    actor          text        NOT NULL,
    body           text        NOT NULL,
    -- A retrievable reference (URL, object key, file path), never the binary
    -- itself: the audit and comment stores are relational, not a blob store.
    attachment_ref text,
    created_at     timestamptz NOT NULL
);

CREATE INDEX exception_comment_exception_idx ON exception_comment (exception_id, created_at);

-- ---------------------------------------------------------------------------
-- close_run — the reproducible close-or-hold decision
--
-- close_id is derived from (business_date, policy_hash, rule_version,
-- decision) so an unchanged rerun produces the same id: ON CONFLICT DO
-- NOTHING makes the rerun a provable no-op, the same idempotency shape as
-- ruleset.Activate.
-- ---------------------------------------------------------------------------
CREATE TABLE close_run (
    close_id       text          PRIMARY KEY,
    business_date  date          NOT NULL,
    decided_at     timestamptz   NOT NULL,
    actor          text          NOT NULL,
    decision       text          NOT NULL,
    policy_hash    char(64)      NOT NULL,
    rule_version   char(64)      NOT NULL,
    blocking_count integer       NOT NULL DEFAULT 0,
    blocking_total numeric(18,2) NOT NULL DEFAULT 0,

    CONSTRAINT close_run_decision CHECK (decision IN ('close', 'hold'))
);

CREATE INDEX close_run_date_idx ON close_run (business_date, decided_at DESC);

-- A hold decision must identify the blocking records and value (brief §7).
CREATE TABLE close_blocking_item (
    close_id       text          NOT NULL REFERENCES close_run(close_id),
    exception_id   char(20)      NOT NULL REFERENCES exception(exception_id),
    classification text          NOT NULL,
    amount         numeric(18,2) NOT NULL,
    overridable    boolean       NOT NULL,

    PRIMARY KEY (close_id, exception_id)
);

COMMENT ON TABLE close_blocking_item IS
    'Named per brief §7: a hold decision must identify the exact blocking records and value, never just a boolean.';

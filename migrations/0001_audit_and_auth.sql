-- 0001: the audit chain and the user directory.
--
-- The audit chain comes first because every subsequent state change writes to
-- it in the same transaction as the change itself. No transition, no state
-- change.

-- ---------------------------------------------------------------------------
-- Audit chain
--
-- Append-only and tamper-evident. Each row commits to its predecessor:
--   hash = sha256(prev_hash || canonical_json(row without hash))
-- so altering any historical field invalidates every hash after it, and
-- `ctl verify chain` reports the first break by seq.
-- ---------------------------------------------------------------------------
CREATE TABLE audit_log (
    seq          bigserial PRIMARY KEY,
    chain_id     text        NOT NULL DEFAULT 'global',
    occurred_at  timestamptz NOT NULL,
    actor        text        NOT NULL,   -- a user_id, or 'system:<component>'
    action       text        NOT NULL,
    subject_type text        NOT NULL,
    subject_id   text        NOT NULL,
    rule_version text,
    run_id       char(64),
    before_state jsonb,
    after_state  jsonb,
    reason       text,
    prev_hash    char(64)    NOT NULL,
    hash         char(64)    NOT NULL
);

CREATE INDEX audit_log_chain_seq_idx ON audit_log (chain_id, seq);
CREATE INDEX audit_log_subject_idx   ON audit_log (subject_type, subject_id);
CREATE INDEX audit_log_actor_idx     ON audit_log (actor, seq DESC);

COMMENT ON TABLE audit_log IS
    'Append-only hash chain. Never UPDATE or DELETE: doing so breaks verification by design.';
COMMENT ON COLUMN audit_log.occurred_at IS
    'Simulated clock for financial transitions; wall clock for authentication and session events, which are not financial outcomes.';

-- ---------------------------------------------------------------------------
-- User directory
--
-- Seeded from config/users.yaml. No external identity provider: the brief
-- requires demonstrable operator and approver boundaries, not a real IdP, and
-- an external dependency would compromise the clean-environment run.
-- ---------------------------------------------------------------------------
CREATE TABLE app_user (
    user_id      text        PRIMARY KEY,
    display_name text        NOT NULL,
    pw_hash      text        NOT NULL,   -- argon2id, PHC string format
    role         text        NOT NULL,
    disabled     boolean     NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,

    CONSTRAINT app_user_role_valid CHECK (role IN ('operator', 'approver', 'auditor'))
);

COMMENT ON COLUMN app_user.role IS
    'operator acts, approver authorises material overrides and close, auditor reads only. Segregation of duties is enforced by requiring an approver distinct from the acting operator.';

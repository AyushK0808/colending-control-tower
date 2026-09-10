-- 0003: ingestion — immutable source records, quarantine, batches and
-- control totals.
--
-- Three tables carry the three halves of brief §8 idempotency (there are
-- three, which is the point) and they are deliberately keyed differently:
--
--   ingest_file    sha256 of the raw file bytes. A redelivered file is
--                  absorbed here and produces nothing new.
--   source_batch   (partner, source, batch id). A sealed batch is closed to
--                  further records; reconciliation refuses to run on one that
--                  is not sealed.
--   ingest_finding a business event that arrived twice is recorded HERE, not
--                  deduplicated. A duplicate delivery and a duplicate
--                  disbursement must never be handled the same way.

-- ---------------------------------------------------------------------------
-- Runs
-- ---------------------------------------------------------------------------
CREATE TABLE ingest_run (
    run_id          text        PRIMARY KEY,
    started_at      timestamptz NOT NULL,
    finished_at     timestamptz,
    actor           text        NOT NULL,
    source_dir      text        NOT NULL,
    -- The exact bytes of config/partners.yaml and of the active ruleset that
    -- interpreted this run. Reading "125050" as rupees rather than paise is a
    -- hundred-fold error, so the contract that decided it is pinned here.
    contract_hash   char(64)    NOT NULL,
    rule_version    char(64)    NOT NULL,
    transport       text        NOT NULL,
    files_seen      integer     NOT NULL DEFAULT 0,
    files_skipped   integer     NOT NULL DEFAULT 0,
    rows_accepted   integer     NOT NULL DEFAULT 0,
    rows_quarantined integer    NOT NULL DEFAULT 0
);

COMMENT ON COLUMN ingest_run.rule_version IS
    'config_hash of the ruleset active when this run executed. Every record ingested under it is traceable to the exact rules that filed it on a business date.';

-- ---------------------------------------------------------------------------
-- Transport idempotency
--
-- The same file delivered twice is a retry, which is normal. It produces zero
-- new source records and an audit row saying so. It is NOT an exception.
-- ---------------------------------------------------------------------------
CREATE TABLE ingest_file (
    file_sha256   char(64)    PRIMARY KEY,
    rel_path      text        NOT NULL,
    partner_code  text        NOT NULL,
    source_system text        NOT NULL,
    byte_size     integer     NOT NULL,
    row_count     integer     NOT NULL,
    first_seen_at timestamptz NOT NULL,
    first_run_id  text        NOT NULL REFERENCES ingest_run(run_id)
);

COMMENT ON TABLE ingest_file IS
    'Transport-level idempotency, keyed on the sha256 of the raw file bytes. A file already present here is skipped whole.';

-- ---------------------------------------------------------------------------
-- Batches and control totals
--
-- received_* is what the partner sent, and is what a declared total is checked
-- against: a row we rejected was still sent. accepted_* is what reconciliation
-- will see. Reporting only one of them would either turn every schema breach
-- into a spurious control-total failure or hide rows that never landed.
-- ---------------------------------------------------------------------------
CREATE TABLE source_batch (
    batch_key      text        PRIMARY KEY,   -- partner|source|batch_id
    batch_id       text        NOT NULL,
    partner_code   text        NOT NULL,
    source_system  text        NOT NULL,
    business_date  date,                      -- earliest derived date in the batch; informational

    received_count integer        NOT NULL,
    received_total numeric(18,2)  NOT NULL,
    accepted_count integer        NOT NULL,
    accepted_total numeric(18,2)  NOT NULL,
    quarantined_count integer     NOT NULL,

    declared_count integer,
    declared_total numeric(18,2),
    -- FALSE where the partner declares no total at all. That is a contract
    -- gap, and it is stored as a fact so the batch can never be reported as
    -- balanced. A NULL control_total_ok is "could not be checked", which is a
    -- different answer from FALSE, "checked and wrong".
    control_total_assertable boolean NOT NULL,
    control_total_ok         boolean,

    sealed      boolean     NOT NULL DEFAULT false,
    sealed_at   timestamptz,
    ingest_run_id text      NOT NULL REFERENCES ingest_run(run_id),

    CONSTRAINT source_batch_assertable_has_verdict
        CHECK ((NOT control_total_assertable AND control_total_ok IS NULL)
            OR (control_total_assertable AND control_total_ok IS NOT NULL))
);

CREATE INDEX source_batch_partner_source_idx ON source_batch (partner_code, source_system, batch_id);

COMMENT ON CONSTRAINT source_batch_assertable_has_verdict ON source_batch IS
    'A batch with no declared total may not carry a verdict, and a batch with one must. This is what stops "no trailer" from being silently recorded as "balanced".';

-- ---------------------------------------------------------------------------
-- Source records — immutable
--
-- Nothing is ever discarded. A row that breached its contract still lands
-- here with ingest_status 'quarantined' and a quarantine row naming the
-- reason, because "we dropped it" is never an acceptable answer to "where did
-- this rupee go".
-- ---------------------------------------------------------------------------
CREATE TABLE source_record (
    source_record_id  bigserial   PRIMARY KEY,
    batch_key         text        NOT NULL REFERENCES source_batch(batch_key),
    partner_code      text        NOT NULL,
    source_system     text        NOT NULL,
    business_event_id char(20),
    business_date     date,
    event_time        timestamptz,
    amount            numeric(18,2),
    currency          text,
    source_status     text,
    -- Lineage, brief §5: the file and line this came from, and the untouched
    -- text that was there. Populated for quarantined rows too — especially
    -- for those.
    raw_location      text        NOT NULL,
    raw_line          text        NOT NULL,
    payload_hash      char(64)    NOT NULL,
    file_sha256       char(64)    NOT NULL REFERENCES ingest_file(file_sha256),
    ingest_status     text        NOT NULL,
    ingested_at       timestamptz NOT NULL,
    ingest_run_id     text        NOT NULL REFERENCES ingest_run(run_id),

    CONSTRAINT source_record_status CHECK (ingest_status IN ('accepted','quarantined'))
);

CREATE INDEX source_record_event_idx ON source_record (business_event_id)
    WHERE business_event_id IS NOT NULL AND ingest_status = 'accepted';
CREATE INDEX source_record_batch_idx ON source_record (batch_key);
CREATE INDEX source_record_date_idx  ON source_record (business_date, partner_code, source_system);

COMMENT ON TABLE source_record IS
    'Immutable record of what a partner sent. Enforced by source_record_is_immutable below, not merely by convention.';

-- Immutability as a database property rather than a code discipline. The
-- application role additionally gets no UPDATE or DELETE grant in a deployed
-- environment; this trigger is what makes the guarantee hold in development
-- too, where everything runs as the owner.
CREATE OR REPLACE FUNCTION source_record_is_immutable() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'source_record is append-only: % on source_record_id % was refused. Correct the record downstream; never rewrite what a partner sent.',
        TG_OP, COALESCE(OLD.source_record_id, NEW.source_record_id);
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER source_record_no_update
    BEFORE UPDATE OR DELETE ON source_record
    FOR EACH ROW EXECUTE FUNCTION source_record_is_immutable();

-- ---------------------------------------------------------------------------
-- Quarantine
-- ---------------------------------------------------------------------------
CREATE TABLE quarantine (
    quarantine_id    bigserial   PRIMARY KEY,
    source_record_id bigint      REFERENCES source_record(source_record_id),
    batch_key        text,
    partner_code     text        NOT NULL,
    source_system    text        NOT NULL,
    reason_code      text        NOT NULL,
    detail           text        NOT NULL,
    raw_location     text        NOT NULL,
    raw_line         text        NOT NULL,
    quarantined_at   timestamptz NOT NULL,
    ingest_run_id    text        NOT NULL REFERENCES ingest_run(run_id)
);

CREATE INDEX quarantine_reason_idx ON quarantine (reason_code, partner_code, source_system);

COMMENT ON COLUMN quarantine.source_record_id IS
    'NULL for a file-level rejection (a truncated file), where there is no single row to point at.';

-- ---------------------------------------------------------------------------
-- Findings
--
-- Not quarantine: the records landed and are usable, but something about them
-- needs a person. The exception queue in M6 is fed from here.
-- ---------------------------------------------------------------------------
CREATE TABLE ingest_finding (
    finding_id    bigserial   PRIMARY KEY,
    code          text        NOT NULL,
    partner_code  text        NOT NULL,
    source_system text        NOT NULL,
    batch_id      text,
    subject_id    text        NOT NULL,
    detail        text        NOT NULL,
    raw_locations text[]      NOT NULL DEFAULT '{}',
    found_at      timestamptz NOT NULL,
    ingest_run_id text        NOT NULL REFERENCES ingest_run(run_id)
);

CREATE INDEX ingest_finding_code_idx ON ingest_finding (code, partner_code);

COMMENT ON TABLE ingest_finding IS
    'Duplicate business events, control-total mismatches, and batches whose totals cannot be asserted at all. Distinct from quarantine: these records landed.';

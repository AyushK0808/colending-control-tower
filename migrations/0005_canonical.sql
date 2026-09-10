-- 0005: the canonical model and its lineage.

-- ---------------------------------------------------------------------------
-- The parsed field map, kept beside the raw line
--
-- raw_line is the evidence: the bytes a partner sent, untouched. fields is the
-- parser's reading of them under a named contract hash. Keeping both is what
-- makes a disputed normalisation answerable — you can see what arrived AND
-- what we made of it, and the two are separately auditable.
--
-- Adding a column is DDL and does not fire the append-only row trigger; no
-- existing row's content is rewritten.
-- ---------------------------------------------------------------------------
ALTER TABLE source_record ADD COLUMN fields jsonb NOT NULL DEFAULT '{}'::jsonb;

COMMENT ON COLUMN source_record.fields IS
    'The parser''s reading of raw_line under the contract named by the run''s contract_hash. Never a substitute for raw_line, which stays the evidence.';

-- ---------------------------------------------------------------------------
-- Canonical events
--
-- One row per accepted source record, not per business event. The control
-- equation in M5 is a partition of exactly this set — every canonical event is
-- in exactly one recon_state — so the identity has to be per record or the
-- partition would not cover what was ingested.
--
-- canonical_id is derived, not allocated: sha256 over (partner, source,
-- raw_location, payload_hash), base32, 20 characters. `verify full` rebuilds
-- the whole table from source records in a scratch schema and compares it to
-- the live one, which a sequence-allocated key would make impossible.
-- ---------------------------------------------------------------------------
CREATE TABLE canonical_event (
    canonical_id      char(20)    PRIMARY KEY,
    source_record_id  bigint      NOT NULL UNIQUE REFERENCES source_record(source_record_id),
    business_event_id char(20),

    partner_code      text        NOT NULL,
    source_system     text        NOT NULL,
    event_type        text        NOT NULL,
    business_date     date        NOT NULL,
    event_time        timestamptz NOT NULL,

    amount            numeric(18,2) NOT NULL,
    currency          text          NOT NULL,

    -- Kept side by side deliberately. A disputed mapping can be re-decided
    -- from what is stored here without going back to the file.
    source_status     text        NOT NULL,
    canonical_status  text        NOT NULL,

    external_ref      text,
    counterparty_ref  text,
    reversal_ref      text,
    partner_loan_ref  text,

    -- Derived, never received. NULL where any component of the configured key
    -- is missing: a surrogate over a partial key would merge unrelated
    -- customers, which is worse than an empty column.
    customer_surrogate char(20),

    -- Lineage, brief §5. raw_location names the file and line; the source
    -- record it points at holds the untouched text.
    raw_location      text        NOT NULL,
    payload_hash      char(64)    NOT NULL,
    batch_key         text        NOT NULL REFERENCES source_batch(batch_key),

    -- The exact rules this row was normalised under. Re-normalising under a
    -- different ruleset is a new, traceable decision, not an edit.
    rule_version      char(64)    NOT NULL,
    canonicalised_at  timestamptz NOT NULL,
    canonical_run_id  text        NOT NULL,

    CONSTRAINT canonical_status_vocabulary
        CHECK (canonical_status IN ('SUCCESS','PENDING','FAILED','REVERSED','UNKNOWN'))
);

CREATE INDEX canonical_event_business_event_idx ON canonical_event (business_event_id)
    WHERE business_event_id IS NOT NULL;
CREATE INDEX canonical_event_date_idx    ON canonical_event (business_date, partner_code, source_system);
CREATE INDEX canonical_event_batch_idx   ON canonical_event (batch_key);
CREATE INDEX canonical_event_customer_idx ON canonical_event (customer_surrogate)
    WHERE customer_surrogate IS NOT NULL;

COMMENT ON CONSTRAINT canonical_status_vocabulary ON canonical_event IS
    'UNKNOWN is a value, not an absence. A vocabulary with no way to say "we were not told how to read this" forces a guess, and the guess that costs most is SUCCESS.';

COMMENT ON COLUMN canonical_event.source_record_id IS
    'UNIQUE: exactly one canonical event per accepted source record. The M5 control equation is a partition of this table, so a record normalised twice would be counted twice.';

-- ---------------------------------------------------------------------------
-- Canonicalisation runs
-- ---------------------------------------------------------------------------
CREATE TABLE canonical_run (
    run_id       text        PRIMARY KEY,
    started_at   timestamptz NOT NULL,
    finished_at  timestamptz,
    actor        text        NOT NULL,
    rule_version char(64)    NOT NULL,
    normalised   integer     NOT NULL DEFAULT 0,
    skipped      integer     NOT NULL DEFAULT 0
);

COMMENT ON TABLE canonical_run IS
    'Normalisation is a separate, audited step from ingestion so that re-normalising under a corrected ruleset does not require re-ingesting, and shows up as its own decision.';

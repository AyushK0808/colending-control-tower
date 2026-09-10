-- 0004: two corrections that ingestion was the first thing to expose.
--
-- Both are forward-only. 0003 is not edited, because a migration that has
-- been applied anywhere and then changed means the schema in front of you is
-- not the schema its checksum describes.

-- ---------------------------------------------------------------------------
-- audit_log.run_id was char(64)
--
-- char(n) is blank-padded on storage. Nothing wrote a run_id before ingestion
-- existed, so the column was never exercised; the moment it was, every row
-- carrying one failed verification — the hash was computed over
-- "ingest-20260917T040000Z-93b041bdc95d" and read back as that value followed
-- by twenty-nine spaces.
--
-- This is exactly the failure the chain is built to catch, and it caught it:
-- `ctl verify chain` reported the break at the first affected row rather than
-- letting a subtly wrong log accumulate. text has no padding behaviour, and a
-- run id is not a fixed-width hash.
ALTER TABLE audit_log ALTER COLUMN run_id TYPE text;
UPDATE audit_log SET run_id = rtrim(run_id) WHERE run_id IS DISTINCT FROM rtrim(run_id);

COMMENT ON COLUMN audit_log.run_id IS
    'Variable-width. Never char(n): blank padding silently alters the value that was hashed.';

-- ---------------------------------------------------------------------------
-- Findings are a property of the data, not of the run that noticed it
--
-- Re-ingesting a directory whose files have all already landed must be a
-- complete no-op. Keying findings by run id made the second run record all of
-- them again, so a rerun changed the state of the system — which is precisely
-- what "idempotent reruns" forbids. The identity of a finding is what it says
-- about which subject, so that is what is unique.
DELETE FROM ingest_finding a
USING ingest_finding b
WHERE a.finding_id > b.finding_id
  AND a.code = b.code
  AND a.partner_code = b.partner_code
  AND a.source_system = b.source_system
  AND a.subject_id = b.subject_id;

CREATE UNIQUE INDEX ingest_finding_identity_idx
    ON ingest_finding (code, partner_code, source_system, subject_id);

COMMENT ON INDEX ingest_finding_identity_idx IS
    'A finding is identified by what it says about which subject. Re-observing it on a later run is not a new finding.';

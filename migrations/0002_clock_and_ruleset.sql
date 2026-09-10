-- 0002: the simulated clock and the ruleset registry.
--
-- Every financial transition downstream reads "now" through sim_clock, never
-- through the wall clock, so that "change a timing window through config,
-- rerun, explain the result" (brief §11) is answerable without waiting for
-- real time to pass. Every financial rule is versioned and hashed here, so
-- "same inputs, configuration, seed, and rule version produce the same
-- result" is a database constraint, not a claim.

-- ---------------------------------------------------------------------------
-- Simulated clock
--
-- Single row, advisory-locked on write so two operators advancing the clock
-- concurrently cannot interleave. `clock.Clock` is the only package permitted
-- to read this table; everything else asks it for the time.
-- ---------------------------------------------------------------------------
CREATE TABLE sim_clock (
    id         boolean     PRIMARY KEY DEFAULT true,
    now        timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    updated_by text        NOT NULL,

    CONSTRAINT sim_clock_single_row CHECK (id)
);

COMMENT ON TABLE sim_clock IS
    'Single-row simulated clock. Advancing it is an audited action, never a side effect of wall-clock time passing.';

-- ---------------------------------------------------------------------------
-- Ruleset registry
--
-- A ruleset is a YAML file normalised to canonical JSON and hashed with
-- SHA-256; the hash is the version identity everything else refers to. The
-- partial unique index below enforces exactly one active ruleset at a time —
-- structurally, not by convention.
-- ---------------------------------------------------------------------------
CREATE TABLE ruleset (
    config_hash char(64)    PRIMARY KEY,
    name        text        NOT NULL,
    source_path text        NOT NULL,
    canonical   jsonb        NOT NULL,
    active      boolean     NOT NULL DEFAULT false,
    created_at  timestamptz NOT NULL,
    created_by  text        NOT NULL,
    activated_at timestamptz,
    activated_by text
);

CREATE UNIQUE INDEX ruleset_one_active_idx ON ruleset ((true)) WHERE active;

COMMENT ON TABLE ruleset IS
    'Every financial rule, versioned by the SHA-256 of its canonical form. Exactly one row may be active at a time — enforced by ruleset_one_active_idx.';
COMMENT ON COLUMN ruleset.config_hash IS
    'sha256(canonical JSON of the ruleset file). Rerunning the same file always produces the same hash: activation is then a documented no-op, not a new version.';

-- 0009: M11 — brief §6 level 4, probable matching.
--
-- match_group already constrains `level` to a closed vocabulary; L4_PROBABLE
-- extends it rather than replacing it, so every match_group row this system
-- has ever written stays valid.
ALTER TABLE match_group DROP CONSTRAINT match_group_level;
ALTER TABLE match_group ADD CONSTRAINT match_group_level
    CHECK (level IN ('L1_EXACT', 'L2_COMPOSITE_REFERENCED', 'L2_COMPOSITE_UNREFERENCED', 'L4_PROBABLE'));

-- match_trace's decision vocabulary gains 'proposed': a pair scoring into
-- the level-4 propose band is evidence a person should see, the same as
-- every other declined-but-explained outcome this table already carries.
ALTER TABLE match_trace DROP CONSTRAINT match_trace_decision;
ALTER TABLE match_trace ADD CONSTRAINT match_trace_decision
    CHECK (decision IN ('declined', 'pending', 'possible_composite', 'unresolved', 'proposed'));

-- ---------------------------------------------------------------------------
-- match_proposal
--
-- Brief §6's critical rule made a table: a score in [propose_threshold,
-- accept_threshold) is evidence, not a decision. A row here never implies
-- anything entered match_member — only ConfirmProposal, called by an
-- approver, can create the match_group/match_member rows a confirmation
-- produces, and that write happens in the same transaction as marking this
-- row confirmed.
-- ---------------------------------------------------------------------------
CREATE TABLE match_proposal (
    proposal_id    char(20)         PRIMARY KEY,
    canonical_id_a char(20)         NOT NULL REFERENCES canonical_event(canonical_id),
    canonical_id_b char(20)         NOT NULL REFERENCES canonical_event(canonical_id),
    score          double precision NOT NULL,
    -- Per-feature contribution, brief §6: "showing score, contributing
    -- fields, and threshold."
    features       jsonb            NOT NULL,
    threshold      double precision NOT NULL,
    rule_version   char(64)         NOT NULL,
    match_run_id   text             NOT NULL,
    proposed_at    timestamptz      NOT NULL,

    status         text             NOT NULL DEFAULT 'pending',
    confirmed_by   text,
    confirmed_at   timestamptz,
    match_group_id char(20)         REFERENCES match_group(match_group_id),

    CONSTRAINT match_proposal_status CHECK (status IN ('pending', 'confirmed', 'rejected')),
    CONSTRAINT match_proposal_confirmed_has_group
        CHECK (status != 'confirmed' OR match_group_id IS NOT NULL)
);

CREATE INDEX match_proposal_status_idx ON match_proposal (status, proposed_at);
CREATE UNIQUE INDEX match_proposal_identity_idx ON match_proposal (canonical_id_a, canonical_id_b);

COMMENT ON TABLE match_proposal IS
    'Brief §6 level 4: a score in [propose_threshold, accept_threshold). Never implies match_member membership on its own — only an approver''s confirmation (ConfirmProposal) can create that row, in the same transaction as marking this one confirmed.';

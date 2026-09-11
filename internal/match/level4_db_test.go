package match

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/authz"
)

// seedUsersForMatch seeds the real operator directory from config/users.yaml
// so ConfirmProposal can be exercised under a real approver identity.
func seedUsersForMatch(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()
	spec, err := authz.LoadUserFile("../../config/users.yaml")
	if err != nil {
		t.Fatalf("loading config/users.yaml: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE app_user CASCADE`); err != nil {
		t.Fatalf("truncating app_user: %v", err)
	}
	if _, err := authz.Seed(ctx, pool, spec, "test-setup", time.Now().UTC()); err != nil {
		t.Fatalf("seeding users: %v", err)
	}
}

// seedTwoUnresolvedCanonicalEvents writes the minimal FK chain
// (ingest_run, source_batch, source_record, canonical_run) plus two
// unresolved canonical events directly — a controlled fixture for exercising
// persistence and confirmation without needing the full ingest pipeline's
// runtime, which internal/match's other DB tests already exercise for the
// deterministic levels.
func seedTwoUnresolvedCanonicalEvents(t *testing.T, ctx context.Context, pool *pgxpool.Pool) (canonicalA, canonicalB string) {
	t.Helper()
	canonicalA, canonicalB = "l4testcanonicalevta1", "l4testcanonicalevtb1"

	if _, err := pool.Exec(ctx, `
		INSERT INTO ingest_run (run_id, started_at, actor, source_dir, contract_hash, rule_version, transport)
		VALUES ('l4-test-ingest', now(), 'test-setup', 'testdata', $1, $1, 'inprocess')`, testRuleVersion); err != nil {
		t.Fatalf("seeding ingest_run: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO source_batch
			(batch_key, batch_id, partner_code, source_system, business_date,
			 received_count, received_total, accepted_count, accepted_total, quarantined_count,
			 control_total_assertable, sealed, sealed_at, ingest_run_id)
		VALUES ('l4|originator|B1', 'B1', 'P001', 'originator', '2026-09-14',
		        1, '100000.00', 1, '100000.00', 0, false, true, now(), 'l4-test-ingest')`); err != nil {
		t.Fatalf("seeding source_batch a: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO source_batch
			(batch_key, batch_id, partner_code, source_system, business_date,
			 received_count, received_total, accepted_count, accepted_total, quarantined_count,
			 control_total_assertable, sealed, sealed_at, ingest_run_id)
		VALUES ('l4|bank|B2', 'B2', 'P001', 'bank', '2026-09-14',
		        1, '100000.00', 1, '100000.00', 0, false, true, now(), 'l4-test-ingest')`); err != nil {
		t.Fatalf("seeding source_batch b: %v", err)
	}
	fileSHA := strings.Repeat("f", 64)
	if _, err := pool.Exec(ctx, `
		INSERT INTO ingest_file (file_sha256, rel_path, partner_code, source_system, byte_size, row_count, first_seen_at, first_run_id)
		VALUES ($1, 'test/file', 'P001', 'originator', 1, 1, now(), 'l4-test-ingest')`, fileSHA); err != nil {
		t.Fatalf("seeding ingest_file: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO source_record
			(source_record_id, batch_key, partner_code, source_system, business_date, event_time,
			 amount, currency, source_status, raw_location, raw_line, payload_hash, file_sha256, ingest_status, ingested_at, ingest_run_id)
		VALUES (90001, 'l4|originator|B1', 'P001', 'originator', '2026-09-14', now(),
		        '100000.00', 'INR', 'COMPLETED', 'test:a', 'raw-a', repeat('a',64), repeat('f',64), 'accepted', now(), 'l4-test-ingest'),
		       (90002, 'l4|bank|B2', 'P001', 'bank', '2026-09-14', now(),
		        '100000.00', 'INR', 'SETTLED', 'test:b', 'raw-b', repeat('b',64), repeat('f',64), 'accepted', now(), 'l4-test-ingest')
		ON CONFLICT (source_record_id) DO NOTHING`); err != nil {
		t.Fatalf("seeding source_record: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO canonical_run (run_id, started_at, finished_at, actor, rule_version)
		VALUES ('l4-test-canon', now(), now(), 'test-setup', $1)`, testRuleVersion); err != nil {
		t.Fatalf("seeding canonical_run: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO canonical_event
			(canonical_id, source_record_id, partner_code, source_system, event_type, business_date, event_time,
			 amount, currency, source_status, canonical_status, external_ref, raw_location, payload_hash, batch_key,
			 rule_version, canonicalised_at, canonical_run_id, recon_state)
		VALUES ($1, 90001, 'P001', 'originator', 'disbursement', '2026-09-14', now(),
		        '100000.00', 'INR', 'COMPLETED', 'SUCCESS', 'INSTR-XYZ001', 'test:a', repeat('a',64), 'l4|originator|B1',
		        $3, now(), 'l4-test-canon', 'unresolved'),
		       ($2, 90002, 'P001', 'bank', 'disbursement', '2026-09-14', now(),
		        '100000.00', 'INR', 'SETTLED', 'SUCCESS', 'TXN-XYZ001', 'test:b', repeat('b',64), 'l4|bank|B2',
		        $3, now(), 'l4-test-canon', 'unresolved')`,
		canonicalA, canonicalB, testRuleVersion); err != nil {
		t.Fatalf("seeding canonical_event: %v", err)
	}
	return canonicalA, canonicalB
}

// TestConfirmedProposalEntersMatchMemberOnlyAfterConfirmation is the M11
// exit gate's property test against the real database: a level-4 proposal
// sits in match_proposal, untouched, until ConfirmProposal is called by an
// approver — never merely by scoring into the propose band.
func TestConfirmedProposalEntersMatchMemberOnlyAfterConfirmation(t *testing.T) {
	ctx, pool := testPool(t)
	canonicalA, canonicalB := seedTwoUnresolvedCanonicalEvents(t, ctx, pool)
	far := time.Date(2026, 9, 27, 4, 0, 0, 0, time.UTC)

	proposalID := proposalID(canonicalA, canonicalB)
	proposal := Proposal{
		ProposalID: proposalID, CanonicalA: canonicalA, CanonicalB: canonicalB,
		Score: 0.75, Threshold: 0.5, Features: map[string]float64{"partner_match": 1},
	}
	if n, err := persistProposals(ctx, pool, []Proposal{proposal}, "l4-test-run", testRuleVersion, far); err != nil || n != 1 {
		t.Fatalf("persistProposals: n=%d err=%v", n, err)
	}

	// Before confirmation: neither canonical event may appear in
	// match_member, no matter how high its score.
	for _, cid := range []string{canonicalA, canonicalB} {
		n := count(t, ctx, pool, `SELECT count(*) FROM match_member WHERE canonical_id = $1`, cid)
		if n != 0 {
			t.Fatalf("canonical event %s is already in match_member before any confirmation", cid)
		}
	}

	seedUsersForMatch(t, ctx, pool)
	res, err := ConfirmProposal(ctx, pool, proposalID, "anita.fin", testRuleVersion, far)
	if err != nil {
		t.Fatalf("confirm: %v", err)
	}
	if res.MatchGroupID == "" {
		t.Fatal("no match_group_id returned")
	}

	for _, cid := range []string{canonicalA, canonicalB} {
		n := count(t, ctx, pool, `SELECT count(*) FROM match_member WHERE canonical_id = $1 AND match_group_id = $2`, cid, res.MatchGroupID)
		if n != 1 {
			t.Fatalf("canonical event %s is not a member of the confirmed group after confirmation", cid)
		}
		var state string
		if err := pool.QueryRow(ctx, `SELECT recon_state FROM canonical_event WHERE canonical_id = $1`, cid).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != "matched" {
			t.Errorf("canonical event %s recon_state = %q after confirmation, want matched", cid, state)
		}
	}

	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM match_proposal WHERE proposal_id = $1`, proposalID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "confirmed" {
		t.Errorf("proposal status = %q, want confirmed", status)
	}

	n := count(t, ctx, pool, `SELECT count(*) FROM audit_log WHERE action = 'match.level4_confirmed' AND subject_id = $1`, proposalID)
	if n == 0 {
		t.Error("confirmation was not audited")
	}

	// A second confirmation of the same proposal must be refused.
	if _, err := ConfirmProposal(ctx, pool, proposalID, "vikram.fin", testRuleVersion, far); err != ErrProposalAlreadyDecided {
		t.Fatalf("second confirmation: got %v, want ErrProposalAlreadyDecided", err)
	}
}

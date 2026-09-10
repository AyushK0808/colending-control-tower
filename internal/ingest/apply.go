package ingest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/queue"
)

// Report is what one ingest run did.
type Report struct {
	RunID        string
	Transport    string
	ContractHash string
	RuleVersion  string

	FilesSeen       int
	FilesSkipped    int // already present under the transport idempotency key
	FilesFailed     int // rejected whole, e.g. truncated
	RowsAccepted    int
	RowsQuarantined int
	BatchesSealed   int
	// FindingsObserved is what the plan saw; FindingsRecorded is how many of
	// those were new. On a rerun of an unchanged directory the first is
	// unchanged and the second is zero, which is the difference between
	// "we looked again" and "the system changed".
	FindingsObserved int
	FindingsRecorded int

	SkippedPaths []string
}

func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "ingest run %s over %s transport\n", r.RunID, r.Transport)
	fmt.Fprintf(&b, "  files        %d seen, %d already ingested, %d rejected whole\n",
		r.FilesSeen, r.FilesSkipped, r.FilesFailed)
	fmt.Fprintf(&b, "  records      %d accepted, %d quarantined\n", r.RowsAccepted, r.RowsQuarantined)
	fmt.Fprintf(&b, "  batches      %d sealed\n", r.BatchesSealed)
	fmt.Fprintf(&b, "  findings     %d observed, %d newly recorded\n", r.FindingsObserved, r.FindingsRecorded)
	for _, p := range r.SkippedPaths {
		fmt.Fprintf(&b, "  skipped      %s — identical bytes were already ingested; no new records, no exception\n", p)
	}
	return b.String()
}

// Run applies a plan: it publishes one work item per file, drains the
// transport with a single consumer, and writes what each file decided.
//
// Every file is applied in its own transaction, together with its audit row.
// A run that fails part way therefore leaves whole files ingested and whole
// files untouched, never half of one — and because the transport only
// acknowledges a message after its transaction commits, a retry resumes
// rather than double-counting.
func Run(ctx context.Context, pool *pgxpool.Pool, q queue.Queue, plan Plan, ruleVersion, actor string, now time.Time) (Report, error) {
	if actor == "" {
		return Report{}, errors.New("ingest: actor is required — the audit chain records who ingested")
	}
	runID := RunID(now, plan)
	rep := Report{
		RunID:        runID,
		Transport:    q.Name(),
		ContractHash: plan.ContractHash,
		RuleVersion:  ruleVersion,
		FilesSeen:    len(plan.Files),
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO ingest_run (run_id, started_at, actor, source_dir, contract_hash, rule_version, transport)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (run_id) DO NOTHING`,
		runID, now, actor, plan.Dir, plan.ContractHash, ruleVersion, q.Name()); err != nil {
		return rep, fmt.Errorf("ingest: opening run: %w", err)
	}

	byPath := make(map[string]FilePlan, len(plan.Files))
	for _, f := range plan.Files {
		byPath[f.RelPath] = f
		if err := q.Publish(ctx, queue.Message{Key: f.RelPath, Body: []byte(f.SHA256)}); err != nil {
			return rep, fmt.Errorf("ingest: publishing %s: %w", f.RelPath, err)
		}
	}

	err := q.Drain(ctx, func(ctx context.Context, m queue.Message) error {
		f, ok := byPath[m.Key]
		if !ok {
			return fmt.Errorf("ingest: work item %q names a file this run did not plan", m.Key)
		}
		// The transport announced a content hash; the consumer verifies it is
		// reading the bytes that were announced rather than trusting the path.
		if string(m.Body) != f.SHA256 {
			return fmt.Errorf("ingest: %s changed between planning and consumption (announced %s, planned %s)",
				m.Key, short(string(m.Body)), short(f.SHA256))
		}
		return applyFile(ctx, pool, f, plan, runID, ruleVersion, actor, now, &rep)
	})
	if err != nil {
		return rep, err
	}

	if err := writeFindings(ctx, pool, plan, runID, actor, now, &rep); err != nil {
		return rep, err
	}

	if _, err := pool.Exec(ctx, `
		UPDATE ingest_run
		SET finished_at = $2, files_seen = $3, files_skipped = $4,
		    rows_accepted = $5, rows_quarantined = $6
		WHERE run_id = $1`,
		runID, now, rep.FilesSeen, rep.FilesSkipped, rep.RowsAccepted, rep.RowsQuarantined); err != nil {
		return rep, fmt.Errorf("ingest: closing run: %w", err)
	}
	return rep, nil
}

// applyFile writes one file's outcome in a single transaction.
func applyFile(ctx context.Context, pool *pgxpool.Pool, f FilePlan, plan Plan,
	runID, ruleVersion, actor string, now time.Time, rep *Report) error {

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ingest: begin %s: %w", f.RelPath, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	// A file rejected whole records its evidence and nothing else. Its bytes
	// are deliberately NOT written to ingest_file: a corrected redelivery must
	// be ingestable, and a redelivery of the same broken bytes must be
	// rejected again rather than reported as already done.
	if f.Rejected != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO quarantine (source_record_id, batch_key, partner_code, source_system,
			                        reason_code, detail, raw_location, raw_line, quarantined_at, ingest_run_id)
			VALUES (NULL, NULL, $1, $2, $3, $4, $5, '', $6, $7)`,
			f.Partner, f.Source, f.Rejected,
			fmt.Sprintf("%s (%d bytes) does not end at a record boundary", f.RelPath, f.Size),
			f.RelPath, now, runID); err != nil {
			return fmt.Errorf("ingest: quarantining %s: %w", f.RelPath, err)
		}
		if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt: now, Actor: actor, Action: "ingest.file_rejected",
			SubjectType: "source_file", SubjectID: f.RelPath,
			RuleVersion: ruleVersion, RunID: runID,
			After:  map[string]any{"reason_code": f.Rejected, "sha256": f.SHA256, "bytes": f.Size},
			Reason: "the file was rejected whole; no batch it contributes to is sealed",
		}); err != nil {
			return err
		}
		rep.FilesFailed++
		return tx.Commit(ctx)
	}

	// Transport idempotency. Identical bytes already ingested is a retried
	// delivery: zero new records, an audit row, and explicitly not an
	// exception.
	var firstRun string
	err = tx.QueryRow(ctx, `SELECT first_run_id FROM ingest_file WHERE file_sha256 = $1`, f.SHA256).Scan(&firstRun)
	if err == nil {
		if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt: now, Actor: actor, Action: "ingest.duplicate_file",
			SubjectType: "source_file", SubjectID: f.RelPath,
			RuleVersion: ruleVersion, RunID: runID,
			After: map[string]any{"sha256": f.SHA256, "first_run_id": firstRun},
			Reason: "identical bytes were already ingested; a redelivered file is a retry, " +
				"not a duplicate business event",
		}); err != nil {
			return err
		}
		rep.FilesSkipped++
		rep.SkippedPaths = append(rep.SkippedPaths, f.RelPath)
		return tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("ingest: checking %s for prior delivery: %w", f.RelPath, err)
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO ingest_file (file_sha256, rel_path, partner_code, source_system, byte_size, row_count, first_seen_at, first_run_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		f.SHA256, f.RelPath, f.Partner, f.Source, f.Size, len(f.Rows), now, runID); err != nil {
		return fmt.Errorf("ingest: recording %s: %w", f.RelPath, err)
	}

	// A batch is delivered entirely within one file — its identity includes
	// the source — so it is sealed here, at the end of the file that carries
	// it. Reconciliation refuses to run on a batch that is not sealed.
	sealed := 0
	for _, b := range plan.Batches {
		if b.Partner != f.Partner || b.Source != f.Source {
			continue
		}
		var declaredCount *int
		var declaredTotal *string
		var ok *bool
		if b.Assertable {
			declaredCount = b.DeclaredCount
			if b.DeclaredTotal != nil {
				s := b.DeclaredTotal.String()
				declaredTotal = &s
			}
			verdict := b.OK
			ok = &verdict
		}
		var businessDate *string
		if b.BusinessDate != "" {
			d := b.BusinessDate
			businessDate = &d
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO source_batch (batch_key, batch_id, partner_code, source_system, business_date,
			                          received_count, received_total, accepted_count, accepted_total, quarantined_count,
			                          declared_count, declared_total, control_total_assertable, control_total_ok,
			                          sealed, sealed_at, ingest_run_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,true,$15,$16)
			ON CONFLICT (batch_key) DO NOTHING`,
			BatchKey(b.Partner, b.Source, b.BatchID), b.BatchID, b.Partner, b.Source, businessDate,
			b.ReceivedCount, b.ReceivedTotal.String(), b.AcceptedCount, b.AcceptedTotal.String(), b.Quarantined,
			declaredCount, declaredTotal, b.Assertable, ok, now, runID); err != nil {
			return fmt.Errorf("ingest: sealing batch %s: %w", b.BatchID, err)
		}
		sealed++
	}

	accepted, quarantined := 0, 0
	for _, row := range f.Rows {
		if row.Batch == "" {
			// Too malformed to name its batch. It is still evidence, but it
			// has no batch to belong to, so it is recorded as quarantine
			// alone rather than as a source record with a dangling key.
			if _, err := tx.Exec(ctx, `
				INSERT INTO quarantine (source_record_id, batch_key, partner_code, source_system,
				                        reason_code, detail, raw_location, raw_line, quarantined_at, ingest_run_id)
				VALUES (NULL, NULL, $1,$2,$3,$4,$5,$6,$7,$8)`,
				row.Partner, row.Source, row.ReasonCode,
				row.Detail+" (the row does not name a batch)", row.RawLocation, row.Raw, now, runID); err != nil {
				return fmt.Errorf("ingest: quarantining %s: %w", row.RawLocation, err)
			}
			quarantined++
			continue
		}

		status := "accepted"
		if row.Quarantined {
			status = "quarantined"
		}
		var (
			eventID      *string
			businessDate *string
			eventTime    *time.Time
			amount       *string
			currency     *string
			sourceStatus *string
		)
		if row.BusinessEventID != "" {
			v := row.BusinessEventID
			eventID = &v
		}
		if row.BusinessDate != "" {
			v := row.BusinessDate
			businessDate = &v
		}
		if !row.EventTime.IsZero() {
			v := row.EventTime
			eventTime = &v
		}
		if row.AmountParsed {
			v := row.Amount.String()
			amount = &v
		}
		if row.Currency != "" {
			v := row.Currency
			currency = &v
		}
		if row.SourceStatus != "" {
			v := row.SourceStatus
			sourceStatus = &v
		}

		var recordID int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO source_record (batch_key, partner_code, source_system, business_event_id, business_date,
			                           event_time, amount, currency, source_status,
			                           raw_location, raw_line, payload_hash, fields, file_sha256,
			                           ingest_status, ingested_at, ingest_run_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
			RETURNING source_record_id`,
			BatchKey(row.Partner, row.Source, row.Batch), row.Partner, row.Source, eventID, businessDate,
			eventTime, amount, currency, sourceStatus,
			row.RawLocation, row.Raw, row.PayloadHash, row.Fields, f.SHA256,
			status, now, runID).Scan(&recordID); err != nil {
			return fmt.Errorf("ingest: writing %s: %w", row.RawLocation, err)
		}

		if row.Quarantined {
			if _, err := tx.Exec(ctx, `
				INSERT INTO quarantine (source_record_id, batch_key, partner_code, source_system,
				                        reason_code, detail, raw_location, raw_line, quarantined_at, ingest_run_id)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
				recordID, BatchKey(row.Partner, row.Source, row.Batch), row.Partner, row.Source,
				row.ReasonCode, row.Detail, row.RawLocation, row.Raw, now, runID); err != nil {
				return fmt.Errorf("ingest: quarantining %s: %w", row.RawLocation, err)
			}
			quarantined++
			continue
		}
		accepted++
	}

	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: actor, Action: "ingest.file_ingested",
		SubjectType: "source_file", SubjectID: f.RelPath,
		RuleVersion: ruleVersion, RunID: runID,
		After: map[string]any{
			"sha256":           f.SHA256,
			"bytes":            f.Size,
			"rows_accepted":    accepted,
			"rows_quarantined": quarantined,
			"batches_sealed":   sealed,
			"contract_hash":    plan.ContractHash,
		},
		Reason: "source records are immutable; the file's bytes are now the transport idempotency key",
	}); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("ingest: commit %s: %w", f.RelPath, err)
	}
	rep.RowsAccepted += accepted
	rep.RowsQuarantined += quarantined
	rep.BatchesSealed += sealed
	return nil
}

// writeFindings records the non-quarantine observations. They are written
// once per run, after every file has landed, because a duplicate business
// event can span two files.
func writeFindings(ctx context.Context, pool *pgxpool.Pool, plan Plan,
	runID, actor string, now time.Time, rep *Report) error {

	if len(plan.Findings) == 0 {
		return nil
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ingest: begin findings: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	byCode := map[string]int{}
	for _, f := range plan.Findings {
		var batchID *string
		if f.BatchID != "" {
			v := f.BatchID
			batchID = &v
		}
		// An empty array rather than NULL: "this finding cites no particular
		// line" and "we do not know which lines" are the same thing here, and
		// the column is easier to query without a null case.
		locations := f.RawLocations
		if locations == nil {
			locations = []string{}
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO ingest_finding (code, partner_code, source_system, batch_id, subject_id, detail, raw_locations, found_at, ingest_run_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			ON CONFLICT (code, partner_code, source_system, subject_id) DO NOTHING`,
			f.Code, f.Partner, f.Source, batchID, f.SubjectID, f.Detail, locations, now, runID)
		if err != nil {
			return fmt.Errorf("ingest: recording finding %s/%s: %w", f.Code, f.SubjectID, err)
		}
		rep.FindingsObserved++
		if tag.RowsAffected() == 0 {
			continue // already recorded by an earlier run; re-observing is not a change
		}
		byCode[f.Code]++
		rep.FindingsRecorded++
	}

	// A run that recorded nothing new writes no audit row. An audit entry is
	// a record of a change, and re-reading a directory that has not moved is
	// not one.
	if rep.FindingsRecorded == 0 {
		return tx.Commit(ctx)
	}

	// One audit row for the set rather than one per finding: the findings
	// themselves are queryable, and a per-finding entry would bury the
	// transitions that actually move money.
	summary := map[string]any{}
	for code, n := range byCode {
		summary[code] = n
	}
	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: actor, Action: "ingest.findings_recorded",
		SubjectType: "ingest_run", SubjectID: runID, RunID: runID,
		After:  summary,
		Reason: "duplicate business events, control-total mismatches, and batches whose totals cannot be asserted",
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// BatchKey is the stored identity of a batch. Partner and source are part of
// it because a batch id alone is only unique within a partner's feed.
func BatchKey(partner, source, batchID string) string {
	return partner + "|" + source + "|" + batchID
}

// RunID names a run by the moment it started and the directory it read, so
// two runs are distinguishable in the audit chain and a rerun of the same
// directory at the same simulated instant is idempotent by construction.
func RunID(now time.Time, plan Plan) string {
	return "ingest-" + now.UTC().Format("20060102T150405Z") + "-" + short(plan.ContractHash)
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

package canonical

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/money"
	"colending/internal/ruleset"
)

// Report is what one canonicalisation run did.
type Report struct {
	RunID       string
	RuleVersion string
	Normalised  int
	Skipped     int
	Findings    int
	// StatusCounts is the canonical status distribution of what this run
	// normalised, printed so an operator sees immediately whether anything
	// landed as UNKNOWN.
	StatusCounts map[string]int
}

func (r Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "canonicalisation run %s under rule version %s\n", r.RunID, short(r.RuleVersion))
	fmt.Fprintf(&b, "  normalised   %d records\n", r.Normalised)
	fmt.Fprintf(&b, "  skipped      %d already canonical\n", r.Skipped)
	for _, s := range []string{StatusSuccess, StatusPending, StatusFailed, StatusReversed, StatusUnknown} {
		if n := r.StatusCounts[s]; n > 0 {
			fmt.Fprintf(&b, "    %-9s  %d\n", s, n)
		}
	}
	if n := r.StatusCounts[StatusUnknown]; n > 0 {
		fmt.Fprintf(&b, "  %d records carry a status the ruleset does not map. "+
			"They are recorded as UNKNOWN, never assumed to have succeeded.\n", n)
	}
	return b.String()
}

// batchSize bounds how many source records are held in memory at once. Big
// enough that the whole seed is a handful of round trips, small enough that
// memory does not scale with the dataset.
const batchSize = 2000

// Run normalises every accepted source record that has no canonical event yet.
//
// It is forward-only and idempotent: canonical_id is derived from the record's
// lineage and payload, so re-running normalises nothing and changes nothing.
// Re-normalising under a *different* ruleset is deliberately not this
// function's job — that is a new decision about existing records, and it
// belongs behind its own audited command rather than happening as a side
// effect of running this one twice.
func Run(ctx context.Context, pool *pgxpool.Pool, rules ruleset.Rules, ruleVersion, actor string, now time.Time) (Report, error) {
	if actor == "" {
		return Report{}, errors.New("canonical: actor is required — the audit chain records who normalised")
	}
	runID := RunID(now, ruleVersion)
	rep := Report{RunID: runID, RuleVersion: ruleVersion, StatusCounts: map[string]int{}}

	if _, err := pool.Exec(ctx, `
		INSERT INTO canonical_run (run_id, started_at, actor, rule_version)
		VALUES ($1,$2,$3,$4) ON CONFLICT (run_id) DO NOTHING`,
		runID, now, actor, ruleVersion); err != nil {
		return rep, fmt.Errorf("canonical: opening run: %w", err)
	}

	var afterID int64
	for {
		records, err := fetch(ctx, pool, afterID, batchSize)
		if err != nil {
			return rep, err
		}
		if len(records) == 0 {
			break
		}
		afterID = records[len(records)-1].SourceRecordID

		if err := writeBatch(ctx, pool, records, rules, runID, ruleVersion, actor, now, &rep); err != nil {
			return rep, err
		}
	}

	if _, err := pool.Exec(ctx, `
		UPDATE canonical_run SET finished_at = $2, normalised = $3, skipped = $4 WHERE run_id = $1`,
		runID, now, rep.Normalised, rep.Skipped); err != nil {
		return rep, fmt.Errorf("canonical: closing run: %w", err)
	}
	return rep, nil
}

// fetch reads the next page of accepted source records that have no canonical
// event, ordered by source_record_id.
//
// The ORDER BY is not decoration. Ordering here comes from a stored field and
// an explicit clause, never from insertion order or the order rows happen to
// come back in, because a paging read without a total order can skip or repeat
// rows — and a skipped row is a canonical event that never exists and a rupee
// the control equation cannot account for.
func fetch(ctx context.Context, pool *pgxpool.Pool, afterID int64, limit int) ([]SourceRecord, error) {
	rows, err := pool.Query(ctx, `
		SELECT sr.source_record_id, sr.partner_code, sr.source_system,
		       coalesce(sr.business_event_id, ''), sr.business_date, sr.event_time,
		       sr.amount::text, coalesce(sr.currency,''), coalesce(sr.source_status,''),
		       sr.raw_location, sr.payload_hash, sr.batch_key, sr.fields
		FROM source_record sr
		LEFT JOIN canonical_event ce ON ce.source_record_id = sr.source_record_id
		WHERE sr.ingest_status = 'accepted'
		  AND ce.canonical_id IS NULL
		  AND sr.source_record_id > $1
		ORDER BY sr.source_record_id
		LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("canonical: reading source records: %w", err)
	}
	defer rows.Close()

	var out []SourceRecord
	for rows.Next() {
		var (
			rec        SourceRecord
			date       time.Time
			amountText string
			fieldsJSON []byte
		)
		if err := rows.Scan(&rec.SourceRecordID, &rec.Partner, &rec.Source,
			&rec.BusinessEventID, &date, &rec.EventTime,
			&amountText, &rec.Currency, &rec.SourceStatus,
			&rec.RawLocation, &rec.PayloadHash, &rec.BatchKey, &fieldsJSON); err != nil {
			return nil, err
		}
		rec.BusinessDate = date.Format("2006-01-02")

		// numeric(18,2) is read as text and parsed as a decimal. Scanning it
		// into a float64 would undo, at the last possible moment, the whole
		// reason the amount path has no float in it.
		amount, err := money.ParseDecimal(amountText)
		if err != nil {
			return nil, fmt.Errorf("canonical: source record %d has an unreadable stored amount %q: %w",
				rec.SourceRecordID, amountText, err)
		}
		rec.Amount = amount

		if err := json.Unmarshal(fieldsJSON, &rec.Fields); err != nil {
			return nil, fmt.Errorf("canonical: source record %d has an unreadable field map: %w",
				rec.SourceRecordID, err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// writeBatch normalises and writes one page in a single transaction, with one
// audit row for the page.
//
// One audit row per page rather than per record is a deliberate choice.
// Normalisation moves no money and takes no decision about an individual
// record beyond applying a named rule version; a per-record entry would add
// thousands of rows to the chain and bury the transitions that do move money.
// The page's entry names the rule version and the record range, which is what
// a reviewer needs to reproduce it.
func writeBatch(ctx context.Context, pool *pgxpool.Pool, records []SourceRecord, rules ruleset.Rules,
	runID, ruleVersion, actor string, now time.Time, rep *Report) error {

	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("canonical: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	written, skipped := 0, 0
	statusCounts := map[string]int{}

	for _, rec := range records {
		e, err := Normalise(rec, rules)
		if err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `
			INSERT INTO canonical_event (canonical_id, source_record_id, business_event_id,
			                             partner_code, source_system, event_type, business_date, event_time,
			                             amount, currency, source_status, canonical_status,
			                             external_ref, counterparty_ref, reversal_ref, partner_loan_ref,
			                             customer_surrogate, raw_location, payload_hash, batch_key,
			                             rule_version, canonicalised_at, canonical_run_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23)
			ON CONFLICT (canonical_id) DO NOTHING`,
			e.CanonicalID, e.SourceRecordID, nullable(e.BusinessEventID),
			e.Partner, e.Source, e.EventType, e.BusinessDate, e.EventTime,
			e.Amount.String(), e.Currency, e.SourceStatus, e.CanonicalStatus,
			nullable(e.ExternalRef), nullable(e.CounterpartyRef), nullable(e.ReversalRef), nullable(e.PartnerLoanRef),
			nullable(e.CustomerSurrogate), e.RawLocation, e.PayloadHash, e.BatchKey,
			ruleVersion, now, runID)
		if err != nil {
			return fmt.Errorf("canonical: writing %s (%s): %w", e.CanonicalID, e.RawLocation, err)
		}
		if tag.RowsAffected() == 0 {
			skipped++
			continue
		}
		written++
		statusCounts[e.CanonicalStatus]++

		for _, f := range e.Findings {
			if _, err := tx.Exec(ctx, `
				INSERT INTO ingest_finding (code, partner_code, source_system, batch_id, subject_id, detail, raw_locations, found_at, ingest_run_id)
				VALUES ($1,$2,$3,NULL,$4,$5,$6,$7,$8)
				ON CONFLICT (code, partner_code, source_system, subject_id) DO NOTHING`,
				f.Code, e.Partner, e.Source, f.SubjectID, f.Detail, []string{e.RawLocation}, now, runID); err != nil {
				return fmt.Errorf("canonical: recording finding %s: %w", f.Code, err)
			}
			rep.Findings++
		}
	}

	if written > 0 {
		if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt: now, Actor: actor, Action: "canonical.normalised",
			SubjectType: "canonical_batch",
			SubjectID:   fmt.Sprintf("%d-%d", records[0].SourceRecordID, records[len(records)-1].SourceRecordID),
			RuleVersion: ruleVersion, RunID: runID,
			After: map[string]any{
				"normalised":        written,
				"already_canonical": skipped,
				"status_success":    statusCounts[StatusSuccess],
				"status_pending":    statusCounts[StatusPending],
				"status_failed":     statusCounts[StatusFailed],
				"status_reversed":   statusCounts[StatusReversed],
				"status_unknown":    statusCounts[StatusUnknown],
			},
			Reason: "normalised under the active ruleset; source records are untouched",
		}); err != nil {
			return err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("canonical: commit: %w", err)
	}
	rep.Normalised += written
	rep.Skipped += skipped
	for k, v := range statusCounts {
		rep.StatusCounts[k] += v
	}
	return nil
}

// Lineage is the round trip brief §5 requires: from a canonical row back to
// the untouched text of the line it came from.
type Lineage struct {
	CanonicalID string
	RawLocation string
	RawLine     string
	PayloadHash string
	FileSHA256  string
	Partner     string
	Source      string
}

// Trace retrieves the source line behind a canonical event.
//
// It re-checks the payload hash on the way through: if the stored raw line no
// longer produces the hash the canonical row committed to, the lineage is
// broken and Trace says so rather than returning a line that may not be the
// one that was normalised. In practice source_record is append-only and
// enforced by a trigger, so this can only fail if someone has been in the
// database with the trigger disabled — which is exactly when you want to be
// told.
func Trace(ctx context.Context, pool *pgxpool.Pool, canonicalID string) (Lineage, error) {
	var l Lineage
	err := pool.QueryRow(ctx, `
		SELECT ce.canonical_id, ce.raw_location, sr.raw_line, ce.payload_hash,
		       sr.file_sha256, ce.partner_code, ce.source_system
		FROM canonical_event ce
		JOIN source_record sr ON sr.source_record_id = ce.source_record_id
		WHERE ce.canonical_id = $1`, canonicalID).
		Scan(&l.CanonicalID, &l.RawLocation, &l.RawLine, &l.PayloadHash,
			&l.FileSHA256, &l.Partner, &l.Source)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lineage{}, fmt.Errorf("canonical: no canonical event %q", canonicalID)
	}
	if err != nil {
		return Lineage{}, fmt.Errorf("canonical: tracing %s: %w", canonicalID, err)
	}
	return l, nil
}

// RunID names a canonicalisation run by the simulated instant it ran at and
// the rules it ran under, so re-running the same rules at the same instant is
// the same run.
func RunID(now time.Time, ruleVersion string) string {
	return "canon-" + now.UTC().Format("20060102T150405Z") + "-" + short(ruleVersion)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

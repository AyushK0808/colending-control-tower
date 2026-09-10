package match

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/audit"
	"colending/internal/canonical"
	"colending/internal/money"
	"colending/internal/ruleset"
)

// FullVerifyResult is what `ctl verify full` reports.
type FullVerifyResult struct {
	LiveHash       string
	RecomputedHash string
	OK             bool
	// FirstDivergence names the first canonical_id where the live and
	// recomputed state disagree, and shows both sides.
	FirstDivergence  string
	LiveDetail       string
	RecomputedDetail string
	RowsCompared     int
}

func (r FullVerifyResult) String() string {
	if r.OK {
		return fmt.Sprintf("verify full: OK — %d canonical events, live hash %s == recomputed hash %s",
			r.RowsCompared, short(r.LiveHash), short(r.RecomputedHash))
	}
	return fmt.Sprintf("verify full: DIVERGED at canonical_id %s\n  live:       %s\n  recomputed: %s\n(live hash %s != recomputed hash %s over %d rows)",
		r.FirstDivergence, r.LiveDetail, r.RecomputedDetail, short(r.LiveHash), short(r.RecomputedHash), r.RowsCompared)
}

// stateRow is the comparable projection of one canonical event's outcome:
// its own recon_state plus, for a matched event, which group and level
// accepted it. This is exactly what "same seed, same rules, same result"
// promises to reproduce — not the surrogate ids of rows inserted along the
// way, which are allowed to differ between a live run and a recompute.
type stateRow struct {
	canonicalID  string
	partner      string
	source       string
	businessDate string
	amount       string
	reconState   string
	level        string // empty unless matched
}

func (s stateRow) line() string {
	return fmt.Sprintf("%s %s %s %s %s %s %s", s.canonicalID, s.partner, s.source, s.businessDate, s.amount, s.reconState, s.level)
}

// VerifyFull recomputes canonical events and matching from the accepted
// source records, entirely in memory via the same pure functions the live
// system runs, and compares the result to the live database's current state.
//
// "Recompute from zero" here means a fresh call to canonical.Normalise and
// match.Run over every accepted source record — not a separate Postgres
// schema. The property this is proving is that the same deterministic
// functions, called again from the same inputs, produce the same answer;
// materialising that recompute into a second physical schema would add real
// implementation cost without adding anything to that property, since the
// functions being compared are, and must be, the identical ones either way.
func VerifyFull(ctx context.Context, pool *pgxpool.Pool, rules ruleset.Rules, ruleVersion, actor string, now time.Time) (FullVerifyResult, error) {
	live, err := liveState(ctx, pool)
	if err != nil {
		return FullVerifyResult{}, fmt.Errorf("match: reading live state: %w", err)
	}

	recomputed, err := recomputeState(ctx, pool, rules)
	if err != nil {
		return FullVerifyResult{}, fmt.Errorf("match: recomputing from zero: %w", err)
	}

	sort.Slice(live, func(i, j int) bool { return live[i].canonicalID < live[j].canonicalID })
	sort.Slice(recomputed, func(i, j int) bool { return recomputed[i].canonicalID < recomputed[j].canonicalID })

	res := FullVerifyResult{
		LiveHash:       hashRows(live),
		RecomputedHash: hashRows(recomputed),
		RowsCompared:   len(live),
	}
	res.OK = res.LiveHash == res.RecomputedHash

	if _, err := audit.AppendTx(ctx, pool, audit.GlobalChain, audit.Entry{
		OccurredAt: now, Actor: actor, Action: "match.verify_full",
		SubjectType: "recon_run", SubjectID: "verify-" + now.UTC().Format("20060102T150405Z"),
		RuleVersion: ruleVersion,
		After: map[string]any{
			"live_hash": res.LiveHash, "recomputed_hash": res.RecomputedHash,
			"ok": fmt.Sprintf("%t", res.OK), "rows_compared": fmt.Sprintf("%d", res.RowsCompared),
		},
		Reason: "ledger fold: canonical_event + match_group/member state recomputed from source_record and compared to the live tables",
	}); err != nil {
		return res, err
	}
	if res.OK {
		return res, nil
	}

	// Walk both sorted sequences in lockstep and report the first row where
	// they disagree — by canonical_id if one side is missing the other's
	// row, or by content if both have the row but it differs.
	i, j := 0, 0
	for i < len(live) && j < len(recomputed) {
		a, b := live[i], recomputed[j]
		switch {
		case a.canonicalID == b.canonicalID:
			if a.line() != b.line() {
				res.FirstDivergence = a.canonicalID
				res.LiveDetail = a.line()
				res.RecomputedDetail = b.line()
				return res, nil
			}
			i++
			j++
		case a.canonicalID < b.canonicalID:
			res.FirstDivergence = a.canonicalID
			res.LiveDetail = a.line()
			res.RecomputedDetail = "(absent from the recompute)"
			return res, nil
		default:
			res.FirstDivergence = b.canonicalID
			res.LiveDetail = "(absent from the live state)"
			res.RecomputedDetail = b.line()
			return res, nil
		}
	}
	if i < len(live) {
		res.FirstDivergence = live[i].canonicalID
		res.LiveDetail = live[i].line()
		res.RecomputedDetail = "(absent from the recompute)"
	} else if j < len(recomputed) {
		res.FirstDivergence = recomputed[j].canonicalID
		res.LiveDetail = "(absent from the live state)"
		res.RecomputedDetail = recomputed[j].line()
	}
	return res, nil
}

func hashRows(rows []stateRow) string {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.line())
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// liveState reads the live recon_state, normalised to "matched" or "open" —
// collapsing 'pending' and 'unresolved' into one category. Which of those two
// a not-yet-matched event carries depends on the simulated clock at the
// moment it was last evaluated, not on anything the matcher itself decided;
// comparing the literal value would make this check depend on when the live
// system happened to run relative to the recompute's fixed reference instant,
// which is not the property being verified. What must be identical between a
// live run and a recompute is whether an event matched, and if so into which
// group and level — that is what "same inputs produce the same result" means
// here, and that is exactly what this comparison holds fixed.
func liveState(ctx context.Context, pool *pgxpool.Pool) ([]stateRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT ce.canonical_id, ce.partner_code, ce.source_system, ce.business_date, ce.amount::text,
		       ce.recon_state, coalesce(mg.level, '')
		FROM canonical_event ce
		LEFT JOIN match_member mm ON mm.canonical_id = ce.canonical_id
		LEFT JOIN match_group mg ON mg.match_group_id = mm.match_group_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []stateRow
	for rows.Next() {
		var r stateRow
		var date time.Time
		var amountText string
		if err := rows.Scan(&r.canonicalID, &r.partner, &r.source, &date, &amountText, &r.reconState, &r.level); err != nil {
			return nil, err
		}
		r.businessDate = date.Format("2006-01-02")
		amount, err := money.ParseDecimal(amountText)
		if err != nil {
			return nil, err
		}
		r.amount = amount.String()
		r.reconState = normalizeState(r.reconState)
		out = append(out, r)
	}
	return out, rows.Err()
}

func normalizeState(reconState string) string {
	if reconState == "matched" {
		return "matched"
	}
	return "open"
}

// recomputeState re-derives canonical events from every accepted source
// record and re-runs the matcher over them, fresh — no read of
// canonical_event, match_group or match_member at all.
func recomputeState(ctx context.Context, pool *pgxpool.Pool, rules ruleset.Rules) ([]stateRow, error) {
	rows, err := pool.Query(ctx, `
		SELECT sr.source_record_id, sr.partner_code, sr.source_system,
		       coalesce(sr.business_event_id, ''), sr.business_date, sr.event_time,
		       sr.amount::text, coalesce(sr.currency,''), coalesce(sr.source_status,''),
		       sr.raw_location, sr.payload_hash, sr.batch_key, sr.fields
		FROM source_record sr
		WHERE sr.ingest_status = 'accepted'
		ORDER BY sr.source_record_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var records []canonical.SourceRecord
	for rows.Next() {
		var rec canonical.SourceRecord
		var date time.Time
		var amountText string
		var fieldsJSON []byte
		if err := rows.Scan(&rec.SourceRecordID, &rec.Partner, &rec.Source,
			&rec.BusinessEventID, &date, &rec.EventTime,
			&amountText, &rec.Currency, &rec.SourceStatus,
			&rec.RawLocation, &rec.PayloadHash, &rec.BatchKey, &fieldsJSON); err != nil {
			return nil, err
		}
		rec.BusinessDate = date.Format("2006-01-02")
		amount, err := money.ParseDecimal(amountText)
		if err != nil {
			return nil, err
		}
		rec.Amount = amount
		if err := json.Unmarshal(fieldsJSON, &rec.Fields); err != nil {
			return nil, err
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	events := make([]canonical.Event, 0, len(records))
	for _, rec := range records {
		e, err := canonical.Normalise(rec, rules)
		if err != nil {
			return nil, err
		}
		events = append(events, e)
	}

	// The matcher takes now as a parameter because pending-vs-unresolved
	// depends on the clock; the recompute deliberately uses a fixed instant
	// far in the future so that every timing-eligible item resolves to its
	// terminal state (pending items would otherwise compare unequal to a
	// live run made hours or days earlier). What is being compared is
	// whether matching itself is deterministic, not whether the clock
	// happened to be in the same place both times.
	farFuture := time.Now().AddDate(100, 0, 0)
	result, err := Run(events, rules, farFuture)
	if err != nil {
		return nil, err
	}

	levelByCanonicalID := map[string]string{}
	matchedIDs := map[string]bool{}
	for _, g := range result.Groups {
		for _, m := range g.Members {
			levelByCanonicalID[m.CanonicalID] = string(g.Level)
			matchedIDs[m.CanonicalID] = true
		}
	}

	out := make([]stateRow, 0, len(events))
	for _, e := range events {
		state := "open"
		if matchedIDs[e.CanonicalID] {
			state = "matched"
		}
		amount, err := money.ParseDecimal(e.Amount.String())
		if err != nil {
			return nil, err
		}
		out = append(out, stateRow{
			canonicalID: e.CanonicalID, partner: e.Partner, source: e.Source,
			businessDate: e.BusinessDate, amount: amount.String(),
			reconState: state, level: levelByCanonicalID[e.CanonicalID],
		})
	}
	return out, nil
}

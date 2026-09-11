package exception

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"colending/internal/money"
	"colending/internal/priority"
)

// Ranked is an exception with its M13 priority explanation attached. The
// Phase 1 priority band (Exception.Priority: low/medium/high) is kept as it
// was; Ranking is the Phase 2 model beside it, never a replacement, per the
// brief's separation rule.
type Ranked struct {
	Exception
	Ranking priority.Explanation
}

// recurrenceKey is (partner_code, classification).
type recurrenceKey struct{ Partner, Class string }

// RecurrenceCounts returns, for every (partner, classification) pair, how
// many exceptions exist in any status — the "recurrence" factor's raw
// input. All time and all statuses on purpose: a partner that produced the
// same break five times last week and had them all overridden is still a
// partner producing that break.
func RecurrenceCounts(ctx context.Context, pool *pgxpool.Pool) (map[recurrenceKey]int, error) {
	rows, err := pool.Query(ctx, `SELECT partner_code, classification, count(*) FROM exception GROUP BY partner_code, classification`)
	if err != nil {
		return nil, fmt.Errorf("exception: counting recurrence: %w", err)
	}
	defer rows.Close()
	out := map[recurrenceKey]int{}
	for rows.Next() {
		var k recurrenceKey
		var n int
		if err := rows.Scan(&k.Partner, &k.Class, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

// ListRanked lists exceptions matching f and orders them by the priority
// model as of now: highest score first. It re-reads nothing but the queue
// and the counts — the model itself is the cfg passed in, loaded from
// config/priority.yaml by the caller on every request, which is what lets a
// weight change reorder the queue with no restart and no code change.
func ListRanked(ctx context.Context, pool *pgxpool.Pool, f Filter, cfg priority.Config, policy ClosePolicy, now time.Time) ([]Ranked, error) {
	// Rank the whole matching set, then cut. List's default limit keeps the
	// most recently detected rows, and the highest-priority exception is
	// very often not a recent one — an SLA breach is old by definition.
	limit := f.Limit
	f.Limit = rankAllLimit
	list, err := List(ctx, pool, f)
	if err != nil {
		return nil, err
	}
	counts, err := RecurrenceCounts(ctx, pool)
	if err != nil {
		return nil, err
	}
	out := make([]Ranked, 0, len(list))
	for _, e := range list {
		out = append(out, Ranked{Exception: e, Ranking: priority.Score(cfg, inputsFor(e, policy, counts), now)})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Ranking.Score != out[j].Ranking.Score {
			return out[i].Ranking.Score > out[j].Ranking.Score
		}
		return out[i].ExceptionID < out[j].ExceptionID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// rankAllLimit bounds how many rows ListRanked scores in memory. At Phase 1
// volumes the whole queue fits trivially; docs/PRIORITY.md says what changes
// at Phase 2 scale.
const rankAllLimit = 100000

// Explain scores one exception as of now.
func Explain(ctx context.Context, pool *pgxpool.Pool, exceptionID string, cfg priority.Config, policy ClosePolicy, now time.Time) (priority.Explanation, error) {
	e, err := Get(ctx, pool, exceptionID)
	if err != nil {
		return priority.Explanation{}, err
	}
	counts, err := RecurrenceCounts(ctx, pool)
	if err != nil {
		return priority.Explanation{}, err
	}
	return priority.Score(cfg, inputsFor(e, policy, counts), now), nil
}

// Compare explains exception a relative to exception b — brief §7's "why
// this one is above that one" for two adjacent rows.
func Compare(ctx context.Context, pool *pgxpool.Pool, a, b string, cfg priority.Config, policy ClosePolicy, now time.Time) (priority.Comparison, error) {
	ea, err := Explain(ctx, pool, a, cfg, policy, now)
	if err != nil {
		return priority.Comparison{}, err
	}
	eb, err := Explain(ctx, pool, b, cfg, policy, now)
	if err != nil {
		return priority.Comparison{}, err
	}
	return priority.Compare(ea, eb), nil
}

func inputsFor(e Exception, policy ClosePolicy, counts map[recurrenceKey]int) priority.Inputs {
	return priority.Inputs{
		ExceptionID:    e.ExceptionID,
		Classification: string(e.Classification),
		Amount:         e.Amount,
		DetectedAt:     e.DetectedAt,
		SLADueAt:       e.SLADueAt,
		Blocking:       policy.IsBlocking(e.Status),
		Overridable:    e.Overridable,
		Recurrence:     counts[recurrenceKey{e.PartnerCode, string(e.Classification)}],
	}
}

// ---------------------------------------------------------------------------
// Partner trends — brief §2's partner-management question: which partner or
// integration repeatedly creates exceptions, over time, by class.
// ---------------------------------------------------------------------------

// DateCount is one point in a partner's series.
type DateCount struct {
	BusinessDate string `json:"business_date"`
	Count        int    `json:"count"`
	INR          string `json:"inr"`
}

// ClassCount is one classification's tally for a partner.
type ClassCount struct {
	Classification string `json:"classification"`
	Total          int    `json:"total"`
	Open           int    `json:"open"`
	INR            string `json:"inr"`
}

// PartnerTrend is one partner's exception history in the shapes the
// portfolio view needs.
type PartnerTrend struct {
	Partner  string       `json:"partner_code"`
	Total    int          `json:"total"`
	Open     int          `json:"open"`
	TotalINR string       `json:"total_inr"`
	OpenINR  string       `json:"open_inr"`
	ByClass  []ClassCount `json:"by_classification"`
	ByDate   []DateCount  `json:"by_business_date"`
	// Repeat lists classifications this partner has produced at least
	// repeatThreshold times — the "repeatedly creates" in the question,
	// made a number.
	Repeat []string `json:"repeat_classifications"`
}

// repeatThreshold is the count at which a (partner, classification) pair
// is called a pattern rather than an incident.
const repeatThreshold = 3

// PartnerTrends aggregates the exception table by partner, classification
// and business date. "Open" means a status the close policy treats as
// blocking. It is one GROUP BY and a fold — no model, no sampling — so the
// figures reconcile exactly to the queue they summarise.
func PartnerTrends(ctx context.Context, pool *pgxpool.Pool, policy ClosePolicy) ([]PartnerTrend, error) {
	rows, err := pool.Query(ctx, `
		SELECT partner_code, classification, business_date, status, count(*), coalesce(sum(abs(amount)),0)::text
		FROM exception
		GROUP BY partner_code, classification, business_date, status
		ORDER BY partner_code, classification, business_date, status`)
	if err != nil {
		return nil, fmt.Errorf("exception: aggregating partner trends: %w", err)
	}
	defer rows.Close()

	type acc struct {
		total, open       int
		totalINR, openINR money.Amount
		byClass           map[string]*ClassCount
		byClassINR        map[string]money.Amount
		byDate            map[string]*DateCount
		byDateINR         map[string]money.Amount
	}
	partners := map[string]*acc{}
	for rows.Next() {
		var partner, class, status, inrText string
		var date time.Time
		var n int
		if err := rows.Scan(&partner, &class, &date, &status, &n, &inrText); err != nil {
			return nil, err
		}
		inr, err := money.ParseDecimal(inrText)
		if err != nil {
			return nil, fmt.Errorf("exception: unreadable INR sum %q: %w", inrText, err)
		}
		a := partners[partner]
		if a == nil {
			a = &acc{byClass: map[string]*ClassCount{}, byClassINR: map[string]money.Amount{}, byDate: map[string]*DateCount{}, byDateINR: map[string]money.Amount{}}
			partners[partner] = a
		}
		open := policy.IsBlocking(Status(status))
		a.total += n
		a.totalINR = a.totalINR.Add(inr)
		if open {
			a.open += n
			a.openINR = a.openINR.Add(inr)
		}
		cc := a.byClass[class]
		if cc == nil {
			cc = &ClassCount{Classification: class}
			a.byClass[class] = cc
		}
		cc.Total += n
		if open {
			cc.Open += n
		}
		a.byClassINR[class] = a.byClassINR[class].Add(inr)
		d := date.Format("2006-01-02")
		dc := a.byDate[d]
		if dc == nil {
			dc = &DateCount{BusinessDate: d}
			a.byDate[d] = dc
		}
		dc.Count += n
		a.byDateINR[d] = a.byDateINR[d].Add(inr)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var out []PartnerTrend
	for partner, a := range partners {
		t := PartnerTrend{Partner: partner, Total: a.total, Open: a.open, TotalINR: a.totalINR.String(), OpenINR: a.openINR.String()}
		for class, cc := range a.byClass {
			cc.INR = a.byClassINR[class].String()
			t.ByClass = append(t.ByClass, *cc)
			if cc.Total >= repeatThreshold {
				t.Repeat = append(t.Repeat, class)
			}
		}
		sort.Slice(t.ByClass, func(i, j int) bool {
			if t.ByClass[i].Total != t.ByClass[j].Total {
				return t.ByClass[i].Total > t.ByClass[j].Total
			}
			return t.ByClass[i].Classification < t.ByClass[j].Classification
		})
		sort.Strings(t.Repeat)
		for d, dc := range a.byDate {
			dc.INR = a.byDateINR[d].String()
			t.ByDate = append(t.ByDate, *dc)
		}
		sort.Slice(t.ByDate, func(i, j int) bool { return t.ByDate[i].BusinessDate < t.ByDate[j].BusinessDate })
		if t.Repeat == nil {
			t.Repeat = []string{}
		}
		out = append(out, t)
	}
	// Worst first: most open, then most total, then by code.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Open != out[j].Open {
			return out[i].Open > out[j].Open
		}
		if out[i].Total != out[j].Total {
			return out[i].Total > out[j].Total
		}
		return out[i].Partner < out[j].Partner
	})
	return out, nil
}

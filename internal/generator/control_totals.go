package generator

import (
	"fmt"
	"sort"
)

// finalizeControlTotals computes, for every batch actually emitted, the
// control total a partner with EmitsControlTotals would declare: exactly the
// count and sum of what was written. A partner whose quirk sets
// EmitsControlTotals false gets no entry at all for that batch — modelled as
// "not assertable", never as a silently balanced zero.
func finalizeControlTotals(cfg Config, quirks map[string]Quirk, res *Result) {
	type key struct{ partner, source, batch string }
	counts := map[key]int{}
	totals := map[key]int64{}

	for partner, recs := range res.Originator {
		style := quirks[partner].Amount
		for _, r := range recs {
			k := key{partner, "originator", r.Batch}
			counts[k]++
			totals[k] += parseAmountPaise(r.Amount, style)
		}
	}
	for partner, recs := range res.LMS {
		style := quirks[partner].Amount
		for _, r := range recs {
			k := key{partner, "lms", r.Batch}
			counts[k]++
			totals[k] += parseAmountPaise(r.BookedAmount, style)
		}
	}
	for partner, recs := range res.Bank {
		style := quirks[partner].Amount
		for _, r := range recs {
			k := key{partner, "bank", r.Batch}
			counts[k]++
			totals[k] += parseAmountPaise(r.DebitAmount, style)
		}
	}

	keys := make([]key, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].partner != keys[j].partner {
			return keys[i].partner < keys[j].partner
		}
		if keys[i].source != keys[j].source {
			return keys[i].source < keys[j].source
		}
		return keys[i].batch < keys[j].batch
	})

	for _, k := range keys {
		quirk, ok := quirks[k.partner]
		if !ok || !quirk.EmitsControlTotals {
			res.ControlTotals[k.partner][k.source] = append(res.ControlTotals[k.partner][k.source], ControlTotalEntry{
				BatchID:    k.batch,
				Assertable: false,
			})
			continue
		}
		count := counts[k]
		total := totals[k]
		res.ControlTotals[k.partner][k.source] = append(res.ControlTotals[k.partner][k.source], ControlTotalEntry{
			BatchID:            k.batch,
			DeclaredCount:      &count,
			DeclaredTotalPaise: &total,
			Assertable:         true,
		})
	}
}

// applyControlTotalMismatches corrupts cfg.Anomalies.ControlTotal declared
// batch totals after the fact, so the declared figure a partner asserts no
// longer matches what was actually emitted for that batch. Only batches that
// assert a total at all are eligible — corrupting an already-absent trailer
// is not a distinct anomaly.
func applyControlTotalMismatches(cfg Config, streams Streams, res *Result) {
	n := cfg.Anomalies.ControlTotal
	if n == 0 {
		return
	}

	type ref struct {
		partner, source string
		idx             int
	}
	var eligible []ref
	for _, p := range res.Partners {
		for _, source := range []string{"originator", "lms", "bank"} {
			for i, e := range res.ControlTotals[p][source] {
				if e.Assertable {
					eligible = append(eligible, ref{p, source, i})
				}
			}
		}
	}
	sort.Slice(eligible, func(i, j int) bool {
		if eligible[i].partner != eligible[j].partner {
			return eligible[i].partner < eligible[j].partner
		}
		if eligible[i].source != eligible[j].source {
			return eligible[i].source < eligible[j].source
		}
		return eligible[i].idx < eligible[j].idx
	})
	if n > len(eligible) {
		n = len(eligible)
	}

	used := map[int]bool{}
	picked, err := pickUnique(streams.Anomaly, len(eligible), n, used)
	if err != nil {
		return
	}

	for _, p := range picked {
		r := eligible[p]
		entry := &res.ControlTotals[r.partner][r.source][r.idx]
		corrupted := *entry.DeclaredTotalPaise + 9_901 // a deliberate, nonzero delta
		entry.DeclaredTotalPaise = &corrupted

		res.GroundTruth = append(res.GroundTruth, groundTruth(
			ClassControlTotal, entry.BatchID, r.partner, "",
			fmt.Sprintf("declared total for %s batch %s does not match the sum of its records", r.source, entry.BatchID), nil,
		))
	}
}

// parseAmountPaise reads back an emitted amount string as paise, honouring
// which of the three formats it was written in: AmountPaiseInteger is
// already paise with no decimal point, while the other two styles are
// rupee.paise decimal strings. Used only to compute declared totals and
// reports at generation time — this is the generator checking its own
// arithmetic, not a stand-in for the M4 decimal parser.
func parseAmountPaise(amount string, style AmountStyle) int64 {
	if style == AmountPaiseInteger {
		var paise int64
		fmt.Sscanf(amount, "%d", &paise)
		return paise
	}

	var rupees, paise int64
	neg := false
	if len(amount) > 0 && amount[0] == '-' {
		neg = true
		amount = amount[1:]
	}
	dot := -1
	for i, c := range amount {
		if c == '.' {
			dot = i
			break
		}
	}
	if dot < 0 {
		fmt.Sscanf(amount, "%d", &rupees)
	} else {
		fmt.Sscanf(amount[:dot], "%d", &rupees)
		fracStr := amount[dot+1:]
		if len(fracStr) >= 2 {
			fmt.Sscanf(fracStr[:2], "%d", &paise)
		} else if len(fracStr) == 1 {
			fmt.Sscanf(fracStr, "%d", &paise)
			paise *= 10
		}
	}
	total := rupees*100 + paise
	if neg {
		total = -total
	}
	return total
}

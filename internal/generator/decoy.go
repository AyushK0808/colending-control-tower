package generator

import (
	"fmt"
	"sort"
	"time"
)

// decoyGroup is a set of unrelated instructions, same partner and business
// date, whose amounts happen to sum to a fabricated bank debit that is not
// related to any of them. It exists to force corroboration into the
// composite matcher (M5): arithmetic sum alone must never be sufficient to
// accept a match.
type decoyGroup struct {
	Partner      string
	BusinessDate string
	Members      []int // indices into the population
	TotalPaise   int64
}

// applyDecoys constructs cfg.Decoy.Count decoy bank records. Member
// instructions are deliberately left otherwise untouched — they keep their
// own normal, unperturbed happy-path bank leg — so the decoy is purely an
// additional, unrelated record for the matcher to correctly reject.
//
// Decoys draw only from streams.Decoy, never streams.Anomaly, so the decoy
// count can change without reshuffling which record-level anomalies land
// where.
func applyDecoys(cfg Config, streams Streams, population []Instruction, quirks map[string]Quirk, loc *time.Location, res *Result) {
	if cfg.Decoy.Count == 0 {
		return
	}

	buckets := map[string][]int{}
	for i, inst := range population {
		key := inst.Partner + "|" + inst.BusinessDate
		buckets[key] = append(buckets[key], i)
	}
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return
	}

	for n := 0; n < cfg.Decoy.Count; n++ {
		key := keys[streams.Decoy.IntN(len(keys))]
		candidates := buckets[key]
		legs := cfg.Decoy.LegsPerDecoy
		if legs > len(candidates) {
			legs = len(candidates)
		}
		if legs < 2 {
			continue
		}

		// Sample `legs` distinct members from this bucket without disturbing
		// their own happy-path records.
		chosen := map[int]bool{}
		var total int64
		var related []string
		var partner, date string
		anchor := -1
		for len(chosen) < legs {
			idx := candidates[streams.Decoy.IntN(len(candidates))]
			if chosen[idx] {
				continue
			}
			chosen[idx] = true
			if anchor < 0 {
				anchor = idx
			}
			inst := population[idx]
			partner, date = inst.Partner, inst.BusinessDate
			total += inst.AmountPaise
			related = append(related, inst.BusinessEventID)
		}
		sort.Strings(related)

		txnRef := fmt.Sprintf("TXN-DEC-%s-%03d", partner, n+1)
		quirk := quirks[partner]
		b, err := buildBank(population[anchor], quirk, loc, txnRef, "", total)
		if err != nil {
			continue
		}
		res.Bank[partner] = append(res.Bank[partner], b)

		res.GroundTruth = append(res.GroundTruth, groundTruth(
			ClassDecoy, txnRef, partner, date,
			"unrelated instructions whose amounts sum to this debit by coincidence; not related", related,
		))
	}
}

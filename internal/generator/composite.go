package generator

import (
	"fmt"
	"sort"
	"time"
)

// splitPaise divides total paise into n legs that sum exactly to total: the
// first n-1 legs floor to equal shares and the remainder lands on the last
// leg. Working in integer paise throughout — never float64 — is what makes
// "exact by construction" true rather than "exact by luck".
func splitPaise(total int64, n int) []int64 {
	legs := make([]int64, n)
	base := total / int64(n)
	remainder := total - base*int64(n)
	for i := 0; i < n; i++ {
		legs[i] = base
	}
	legs[n-1] += remainder
	return legs
}

// compositeShape names the three shapes brief §5/§6 require.
type compositeShape int

const (
	shapeReferencedSplit compositeShape = iota
	shapeUnreferencedSplit
	shapeNetSettlement
)

// applyComposites carves out the three composite shapes from population,
// marking every consumed index in used so the record-level anomaly pass
// never lands on an instruction composite generation already claimed.
func applyComposites(cfg Config, streams Streams, population []Instruction, quirks map[string]Quirk, loc *time.Location, used map[int]bool, res *Result) error {
	if err := applySplits(cfg, streams, population, quirks, loc, used, res, shapeReferencedSplit, cfg.Composite.ReferencedSplitCount); err != nil {
		return err
	}
	if err := applySplits(cfg, streams, population, quirks, loc, used, res, shapeUnreferencedSplit, cfg.Composite.UnreferencedSplitCount); err != nil {
		return err
	}
	return applyNetSettlements(cfg, streams, population, quirks, loc, used, res)
}

func applySplits(cfg Config, streams Streams, population []Instruction, quirks map[string]Quirk, loc *time.Location, used map[int]bool, res *Result, shape compositeShape, count int) error {
	if count == 0 {
		return nil
	}
	indices, err := pickUnique(streams.Anomaly, len(population), count, used)
	if err != nil {
		return fmt.Errorf("generator: composite split selection: %w", err)
	}

	for _, idx := range indices {
		inst := population[idx]
		quirk := quirks[inst.Partner]
		ids := deterministicIDs(inst)

		o, err := buildOriginator(inst, quirk, loc, ids.instructionID)
		if err != nil {
			return err
		}
		l, err := buildLMS(inst, quirk, loc, ids.internalLoanID, ids.bookingID)
		if err != nil {
			return err
		}
		res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
		res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)

		legs := cfg.Composite.MinLegs
		if cfg.Composite.MaxLegs > cfg.Composite.MinLegs {
			legs = cfg.Composite.MinLegs + streams.Anomaly.IntN(cfg.Composite.MaxLegs-cfg.Composite.MinLegs+1)
		}
		amounts := splitPaise(inst.AmountPaise, legs)

		linkedRef := ids.instructionID
		desc := "referenced split"
		if shape == shapeUnreferencedSplit {
			linkedRef = ""
			desc = "unreferenced split"
		}
		for leg := 0; leg < legs; leg++ {
			txnRef := fmt.Sprintf("%s-L%d", ids.transactionRef, leg+1)
			b, err := buildBank(inst, quirk, loc, txnRef, linkedRef, amounts[leg])
			if err != nil {
				return err
			}
			res.Bank[inst.Partner] = append(res.Bank[inst.Partner], b)
		}

		res.GroundTruth = append(res.GroundTruth, groundTruth(
			ClassCompositeMatch, inst.BusinessEventID, inst.Partner, inst.BusinessDate,
			fmt.Sprintf("%s into %d legs, legs sum exactly to the instruction amount", desc, legs), nil,
		))
	}
	return nil
}

func applyNetSettlements(cfg Config, streams Streams, population []Instruction, quirks map[string]Quirk, loc *time.Location, used map[int]bool, res *Result) error {
	count := cfg.Composite.NetSettlementCount
	if count == 0 {
		return nil
	}

	buckets := map[string][]int{}
	for i, inst := range population {
		key := inst.Partner + "|" + inst.BusinessDate
		buckets[key] = append(buckets[key], i)
	}
	// Deterministic iteration order over the bucket keys.
	keys := make([]string, 0, len(buckets))
	for k := range buckets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	made := 0
	// Cycle through buckets repeatedly — one pass forms at most one group per
	// bucket, and a config can reasonably ask for more groups than there are
	// (partner, business_date) buckets.
	maxPasses := (count + len(keys)) * 4
	for pass := 0; made < count && pass < maxPasses; pass++ {
		key := keys[pass%len(keys)]
		var avail []int
		for _, idx := range buckets[key] {
			if !used[idx] {
				avail = append(avail, idx)
			}
		}
		if len(avail) < cfg.Composite.MinLegs {
			continue
		}
		groupSize := cfg.Composite.MinLegs
		if cfg.Composite.MaxLegs > cfg.Composite.MinLegs {
			span := cfg.Composite.MaxLegs - cfg.Composite.MinLegs + 1
			groupSize = cfg.Composite.MinLegs + streams.Anomaly.IntN(span)
		}
		if groupSize > len(avail) {
			groupSize = len(avail)
		}

		members := avail[:groupSize]
		var total int64
		var relatedIDs []string
		var partner, date string
		for _, idx := range members {
			used[idx] = true
			inst := population[idx]
			partner, date = inst.Partner, inst.BusinessDate
			quirk := quirks[inst.Partner]
			ids := deterministicIDs(inst)
			o, err := buildOriginator(inst, quirk, loc, ids.instructionID)
			if err != nil {
				return err
			}
			l, err := buildLMS(inst, quirk, loc, ids.internalLoanID, ids.bookingID)
			if err != nil {
				return err
			}
			res.Originator[inst.Partner] = append(res.Originator[inst.Partner], o)
			res.LMS[inst.Partner] = append(res.LMS[inst.Partner], l)
			total += inst.AmountPaise
			relatedIDs = append(relatedIDs, inst.BusinessEventID)
		}

		txnRef := fmt.Sprintf("TXN-NET-%s-%03d", partner, made+1)
		quirk := quirks[partner]
		b, err := buildBank(population[members[0]], quirk, loc, txnRef, "", total)
		if err != nil {
			return err
		}
		res.Bank[partner] = append(res.Bank[partner], b)

		res.GroundTruth = append(res.GroundTruth, groundTruth(
			ClassCompositeMatch, txnRef, partner, date,
			fmt.Sprintf("many-to-one net settlement of %d instructions", len(members)), relatedIDs,
		))
		made++
	}
	if made < count {
		return fmt.Errorf("generator: only formed %d of %d requested net-settlement groups; increase population or reduce net_settlement_count", made, count)
	}
	return nil
}

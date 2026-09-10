package generator

import (
	"fmt"
	"time"
)

// applyOrphanReversals adds cfg.Anomalies.OrphanReversal standalone bank
// records: a reversal with no originating instruction anywhere in the feed.
// These are not derived from any population instruction, so they draw
// entirely from streams.Anomaly.
func applyOrphanReversals(cfg Config, streams Streams, loc *time.Location, res *Result) error {
	n := cfg.Anomalies.OrphanReversal
	if n == 0 {
		return nil
	}
	if len(res.Partners) == 0 || len(res.BusinessDates) == 0 {
		return fmt.Errorf("generator: cannot place orphan reversals with no partners or business dates")
	}

	for i := 0; i < n; i++ {
		partner := res.Partners[i%len(res.Partners)]
		date := res.BusinessDates[i%len(res.BusinessDates)]
		quirk := quirkFor(indexOf(res.Partners, partner))

		moment, err := businessMoment(date, 9*60+streams.Anomaly.IntN(8*60), loc)
		if err != nil {
			return err
		}
		amountPaise := int64(1_000_00) + streams.Anomaly.Int64N(50_000_00)

		txnRef := fmt.Sprintf("TXN-ORPH-%s-%03d", partner, i+1)
		reversalRef := fmt.Sprintf("REV-%s-%03d", partner, i+1)

		res.Bank[partner] = append(res.Bank[partner], BankRecord{
			TransactionRef:       txnRef,
			LinkedInstructionRef: "",
			ValueTime:            formatTime(moment, quirk.Time),
			DebitAmount:          formatAmount(amountPaise, quirk.Amount),
			Status:               "REVERSED",
			ReversalRef:          reversalRef,
			Batch:                batchID(partner, date, "bank"),
		})

		res.GroundTruth = append(res.GroundTruth, groundTruth(
			ClassOrphanReversal, txnRef, partner, date,
			"a reversal with no originating instruction in any feed", nil,
		))
	}
	return nil
}

func indexOf(ss []string, s string) int {
	for i, v := range ss {
		if v == s {
			return i
		}
	}
	return 0
}

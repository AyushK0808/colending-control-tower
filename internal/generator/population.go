package generator

import (
	"fmt"

	"colending/internal/events"
)

// Instruction is one canonical disbursement instruction before any anomaly
// or composite shaping is applied. It is the seed every source record for a
// given business event is built from.
type Instruction struct {
	BusinessEventID string
	Partner         string
	PartnerLoanRef  string
	EventType       string
	BusinessDate    string // YYYY-MM-DD
	AmountPaise     int64
	Currency        string
	// InstructionMinute is minutes since local midnight on BusinessDate, used
	// by the per-source timestamp formatters. Held as an offset rather than a
	// time.Time so no package here ever touches the wall clock.
	InstructionMinute int
}

const eventTypeDisbursement = "disbursement"

// GeneratePopulation builds the base population, spread evenly across
// business dates and partners. It reads only from streams.Population and
// streams.Amounts and streams.Timing — never streams.Anomaly or
// streams.Decoy — so that changing an anomaly rate or the decoy count can
// never change who exists in the population.
func GeneratePopulation(cfg Config, streams Streams) ([]Instruction, error) {
	n := cfg.Population.InstructionCount
	out := make([]Instruction, 0, n)
	seenRef := make(map[string]bool, n)

	for i := 0; i < n; i++ {
		partner := cfg.Partners[i%len(cfg.Partners)]
		// The date advances only once the partner cycle has come round, so
		// partner and business date are independent. Indexing both by i
		// correlates them perfectly whenever the two counts share a factor —
		// with three partners and three dates every partner would trade on
		// exactly one day, which quietly makes a (partner, business_date)
		// partition the same thing as a partner partition and would let the
		// M5 matcher look far better than it is.
		date := cfg.BusinessDates[(i/len(cfg.Partners))%len(cfg.BusinessDates)]

		var ref string
		for {
			ref = loanReference(streams.Population)
			key := partner + "|" + ref
			if !seenRef[key] {
				seenRef[key] = true
				break
			}
		}

		amount := cfg.Population.MinAmountPaise +
			streams.Amounts.Int64N(cfg.Population.MaxAmountPaise-cfg.Population.MinAmountPaise+1)

		// Instructions land in the first three quarters of the business day, so
		// the timing-difference injector has room to push a copy past cut-off
		// without leaving the calendar date.
		minute := streams.Timing.IntN(16 * 60)

		inst := Instruction{
			Partner:           partner,
			PartnerLoanRef:    ref,
			EventType:         eventTypeDisbursement,
			BusinessDate:      date,
			AmountPaise:       amount,
			Currency:          "INR",
			InstructionMinute: minute,
		}
		out = append(out, inst)
	}
	return withBusinessEventIDs(out), nil
}

func withBusinessEventIDs(instructions []Instruction) []Instruction {
	for i := range instructions {
		inst := &instructions[i]
		inst.BusinessEventID = events.BusinessEventID(inst.Partner, inst.PartnerLoanRef, inst.EventType, inst.BusinessDate)
	}
	return instructions
}

// AmountRupees renders paise as a canonical 2dp rupee decimal string, the
// form every partner-quirked amount representation is derived from.
func (i Instruction) AmountRupees() string {
	return fmt.Sprintf("%d.%02d", i.AmountPaise/100, i.AmountPaise%100)
}

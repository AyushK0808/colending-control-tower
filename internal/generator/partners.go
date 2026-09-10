package generator

// AmountStyle is how a partner's feed represents a monetary amount. The
// three styles mirror the brief's partner format matrix and, deliberately,
// the three traps M3/M4 are built to catch.
type AmountStyle int

const (
	AmountRupeeDecimal AmountStyle = iota // "1250.50"
	AmountPaiseInteger                    // "125050"
	AmountFloatToken                      // "1250.5" — never parse this through float64 downstream
)

// TimeStyle is how a partner's feed represents a timestamp.
type TimeStyle int

const (
	TimeOffset      TimeStyle = iota // RFC3339 with an explicit +05:30 offset
	TimeEpochMillis                  // Unix epoch milliseconds, always UTC
	TimeNaiveLocal                   // "2006-01-02 15:04:05", no offset, IST implied
)

// Quirk is one partner's format contract across all three source feeds.
type Quirk struct {
	Amount             AmountStyle
	Time               TimeStyle
	EmitsControlTotals bool
}

// quirkFor cycles three fixed quirk profiles across however many partners a
// config defines, so any config with >=3 partners exercises all three format
// traps regardless of how many partners it adds beyond that.
func quirkFor(partnerIndex int) Quirk {
	switch partnerIndex % 3 {
	case 0:
		return Quirk{Amount: AmountRupeeDecimal, Time: TimeOffset, EmitsControlTotals: true}
	case 1:
		return Quirk{Amount: AmountPaiseInteger, Time: TimeEpochMillis, EmitsControlTotals: true}
	default:
		// The partner that declares no control totals at all: the exit gate
		// requires this be modelled as control_total_assertable = false, never
		// as a silently balanced zero.
		return Quirk{Amount: AmountFloatToken, Time: TimeNaiveLocal, EmitsControlTotals: false}
	}
}

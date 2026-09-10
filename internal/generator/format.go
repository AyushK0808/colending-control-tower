package generator

import (
	"fmt"
	"time"
)

// formatAmount renders paise in the style a given quirk's partner feed uses.
// AmountFloatToken intentionally loses nothing here — the token is written
// as an exact decimal string — because the trap this models is downstream:
// a consumer that parses it through float64 rather than a decimal type.
func formatAmount(paise int64, style AmountStyle) string {
	switch style {
	case AmountPaiseInteger:
		return fmt.Sprintf("%d", paise)
	case AmountFloatToken:
		return fmt.Sprintf("%d.%02d", paise/100, paise%100)
	default: // AmountRupeeDecimal
		return fmt.Sprintf("%d.%02d", paise/100, paise%100)
	}
}

// formatTime renders t (already resolved to the business timezone) in the
// style a given quirk's partner feed uses.
func formatTime(t time.Time, style TimeStyle) string {
	switch style {
	case TimeEpochMillis:
		return fmt.Sprintf("%d", t.UnixMilli())
	case TimeNaiveLocal:
		return t.Format("2006-01-02 15:04:05")
	default: // TimeOffset
		return t.Format(time.RFC3339)
	}
}

// businessMoment resolves a business date + minute-of-day offset to an
// absolute instant in loc. It never touches the wall clock: the only inputs
// are the literal business date from config and a minute offset drawn from
// the timing stream.
func businessMoment(businessDate string, minute int, loc *time.Location) (time.Time, error) {
	d, err := time.ParseInLocation("2006-01-02", businessDate, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("generator: business_date %q: %w", businessDate, err)
	}
	return d.Add(time.Duration(minute) * time.Minute), nil
}

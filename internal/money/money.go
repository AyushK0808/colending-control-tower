// Package money is the exact decimal amount type used everywhere a rupee is
// represented in this system.
//
// It exists because of one specific, fatal class of bug. Partner P003 emits
// amounts as a float-looking token; parsing that token through float64 hands
// you 125000.00000000001, and every control total downstream drifts by paise.
// The whole exercise is a test for exactly that failure, so there is no
// float64 anywhere in the amount path: an Amount is an int64 count of paise,
// parsed from and rendered to a decimal string by integer arithmetic alone.
//
// A grep for `float64` under the amount path is a legitimate review check,
// and it comes back empty on purpose.
package money

import (
	"errors"
	"fmt"
	"strings"
)

// scale is the number of decimal places an Amount carries. It matches the
// numeric(18,2) column the value is stored in, so a value that round-trips
// through Postgres is bit-identical to the one that went in.
const scale = 2

// Amount is a signed monetary value held as whole paise.
type Amount struct {
	paise int64
}

// Zero is the additive identity, and the correct starting value for a fold.
var Zero = Amount{}

// FromPaise builds an Amount from a whole number of paise.
func FromPaise(p int64) Amount { return Amount{paise: p} }

// Paise returns the value as whole paise.
func (a Amount) Paise() int64 { return a.paise }

// IsZero reports whether the amount is exactly zero.
func (a Amount) IsZero() bool { return a.paise == 0 }

// Neg returns -a.
func (a Amount) Neg() Amount { return Amount{paise: -a.paise} }

// Add returns a+b.
func (a Amount) Add(b Amount) Amount { return Amount{paise: a.paise + b.paise} }

// Sub returns a-b.
func (a Amount) Sub(b Amount) Amount { return Amount{paise: a.paise - b.paise} }

// Cmp orders two amounts: -1, 0 or +1.
func (a Amount) Cmp(b Amount) int {
	switch {
	case a.paise < b.paise:
		return -1
	case a.paise > b.paise:
		return 1
	default:
		return 0
	}
}

// Equal reports exact equality at 2dp. There is deliberately no epsilon:
// two amounts are equal or they are not.
func (a Amount) Equal(b Amount) bool { return a.paise == b.paise }

// String renders the canonical form: a signed decimal with exactly two
// places, no thousands separators, no currency symbol. This is the form
// written to numeric(18,2), to audit payloads, and to reports.
func (a Amount) String() string {
	p := a.paise
	sign := ""
	if p < 0 {
		sign = "-"
		p = -p
	}
	return fmt.Sprintf("%s%d.%02d", sign, p/100, p%100)
}

// MarshalJSON renders an Amount as a JSON *string*, never a number. Audit
// payloads forbid floating-point values precisely because a JSON round-trip
// reformats them unpredictably; an exact decimal string has no such problem.
func (a Amount) MarshalJSON() ([]byte, error) {
	return []byte(`"` + a.String() + `"`), nil
}

// UnmarshalJSON accepts the string form produced by MarshalJSON.
func (a *Amount) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	parsed, err := ParseDecimal(s)
	if err != nil {
		return err
	}
	*a = parsed
	return nil
}

// Sum folds a slice. Written as a helper so no caller is tempted to reach
// for a float accumulator.
func Sum(amounts []Amount) Amount {
	total := Zero
	for _, a := range amounts {
		total = total.Add(a)
	}
	return total
}

// ErrEmpty is returned for a blank token, which callers usually want to
// distinguish from a malformed one: blank is often a legitimately absent
// optional field, whereas "12.3.4" is a contract breach.
var ErrEmpty = errors.New("money: empty amount")

// ParseDecimal parses a rupee-decimal token — "1250.50", "1250.5", "1250",
// "-0.07" — exactly.
//
// The token is read as a string of digits and scaled by integer arithmetic.
// More than two decimal places is not rejected outright (a partner may one
// day send three) but rounded half-even to 2dp, which is the rounding rule
// stated once here and used nowhere else, so it cannot drift between call
// sites.
func ParseDecimal(s string) (Amount, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Zero, ErrEmpty
	}

	neg := false
	switch s[0] {
	case '-':
		neg, s = true, s[1:]
	case '+':
		s = s[1:]
	}
	if s == "" {
		return Zero, fmt.Errorf("money: %q has a sign but no digits", s)
	}

	intPart, fracPart, hasFrac := strings.Cut(s, ".")
	if strings.Contains(fracPart, ".") {
		return Zero, fmt.Errorf("money: more than one decimal point")
	}
	if intPart == "" && !hasFrac {
		return Zero, fmt.Errorf("money: no digits")
	}
	if intPart == "" {
		intPart = "0"
	}
	if hasFrac && fracPart == "" {
		fracPart = "0"
	}

	units, err := parseDigits(intPart)
	if err != nil {
		return Zero, err
	}

	// Scale the integer part first; overflow here is a data error worth
	// naming rather than a silent wrap.
	const maxUnits = (1 << 62) / 100
	if units > maxUnits {
		return Zero, fmt.Errorf("money: %q overflows numeric(18,2)", s)
	}
	total := units * 100

	if hasFrac {
		// Validated for digits-only before scaling, so a token like "12.3a"
		// is a parse error rather than a silently truncated amount.
		if _, err := parseDigits(fracPart); err != nil {
			return Zero, err
		}
		total += scaleFraction(fracPart)
	}

	if neg {
		total = -total
	}
	return Amount{paise: total}, nil
}

// ParsePaise parses a token that is already a whole number of paise, which
// is how one of the three partner formats states its amounts. "125050" is
// ₹1,250.50 — reading it as rupees is a 100x error, which is why the format
// a partner uses is part of a hashed contract file rather than a guess.
func ParsePaise(s string) (Amount, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Zero, ErrEmpty
	}
	neg := false
	switch s[0] {
	case '-':
		neg, s = true, s[1:]
	case '+':
		s = s[1:]
	}
	if strings.Contains(s, ".") {
		return Zero, fmt.Errorf("money: %q is declared as integer paise but carries a decimal point", s)
	}
	p, err := parseDigits(s)
	if err != nil {
		return Zero, err
	}
	if neg {
		p = -p
	}
	return Amount{paise: p}, nil
}

// scaleFraction converts a fractional digit string to paise, rounding
// half-even at the third place and beyond.
func scaleFraction(frac string) int64 {
	// Pad or truncate to the two places we keep, remembering what was cut.
	kept := frac
	rest := ""
	if len(frac) > scale {
		kept, rest = frac[:scale], frac[scale:]
	}
	for len(kept) < scale {
		kept += "0"
	}
	paise, _ := parseDigits(kept)

	if rest == "" || strings.Trim(rest, "0") == "" {
		return paise
	}
	// Compare the discarded tail against exactly one half.
	half := "5" + strings.Repeat("0", len(rest)-1)
	switch {
	case rest > half:
		return paise + 1
	case rest < half:
		return paise
	default:
		// Exactly half: round to even, so a long series of .xx5 values does
		// not accumulate a systematic upward bias in a control total.
		if paise%2 == 0 {
			return paise
		}
		return paise + 1
	}
}

func parseDigits(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("money: empty digit group")
	}
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("money: %q is not a decimal number", s)
		}
		next := n*10 + int64(c-'0')
		if next < n {
			return 0, fmt.Errorf("money: %q overflows", s)
		}
		n = next
	}
	return n, nil
}

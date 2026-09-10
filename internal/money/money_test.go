package money

import (
	"encoding/json"
	"math/big"
	"strings"
	"testing"
)

func TestParseDecimalExact(t *testing.T) {
	cases := []struct {
		in    string
		paise int64
	}{
		{"0", 0},
		{"0.00", 0},
		{"1250.50", 125050},
		{"1250.5", 125050},
		{"1250", 125000},
		{".07", 7},
		{"-0.07", -7},
		{"+12.34", 1234},
		{"125000.00", 12500000},
		{"99999999999999.99", 9999999999999999},
	}
	for _, c := range cases {
		got, err := ParseDecimal(c.in)
		if err != nil {
			t.Fatalf("ParseDecimal(%q): %v", c.in, err)
		}
		if got.Paise() != c.paise {
			t.Errorf("ParseDecimal(%q) = %d paise, want %d", c.in, got.Paise(), c.paise)
		}
	}
}

// The trap this whole type exists for: the float token a partner sends must
// never travel through float64. 0.1+0.2 is the canonical demonstration, and
// a large rupee value with a .1 tail is the realistic one.
func TestFloatWouldDriftButDecimalDoesNot(t *testing.T) {
	a, err := ParseDecimal("0.10")
	if err != nil {
		t.Fatal(err)
	}
	b, err := ParseDecimal("0.20")
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Add(b).String(); got != "0.30" {
		t.Fatalf("0.10 + 0.20 = %s, want exactly 0.30", got)
	}

	// float64(1250.1) * 100 is 125009.99999999999. Integer paise is not.
	drifty, err := ParseDecimal("1250.1")
	if err != nil {
		t.Fatal(err)
	}
	if drifty.Paise() != 125010 {
		t.Fatalf("1250.1 parsed to %d paise, want 125010", drifty.Paise())
	}
}

// A ten-thousand-row control total must be exact, not nearly exact.
func TestLargeFoldIsExact(t *testing.T) {
	var amounts []Amount
	want := new(big.Int)
	for i := 1; i <= 10000; i++ {
		a := FromPaise(int64(i) * 37)
		amounts = append(amounts, a)
		want.Add(want, big.NewInt(a.Paise()))
	}
	if got := big.NewInt(Sum(amounts).Paise()); got.Cmp(want) != 0 {
		t.Fatalf("fold drifted: %s vs %s", got, want)
	}
}

func TestParsePaise(t *testing.T) {
	got, err := ParsePaise("125050")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "1250.50" {
		t.Fatalf("125050 paise rendered as %s, want 1250.50", got)
	}
	// A decimal point in a field declared as integer paise is a contract
	// breach, not something to be helpfully coerced.
	if _, err := ParsePaise("1250.50"); err == nil {
		t.Fatal("ParsePaise accepted a decimal token")
	}
}

func TestRoundsHalfEvenBeyondTwoPlaces(t *testing.T) {
	cases := map[string]int64{
		"1.005":  100, // ties to even: 100 is already even
		"1.015":  102, // ties to even: 101 -> 102
		"1.0149": 101,
		"1.0151": 102,
		"1.999":  200,
	}
	for in, want := range cases {
		got, err := ParseDecimal(in)
		if err != nil {
			t.Fatalf("ParseDecimal(%q): %v", in, err)
		}
		if got.Paise() != want {
			t.Errorf("ParseDecimal(%q) = %d paise, want %d", in, got.Paise(), want)
		}
	}
}

func TestRejectsMalformed(t *testing.T) {
	for _, in := range []string{"", "  ", "abc", "12.3.4", "1,250.50", "12a", "₹100", "1e5", "-"} {
		if _, err := ParseDecimal(in); err == nil {
			t.Errorf("ParseDecimal(%q) was accepted; it must be a parse error", in)
		}
	}
}

func TestStringRoundTrip(t *testing.T) {
	for _, p := range []int64{0, 1, -1, 99, 100, 125050, -125050, 9999999999999999} {
		a := FromPaise(p)
		back, err := ParseDecimal(a.String())
		if err != nil {
			t.Fatalf("re-parsing %s: %v", a, err)
		}
		if !back.Equal(a) {
			t.Fatalf("%s round-tripped to %s", a, back)
		}
	}
}

// Amounts must serialise as JSON strings. A JSON number would be a float on
// the way back through most decoders, which is the one thing this package
// exists to prevent.
func TestJSONIsAStringNotANumber(t *testing.T) {
	body, err := json.Marshal(struct {
		Total Amount `json:"total"`
	}{FromPaise(125050)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"total":"1250.50"`) {
		t.Fatalf("marshalled as %s, want a quoted decimal string", body)
	}
}

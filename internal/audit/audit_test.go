package audit

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCanonicalJSONSortsKeys(t *testing.T) {
	got, err := canonicalJSON(map[string]any{"z": 1, "a": 2, "m": map[string]any{"b": 1, "a": 2}})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"a":2,"m":{"a":2,"b":1},"z":1}`
	if string(got) != want {
		t.Fatalf("canonical form:\n got %s\nwant %s", got, want)
	}
}

// Go map iteration order is random. Canonicalisation must erase that, or the
// same logical payload would hash differently between two runs and the chain
// would fail verification for no reason.
func TestCanonicalJSONIsStableAcrossRuns(t *testing.T) {
	payload := map[string]any{"alpha": 1, "beta": 2, "gamma": 3, "delta": 4, "epsilon": 5}

	first, err := canonicalJSON(payload)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		again, err := canonicalJSON(payload)
		if err != nil {
			t.Fatal(err)
		}
		if string(again) != string(first) {
			t.Fatalf("canonical form varies between runs:\n %s\n %s", first, again)
		}
	}
}

// Floats are rejected on purpose: a JSON round trip reformats them
// unpredictably, which would make a correct chain fail verification. Money
// belongs in the log as an exact decimal string.
func TestCanonicalJSONRejectsFloats(t *testing.T) {
	if _, err := canonicalJSON(map[string]any{"amount": 125000.55}); err == nil {
		t.Fatal("a floating-point value was accepted into an audit payload")
	} else if !strings.Contains(err.Error(), "decimal string") {
		t.Errorf("the error does not say what to do instead: %v", err)
	}

	// The exact-decimal-string representation is the supported one.
	if _, err := canonicalJSON(map[string]any{"amount": "125000.55"}); err != nil {
		t.Fatalf("an exact decimal string was rejected: %v", err)
	}
}

func TestCanonicalRawNormalisesWhitespaceAndOrder(t *testing.T) {
	// What Postgres hands back from a jsonb column: reordered, re-spaced.
	fromDB := []byte(`{"role": "operator",   "disabled": false}`)
	fromGo, err := canonicalJSON(map[string]any{"disabled": false, "role": "operator"})
	if err != nil {
		t.Fatal(err)
	}
	normalised, err := canonicalRaw(fromDB)
	if err != nil {
		t.Fatal(err)
	}
	if string(normalised) != string(fromGo) {
		t.Fatalf("a jsonb round trip does not canonicalise to the written form:\n db %s\n go %s",
			normalised, fromGo)
	}
}

func baseContent() content {
	return content{
		ChainID:     GlobalChain,
		OccurredAt:  "2026-09-14T18:00:00Z",
		Actor:       "priya.ops",
		Action:      "exception.owned",
		SubjectType: "exception",
		SubjectID:   "EXC-2026-09-14-0001",
		Before:      json.RawMessage(`{"status":"open"}`),
		After:       json.RawMessage(`{"status":"owned"}`),
		Reason:      "taking ownership",
		PrevHash:    GenesisHash,
	}
}

func TestHashIsDeterministic(t *testing.T) {
	a, err := baseContent().hash()
	if err != nil {
		t.Fatal(err)
	}
	b, err := baseContent().hash()
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("the same content hashed differently: %s vs %s", a, b)
	}
	if len(a) != 64 {
		t.Fatalf("hash is %d hex characters, want 64", len(a))
	}
}

// Every field must be covered by the hash. A field left out of the digest is a
// field an attacker can rewrite without detection — and the interesting ones to
// rewrite are exactly actor, reason and rule_version.
func TestHashCoversEveryField(t *testing.T) {
	base, err := baseContent().hash()
	if err != nil {
		t.Fatal(err)
	}

	mutations := map[string]func(*content){
		"chain_id":     func(c *content) { c.ChainID = "other" },
		"occurred_at":  func(c *content) { c.OccurredAt = "2026-09-14T18:00:01Z" },
		"actor":        func(c *content) { c.Actor = "mallory" },
		"action":       func(c *content) { c.Action = "exception.resolved" },
		"subject_type": func(c *content) { c.SubjectType = "close_run" },
		"subject_id":   func(c *content) { c.SubjectID = "EXC-9999" },
		"rule_version": func(c *content) { c.RuleVersion = "v9.9.9" },
		"run_id":       func(c *content) { c.RunID = "deadbeef" },
		"before_state": func(c *content) { c.Before = json.RawMessage(`{"status":"resolved"}`) },
		"after_state":  func(c *content) { c.After = json.RawMessage(`{"status":"resolved"}`) },
		"reason":       func(c *content) { c.Reason = "because" },
		"prev_hash":    func(c *content) { c.PrevHash = strings.Repeat("f", 64) },
	}

	for field, mutate := range mutations {
		c := baseContent()
		mutate(&c)
		got, err := c.hash()
		if err != nil {
			t.Fatalf("%s: %v", field, err)
		}
		if got == base {
			t.Errorf("changing %s did not change the hash; it is not covered by the digest", field)
		}
	}
}

// Postgres timestamptz resolves to microseconds. Anything finer is discarded on
// write, so hashing it would guarantee that every row fails verification when
// read back.
func TestOccurredAtTruncationMatchesPostgresResolution(t *testing.T) {
	ts := time.Date(2026, 9, 14, 18, 0, 0, 123456789, time.UTC)
	truncated := ts.UTC().Truncate(time.Microsecond)

	if truncated.Nanosecond()%1000 != 0 {
		t.Fatalf("truncation left sub-microsecond precision: %d ns", truncated.Nanosecond())
	}
	if got := truncated.Format(time.RFC3339Nano); got != "2026-09-14T18:00:00.123456Z" {
		t.Fatalf("truncated timestamp formats as %s", got)
	}
}

func TestGenesisHashShape(t *testing.T) {
	if len(GenesisHash) != 64 {
		t.Fatalf("genesis hash is %d characters, want 64", len(GenesisHash))
	}
	if strings.Trim(GenesisHash, "0") != "" {
		t.Fatal("genesis hash is not all zeroes")
	}
}

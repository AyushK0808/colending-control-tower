package events

import "testing"

func TestBusinessEventIDIsDeterministic(t *testing.T) {
	a := BusinessEventID("P001", "LN-000123", "disbursement", "2026-09-14")
	b := BusinessEventID("P001", "LN-000123", "disbursement", "2026-09-14")
	if a != b {
		t.Fatalf("same inputs produced different ids: %s vs %s", a, b)
	}
	if len(a) != 20 {
		t.Fatalf("id is %d characters, want 20", len(a))
	}
}

func TestBusinessEventIDChangesWithAnyField(t *testing.T) {
	base := BusinessEventID("P001", "LN-000123", "disbursement", "2026-09-14")
	variants := []string{
		BusinessEventID("P002", "LN-000123", "disbursement", "2026-09-14"),
		BusinessEventID("P001", "LN-000124", "disbursement", "2026-09-14"),
		BusinessEventID("P001", "LN-000123", "reversal", "2026-09-14"),
		BusinessEventID("P001", "LN-000123", "disbursement", "2026-09-15"),
	}
	for i, v := range variants {
		if v == base {
			t.Errorf("variant %d did not change the id", i)
		}
	}
}

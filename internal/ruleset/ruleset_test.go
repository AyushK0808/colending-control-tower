package ruleset

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "ruleset.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadFileHashIsStableAcrossWhitespace(t *testing.T) {
	a := writeFile(t, "name: baseline\nreconciliation:\n  grace_minutes: 120\n  daily_cutoff: \"18:00\"\n")
	b := writeFile(t, "name:   baseline\nreconciliation:\n  daily_cutoff: \"18:00\"\n  grace_minutes: 120\n\n\n")

	specA, err := LoadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	specB, err := LoadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if specA.ConfigHash != specB.ConfigHash {
		t.Fatalf("logically identical files hashed differently: %s vs %s", specA.ConfigHash, specB.ConfigHash)
	}
	if len(specA.ConfigHash) != 64 {
		t.Fatalf("hash is %d hex characters, want 64", len(specA.ConfigHash))
	}
}

func TestLoadFileHashChangesWithContent(t *testing.T) {
	a := writeFile(t, "name: baseline\nreconciliation:\n  grace_minutes: 120\n")
	b := writeFile(t, "name: baseline\nreconciliation:\n  grace_minutes: 121\n")

	specA, err := LoadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	specB, err := LoadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if specA.ConfigHash == specB.ConfigHash {
		t.Fatal("different content hashed identically")
	}
}

func TestLoadFileRequiresName(t *testing.T) {
	p := writeFile(t, "reconciliation:\n  grace_minutes: 120\n")
	if _, err := LoadFile(p); err == nil {
		t.Fatal("a file with no top-level name was accepted")
	}
}

func TestLoadFileRejectsNonMapping(t *testing.T) {
	p := writeFile(t, "- 1\n- 2\n")
	if _, err := LoadFile(p); err == nil {
		t.Fatal("a non-mapping document was accepted")
	}
}

func TestCanonicalizeSortsKeysAndPreservesNumbers(t *testing.T) {
	raw := map[string]any{
		"z": 1,
		"a": map[string]any{"rate": 0.05, "count": 3},
	}
	got, err := canonicalize(raw)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"a":{"count":3,"rate":0.05},"z":1}`
	if string(got) != want {
		t.Fatalf("canonical form:\n got %s\nwant %s", got, want)
	}
}

func TestBaselineRulesetLoads(t *testing.T) {
	spec, err := LoadFile("../../config/ruleset.baseline.yaml")
	if err != nil {
		t.Fatalf("config/ruleset.baseline.yaml does not load: %v", err)
	}
	if spec.Name == "" {
		t.Fatal("baseline ruleset has no name")
	}
}

package ingest

import (
	"path/filepath"
	"testing"

	"colending/internal/contracts"
	"colending/internal/events"
	"colending/internal/generator"
)

// generated runs the generator over the committed seed-A config and returns
// the directory its feeds were written to.
//
// It uses the real config file rather than a copy inlined here, so this test
// exercises the dataset a reviewer would actually point ingestion at. Ground
// truth is deliberately not read: nothing outside internal/evaluate may see
// it.
func generated(t *testing.T) (string, generator.Result) {
	t.Helper()
	cfg, err := generator.Load(filepath.Join("..", "..", "config", "generator.seed-a.yaml"))
	if err != nil {
		t.Fatalf("loading the seed-A config: %v", err)
	}
	res, err := generator.Generate(cfg)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	dir := t.TempDir()
	if err := generator.WriteFiles(res, dir); err != nil {
		t.Fatalf("writing feeds: %v", err)
	}
	return dir, res
}

// The exit-gate requirement: the identifier the generator wrote into ground
// truth and the identifier the ingest path recomputes from arriving records
// must be the same string. They share one derivation function precisely so
// they cannot agree today and drift tomorrow — this test is what proves the
// sharing is real rather than nominal.
func TestIngestDerivesTheSameBusinessEventIDsAsTheGenerator(t *testing.T) {
	dir, res := generated(t)
	set := testContracts(t)

	plan, err := BuildPlan(dir, set, testWindow(t))
	if err != nil {
		t.Fatal(err)
	}

	derived := map[string]bool{}
	for _, f := range plan.Files {
		if f.Source != contracts.SourceOriginator {
			continue
		}
		for _, row := range f.Rows {
			if row.Quarantined || row.BusinessEventID == "" {
				continue
			}
			derived[row.BusinessEventID] = true

			// The originator's own instruction reference embeds the same id.
			// Where it is well formed the two derivations must agree; where
			// it is not — the duplicate injector appends a suffix — the row
			// is still derived correctly from the loan reference and date.
			if fromRef, ok := events.BusinessEventIDFromInstructionRef(row.Fields["instruction_id"]); ok {
				if fromRef != row.BusinessEventID {
					t.Fatalf("%s: derived %s from the loan reference but %s from the instruction reference",
						row.RawLocation, row.BusinessEventID, fromRef)
				}
			}
		}
	}

	if len(derived) == 0 {
		t.Fatal("no business event ids were derived at all")
	}
	var missing int
	for _, inst := range res.Population {
		if !derived[inst.BusinessEventID] {
			missing++
		}
	}
	// The missing-record injector removes the settlement leg, never the
	// originator instruction, so every instruction in the population must be
	// recoverable from the originator feed.
	if missing != 0 {
		t.Fatalf("%d of %d generated instructions could not be re-derived from the ingested originator feed",
			missing, len(res.Population))
	}
}

// The whole generated dataset must ingest without a single unexplained loss:
// every row either lands or carries a reason code, and the two add up.
func TestEveryGeneratedRowEitherLandsOrCarriesAReason(t *testing.T) {
	dir, _ := generated(t)
	set := testContracts(t)

	plan, err := BuildPlan(dir, set, testWindow(t))
	if err != nil {
		t.Fatal(err)
	}
	c := plan.Counts()
	if c.Rows < 5000 {
		t.Fatalf("only %d rows ingested; the generated dataset should exceed 5,000 source records", c.Rows)
	}
	if c.Accepted+c.Quarantined != c.Rows {
		t.Fatalf("%d accepted + %d quarantined != %d rows — some rows went missing",
			c.Accepted, c.Quarantined, c.Rows)
	}
	if c.FilesFailed != 0 {
		t.Fatalf("%d generated files failed to parse at all", c.FilesFailed)
	}
	for _, f := range plan.Files {
		for _, row := range f.Rows {
			if row.Quarantined && row.ReasonCode == "" {
				t.Fatalf("%s was quarantined with no reason code", row.RawLocation)
			}
			if row.Raw == "" {
				t.Fatalf("%s kept no evidence of what arrived", row.RawLocation)
			}
		}
	}

	// The generator injects schema drift into the LMS feed, so quarantine
	// must be non-empty — otherwise this test would pass just as happily
	// against a parser that validates nothing.
	if c.Quarantined == 0 {
		t.Fatal("nothing was quarantined; the injected schema-drift records should have been")
	}
}

// P003 declares no control totals, so none of its batches may ever be
// reported as balanced — while P001 and P002 must be assertable, or the
// check would be vacuous.
func TestGeneratedControlTotalsAreAssertableExactlyWhereDeclared(t *testing.T) {
	dir, _ := generated(t)
	set := testContracts(t)

	plan, err := BuildPlan(dir, set, testWindow(t))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, b := range plan.Batches {
		seen[b.Partner] = true
		p, _ := set.Partner(b.Partner)
		if b.Assertable != p.DeclaresControlTotals {
			t.Errorf("%s batch %s: assertable=%t but the contract says declares_control_totals=%t",
				b.Partner, b.BatchID, b.Assertable, p.DeclaresControlTotals)
		}
		if !b.Assertable && b.OK {
			t.Errorf("%s batch %s reported OK without a declared total to check against",
				b.Partner, b.BatchID)
		}
	}
	for _, code := range []string{"P001", "P002", "P003"} {
		if !seen[code] {
			t.Errorf("no batches were planned for %s", code)
		}
	}
}

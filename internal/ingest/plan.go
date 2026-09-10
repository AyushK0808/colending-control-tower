package ingest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"

	"colending/internal/contracts"
	"colending/internal/money"
)

// Plan is a complete, decided ingestion run, computed before a single row is
// written.
//
// Planning is separated from applying on purpose. Everything that decides an
// outcome — which rows are accepted, which are quarantined and why, what each
// batch actually totals, which business event arrived twice — is a pure
// function of the file bytes, the partner contract and the ruleset window. It
// is therefore testable with no database, no Redis and no clock, which is the
// only way "the deterministic path is always exercisable" stays true.
type Plan struct {
	Dir          string
	ContractHash string
	Files        []FilePlan
	Batches      []BatchPlan
	// Findings are things a human needs to see that are not quarantine: a
	// business event that arrived twice, a batch whose declared total does
	// not match, a batch whose total cannot be asserted at all.
	Findings []Finding
}

// FilePlan is one file's outcome.
type FilePlan struct {
	Partner  string
	Source   string
	Path     string // absolute path on disk
	RelPath  string // "<partner>/<file>", the lineage prefix
	SHA256   string // transport idempotency key: the raw file bytes
	Size     int
	Rows     []Row
	Rejected string // file-level quarantine reason, empty when the file parsed
}

// BatchPlan is the control-total position of one (partner, source, batch).
//
// Two counts are kept and they answer different questions. Received is what
// the partner sent us and is what a declared control total is compared
// against — a row we reject was still sent. Accepted is what reconciliation
// will actually see. Reporting only one of them would either make every
// schema breach look like a control-total failure, or hide rows that never
// made it into the reconciliation.
type BatchPlan struct {
	BatchID      string
	Partner      string
	Source       string
	BusinessDate string // earliest business date among accepted rows; informational

	ReceivedCount int
	ReceivedTotal money.Amount
	AcceptedCount int
	AcceptedTotal money.Amount
	Quarantined   int

	DeclaredCount *int
	DeclaredTotal *money.Amount
	// Assertable is false when the partner declares no total for this batch.
	// It is a stored fact, not an absence: a batch that cannot be checked
	// must never be reported as balanced.
	Assertable bool
	// OK is meaningful only when Assertable.
	OK bool
}

// Finding is a non-quarantine observation about an ingested batch.
type Finding struct {
	Code         string
	Partner      string
	Source       string
	BatchID      string
	SubjectID    string
	Detail       string
	RawLocations []string
}

// declaredEntry is one entry of a partner's control_totals.json, in the
// shape the generator emits it.
type declaredEntry struct {
	BatchID            string `json:"batch_id"`
	DeclaredCount      *int   `json:"declared_count"`
	DeclaredTotalPaise *int64 `json:"declared_total_paise"`
	Assertable         bool   `json:"control_total_assertable"`
}

// BuildPlan reads dir and decides the whole run.
//
// The directory layout is <dir>/<partner code>/{originator.csv, lms.jsonl,
// bank.csv, control_totals.json} — the layout the generator writes, so
// ingestion can be pointed straight at generated output.
//
// Partners are walked in contract order and sources in fixed order, so the
// plan for a given directory is byte-identical between runs. That ordering is
// a convenience for diffing logs, not a load-bearing property: nothing
// downstream may depend on it, and every read that decides an outcome carries
// its own ORDER BY.
func BuildPlan(dir string, set contracts.Set, w Window) (Plan, error) {
	plan := Plan{Dir: dir, ContractHash: set.Hash}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return Plan{}, fmt.Errorf("ingest: reading %s: %w", dir, err)
	}
	present := map[string]bool{}
	for _, e := range entries {
		if e.IsDir() {
			present[e.Name()] = true
		}
	}
	for name := range present {
		if _, ok := set.Partner(name); !ok {
			return Plan{}, fmt.Errorf("ingest: %s contains a directory %q that no partner contract declares "+
				"(reason %s) — add it to config/partners.yaml or remove it", dir, name, ReasonUnknownPartner)
		}
	}

	type batchKey struct{ partner, source, batch string }
	batches := map[batchKey]*BatchPlan{}

	for _, code := range set.Codes() {
		if !present[code] {
			continue
		}
		p, _ := set.Partner(code)
		declared, err := readDeclared(filepath.Join(dir, code, contracts.ControlTotalsFile))
		if err != nil {
			return Plan{}, err
		}

		for _, source := range contracts.Sources {
			name, err := contracts.FileFor(source)
			if err != nil {
				return Plan{}, err
			}
			full := filepath.Join(dir, code, name)
			body, err := os.ReadFile(full)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return Plan{}, fmt.Errorf("ingest: reading %s: %w", full, err)
			}

			sum := sha256.Sum256(body)
			rel := path.Join(code, name)
			fp := FilePlan{
				Partner: code,
				Source:  source,
				Path:    full,
				RelPath: rel,
				SHA256:  hex.EncodeToString(sum[:]),
				Size:    len(body),
			}

			rows, rejected, err := ParseFile(body, p, source, rel, w)
			if err != nil {
				return Plan{}, err
			}
			fp.Rejected, fp.Rows = rejected, rows
			plan.Files = append(plan.Files, fp)

			if rejected != "" {
				// A file rejected whole contributes nothing to any batch, and
				// no batch it would have touched is sealed. Prior results are
				// untouched by construction: nothing was written.
				plan.Findings = append(plan.Findings, Finding{
					Code:      rejected,
					Partner:   code,
					Source:    source,
					SubjectID: rel,
					Detail:    fmt.Sprintf("%s does not end at a record boundary; the file was quarantined whole and no batch it contributes to is sealed", rel),
				})
				continue
			}

			for _, row := range rows {
				if row.Batch == "" {
					continue // a row too malformed to name its batch
				}
				k := batchKey{code, source, row.Batch}
				b, ok := batches[k]
				if !ok {
					d, hasDecl := declared[declaredKey(source, row.Batch)]
					b = &BatchPlan{
						BatchID: row.Batch,
						Partner: code,
						Source:  source,
					}
					if hasDecl {
						b.Assertable = d.Assertable
						if d.Assertable {
							b.DeclaredCount = d.DeclaredCount
							if d.DeclaredTotalPaise != nil {
								amt := money.FromPaise(*d.DeclaredTotalPaise)
								b.DeclaredTotal = &amt
							}
						}
					}
					batches[k] = b
				}
				if row.AmountParsed {
					b.ReceivedCount++
					b.ReceivedTotal = b.ReceivedTotal.Add(row.Amount)
				}
				if row.Quarantined {
					b.Quarantined++
					continue
				}
				b.AcceptedCount++
				b.AcceptedTotal = b.AcceptedTotal.Add(row.Amount)
				if b.BusinessDate == "" || row.BusinessDate < b.BusinessDate {
					b.BusinessDate = row.BusinessDate
				}
			}
		}
	}

	keys := make([]batchKey, 0, len(batches))
	for k := range batches {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].partner != keys[j].partner {
			return keys[i].partner < keys[j].partner
		}
		if keys[i].source != keys[j].source {
			return keys[i].source < keys[j].source
		}
		return keys[i].batch < keys[j].batch
	})
	for _, k := range keys {
		b := *batches[k]
		if b.Assertable {
			b.OK = (b.DeclaredCount != nil && *b.DeclaredCount == b.ReceivedCount) &&
				(b.DeclaredTotal != nil && b.DeclaredTotal.Equal(b.ReceivedTotal))
			if !b.OK {
				plan.Findings = append(plan.Findings, Finding{
					Code:      FindingControlTotalMismatch,
					Partner:   b.Partner,
					Source:    b.Source,
					BatchID:   b.BatchID,
					SubjectID: b.BatchID,
					Detail:    controlTotalDetail(b),
				})
			}
		} else {
			// The honest position for a partner that declares nothing. It is
			// recorded on the batch and surfaced as a finding, so a reviewer
			// asking "did every batch balance?" gets "these ones could not be
			// checked at all" rather than a silent yes.
			plan.Findings = append(plan.Findings, Finding{
				Code:      FindingControlTotalNotAssertable,
				Partner:   b.Partner,
				Source:    b.Source,
				BatchID:   b.BatchID,
				SubjectID: b.BatchID,
				Detail: fmt.Sprintf("partner %s declares no control total for %s; received %d records totalling %s, "+
					"which cannot be checked against anything", b.Partner, b.BatchID, b.ReceivedCount, b.ReceivedTotal),
			})
		}
		plan.Batches = append(plan.Batches, b)
	}

	plan.Findings = append(plan.Findings, duplicateBusinessEvents(plan.Files)...)
	sort.SliceStable(plan.Findings, func(i, j int) bool {
		a, b := plan.Findings[i], plan.Findings[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.SubjectID < b.SubjectID
	})
	return plan, nil
}

func controlTotalDetail(b BatchPlan) string {
	declaredCount, declaredTotal := "absent", "absent"
	if b.DeclaredCount != nil {
		declaredCount = fmt.Sprintf("%d", *b.DeclaredCount)
	}
	if b.DeclaredTotal != nil {
		declaredTotal = b.DeclaredTotal.String()
	}
	return fmt.Sprintf("batch %s: declared %s records totalling %s, received %d totalling %s",
		b.BatchID, declaredCount, declaredTotal, b.ReceivedCount, b.ReceivedTotal)
}

// duplicateBusinessEvents finds the same business event accepted twice from
// the same source.
//
// This is the half of §8 idempotency that must NOT be silently deduplicated.
// A file delivered twice is a retry and is absorbed at the transport key. The
// same business event arriving under two different record ids is something
// else entirely: an upstream system submitted twice, and the difference
// between a duplicate delivery and a duplicate disbursement is exactly the
// kind of thing an operator must be shown rather than have decided for them.
func duplicateBusinessEvents(files []FilePlan) []Finding {
	type key struct{ partner, source, event string }
	seen := map[key][]Row{}
	var order []key

	for _, f := range files {
		if f.Rejected != "" {
			continue
		}
		// The bank is the one source where several records for a single
		// business event is a legitimate shape: an instruction settled in
		// legs. Telling a split settlement apart from a double payment needs
		// the amounts to be reconciled against the instruction, which is the
		// composite matcher's job, not ingestion's. Flagging every split here
		// would bury the real double submissions under them.
		if f.Source == contracts.SourceBank {
			continue
		}
		for _, row := range f.Rows {
			if row.Quarantined || row.BusinessEventID == "" {
				continue
			}
			k := key{row.Partner, row.Source, row.BusinessEventID}
			if _, ok := seen[k]; !ok {
				order = append(order, k)
			}
			seen[k] = append(seen[k], row)
		}
	}

	var out []Finding
	for _, k := range order {
		rows := seen[k]
		if len(rows) < 2 {
			continue
		}
		locations := make([]string, 0, len(rows))
		for _, r := range rows {
			locations = append(locations, r.RawLocation)
		}
		sort.Strings(locations)
		out = append(out, Finding{
			Code:         FindingDuplicateBusinessEvent,
			Partner:      k.partner,
			Source:       k.source,
			BatchID:      rows[0].Batch,
			SubjectID:    k.event,
			Detail:       fmt.Sprintf("business event %s was submitted %d times by %s in the %s feed", k.event, len(rows), k.partner, k.source),
			RawLocations: locations,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SubjectID < out[j].SubjectID })
	return out
}

func declaredKey(source, batch string) string { return source + "|" + batch }

// readDeclared loads a partner's control_totals.json. An absent file is not
// an error: it is equivalent to declaring nothing, which every batch then
// records as not assertable.
func readDeclared(path string) (map[string]declaredEntry, error) {
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]declaredEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ingest: reading %s: %w", path, err)
	}
	var bySource map[string][]declaredEntry
	if err := json.Unmarshal(body, &bySource); err != nil {
		return nil, fmt.Errorf("ingest: parsing %s: %w", path, err)
	}
	out := map[string]declaredEntry{}
	for source, entries := range bySource {
		for _, e := range entries {
			out[declaredKey(source, e.BatchID)] = e
		}
	}
	return out, nil
}

// Counts summarises a plan for the run log and the CLI.
type Counts struct {
	Files       int
	FilesFailed int
	Rows        int
	Accepted    int
	Quarantined int
	Batches     int
	Findings    int
}

// Counts folds the plan.
func (p Plan) Counts() Counts {
	c := Counts{Files: len(p.Files), Batches: len(p.Batches), Findings: len(p.Findings)}
	for _, f := range p.Files {
		if f.Rejected != "" {
			c.FilesFailed++
			continue
		}
		for _, r := range f.Rows {
			c.Rows++
			if r.Quarantined {
				c.Quarantined++
			} else {
				c.Accepted++
			}
		}
	}
	return c
}

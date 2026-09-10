package ingest

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"colending/internal/contracts"
	"colending/internal/events"
	"colending/internal/money"
)

// eventTypeDisbursement is the only event type this scope covers. It is one
// of the four inputs to the business event id derivation, so it is named
// here rather than inlined at the call site.
const eventTypeDisbursement = "disbursement"

// supportedCurrency is the single currency in scope. A row in any other
// currency is quarantined rather than converted: there is no rate in this
// system and inventing one would be the worst possible kind of helpfulness.
const supportedCurrency = "INR"

// Row is one parsed source line, accepted or quarantined.
//
// Raw and RawLocation are the lineage pair required by brief §5: from any
// canonical row you can name the file and line it came from and read back the
// untouched text. They are populated even for a quarantined row — especially
// for a quarantined row.
type Row struct {
	Partner     string
	Source      string
	Line        int    // 1-based line number within the file
	RawLocation string // "<partner>/<file>:<line>"
	Raw         string // the source line, byte for byte

	Fields      map[string]string
	PayloadHash string

	// Derived fields. Meaningful only when Quarantined is false, with the
	// exception of Batch, which is recovered where possible so a bad row can
	// still be attributed to the batch it arrived in.
	Batch           string
	EventTime       time.Time
	BusinessDate    string
	BusinessEventID string // empty when the row carries no verifiable identity
	Amount          money.Amount
	AmountParsed    bool
	Currency        string
	SourceStatus    string

	Quarantined bool
	ReasonCode  string
	Detail      string
}

// quarantine marks a row rejected, preserving everything already derived.
func (r *Row) quarantine(code, detail string) {
	r.Quarantined = true
	r.ReasonCode = code
	r.Detail = detail
}

// ParseFile decodes one partner file into rows.
//
// A file that does not end at a record boundary is rejected whole, with a
// nil row slice and ReasonTruncatedFile: a partial final row is
// indistinguishable from a complete short one, and guessing which it is
// would silently under-count a batch.
func ParseFile(body []byte, p contracts.Partner, source, rawPrefix string, w Window) ([]Row, string, error) {
	if len(body) == 0 {
		return nil, "", nil
	}
	if body[len(body)-1] != '\n' {
		return nil, ReasonTruncatedFile, nil
	}

	text := strings.TrimSuffix(string(body), "\n")
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}

	switch source {
	case contracts.SourceOriginator, contracts.SourceBank:
		return parseCSV(lines, p, source, rawPrefix, w)
	case contracts.SourceLMS:
		return parseJSONL(lines, p, source, rawPrefix, w)
	default:
		return nil, "", fmt.Errorf("ingest: unknown source %q", source)
	}
}

// parseCSV reads a headered CSV one line at a time.
//
// Reading line-by-line rather than handing the whole file to a csv.Reader is
// deliberate: a single malformed line then fails on its own instead of
// aborting the reader and taking the rest of the file with it, which is what
// "a malformed row is quarantined and the valid rows in the same batch still
// land" requires. It assumes no field contains an embedded newline — true of
// every declared contract here, and a quoted newline would surface as a
// malformed row rather than as silent corruption.
func parseCSV(lines []string, p contracts.Partner, source, rawPrefix string, w Window) ([]Row, string, error) {
	header, err := splitCSVLine(lines[0])
	if err != nil {
		return nil, ReasonMalformedRow, nil
	}

	var rows []Row
	for i := 1; i < len(lines); i++ {
		raw := lines[i]
		if strings.TrimSpace(raw) == "" {
			continue
		}
		row := Row{
			Partner:     p.Code,
			Source:      source,
			Line:        i + 1,
			RawLocation: fmt.Sprintf("%s:%d", rawPrefix, i+1),
			Raw:         raw,
			Fields:      map[string]string{},
		}

		values, err := splitCSVLine(raw)
		if err != nil {
			row.PayloadHash = hashRaw(raw)
			row.quarantine(ReasonMalformedRow, err.Error())
			rows = append(rows, row)
			continue
		}
		if len(values) != len(header) {
			row.PayloadHash = hashRaw(raw)
			row.quarantine(ReasonMalformedRow,
				fmt.Sprintf("expected %d columns, found %d", len(header), len(values)))
			rows = append(rows, row)
			continue
		}
		for j, name := range header {
			row.Fields[name] = strings.TrimSpace(values[j])
		}
		derive(&row, p, w)
		rows = append(rows, row)
	}
	return rows, "", nil
}

// parseJSONL reads one JSON object per line.
func parseJSONL(lines []string, p contracts.Partner, source, rawPrefix string, w Window) ([]Row, string, error) {
	var rows []Row
	for i, raw := range lines {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		row := Row{
			Partner:     p.Code,
			Source:      source,
			Line:        i + 1,
			RawLocation: fmt.Sprintf("%s:%d", rawPrefix, i+1),
			Raw:         raw,
			Fields:      map[string]string{},
		}

		// Decoded with UseNumber so a numeric field arrives as its original
		// literal. Nothing in the amount path may travel through float64,
		// and encoding/json's default would do exactly that.
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			row.PayloadHash = hashRaw(raw)
			row.quarantine(ReasonMalformedRow, "not a JSON object: "+err.Error())
			rows = append(rows, row)
			continue
		}
		bad := false
		for k, v := range obj {
			switch t := v.(type) {
			case string:
				row.Fields[k] = strings.TrimSpace(t)
			case json.Number:
				row.Fields[k] = t.String()
			case bool:
				row.Fields[k] = fmt.Sprintf("%t", t)
			case nil:
				row.Fields[k] = ""
			default:
				row.PayloadHash = hashRaw(raw)
				row.quarantine(ReasonMalformedRow, fmt.Sprintf("field %q is a nested value, not a scalar", k))
				bad = true
			}
			if bad {
				break
			}
		}
		if bad {
			rows = append(rows, row)
			continue
		}
		derive(&row, p, w)
		rows = append(rows, row)
	}
	return rows, "", nil
}

// derive validates a decoded row against its source contract and computes
// everything downstream depends on. The order matters: field coverage first,
// because a missing timestamp field should be reported as a contract breach
// rather than as an unparseable timestamp.
func derive(row *Row, p contracts.Partner, w Window) {
	row.PayloadHash = hashFields(row.Fields)
	row.Batch = row.Fields["batch"]

	// Attempted before any rejection, and recorded even if the row is about
	// to be quarantined for some other reason. A control total asserts what
	// the partner *sent*, so a row we decline to accept still counts toward
	// it as long as its amount is readable. Excluding rejected rows would
	// turn every schema breach into a spurious control-total mismatch and
	// bury the deliberate ones.
	if amount, err := ParseAmount(row.Fields[contracts.AmountFieldFor(row.Source)], p); err == nil {
		row.Amount, row.AmountParsed = amount, true
	}

	if missing := contracts.MissingRequired(row.Source, row.Fields); len(missing) > 0 {
		row.quarantine(ReasonMissingRequiredField, "absent or blank: "+strings.Join(missing, ", "))
		return
	}

	// The originator states its own partner code. A file delivered into the
	// wrong partner's directory is a routing failure worth naming, not
	// something to be quietly accepted under the directory's code.
	if declared, ok := row.Fields["partner"]; ok && declared != p.Code {
		row.quarantine(ReasonPartnerMismatch,
			fmt.Sprintf("row declares partner %q but arrived under %q", declared, p.Code))
		return
	}

	t, err := ParseEventTime(row.Fields[contracts.EventTimeFieldFor(row.Source)], p)
	if err != nil {
		row.quarantine(ReasonUnparseableTimestamp,
			fmt.Sprintf("%s: %v", contracts.EventTimeFieldFor(row.Source), err))
		return
	}
	row.EventTime = t.UTC()
	row.BusinessDate = BusinessDate(t, w)

	if !row.AmountParsed {
		_, err := ParseAmount(row.Fields[contracts.AmountFieldFor(row.Source)], p)
		row.quarantine(ReasonUnparseableAmount,
			fmt.Sprintf("%s: %v", contracts.AmountFieldFor(row.Source), err))
		return
	}

	// The bank feed carries no currency field of its own; its debits are in
	// the settlement account's currency, which the contract fixes as INR.
	row.Currency = supportedCurrency
	if c, ok := row.Fields["currency"]; ok {
		row.Currency = strings.ToUpper(c)
	}
	if row.Currency != supportedCurrency {
		row.quarantine(ReasonCurrencyNotSupported,
			fmt.Sprintf("currency %q is outside the configured scope (%s)", row.Currency, supportedCurrency))
		return
	}

	row.SourceStatus = row.Fields["status"]
	row.BusinessEventID = deriveBusinessEventID(*row)
}

// deriveBusinessEventID recomputes the identity that ties every source
// record for the same underlying event together, using the same function the
// generator used to create them — a shared derivation rather than two that
// agree today and drift tomorrow.
//
// The originator and the LMS both carry the partner's own loan reference, so
// the identity is derived directly. The bank carries no loan reference at
// all; the most it has is the instruction reference we published and it
// echoed back. Where that reference is well formed the identity is recovered
// from it; where it is absent, stale or mangled the record is left with no
// business event id, and reaches the matcher as something to be resolved on
// evidence rather than on a guess.
func deriveBusinessEventID(row Row) string {
	switch row.Source {
	case contracts.SourceOriginator:
		return events.BusinessEventID(row.Partner, row.Fields["loan_reference"], eventTypeDisbursement, row.BusinessDate)
	case contracts.SourceLMS:
		return events.BusinessEventID(row.Partner, row.Fields["partner_loan_ref"], eventTypeDisbursement, row.BusinessDate)
	case contracts.SourceBank:
		if id, ok := events.BusinessEventIDFromInstructionRef(row.Fields["linked_instruction_reference"]); ok {
			return id
		}
		return ""
	}
	return ""
}

// ParseAmount reads a monetary token in the representation a partner's
// contract declares.
//
// float_token is handled by ParseDecimal, exactly like rupee_decimal. The
// name records what the partner's system believes it is emitting; nothing
// here parses it through float64, which is the whole point of the
// distinction being visible in the contract at all.
func ParseAmount(raw string, p contracts.Partner) (money.Amount, error) {
	switch p.AmountFormat {
	case contracts.AmountPaiseInteger:
		return money.ParsePaise(raw)
	case contracts.AmountRupeeDecimal, contracts.AmountFloatToken:
		return money.ParseDecimal(raw)
	default:
		return money.Zero, fmt.Errorf("partner %s declares no amount_format", p.Code)
	}
}

// splitCSVLine parses exactly one CSV record.
func splitCSVLine(line string) ([]string, error) {
	r := csv.NewReader(strings.NewReader(line))
	r.FieldsPerRecord = -1
	rec, err := r.Read()
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// hashFields renders a row's fields in a stable, unambiguous form and hashes
// it. Sorted keys, and a unit separator between parts that cannot occur in
// any declared field, so no two distinct rows can hash alike by having their
// delimiters land differently.
func hashFields(fields map[string]string) string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte(0x1f)
		b.WriteString(fields[k])
		b.WriteByte(0x1e)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func hashRaw(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

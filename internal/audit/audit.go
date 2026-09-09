// Package audit implements the append-only, tamper-evident decision log.
//
// Every state change in the system writes an audit row in the same transaction
// as the change itself. No transition, no state change. That is what makes the
// log a reliable fold: control totals can be recomputed from it independently
// of the tables that hold current state, and a disagreement between the two
// localises a missing transition to a range of sequence numbers.
//
// Each row commits to its predecessor:
//
//	hash = sha256(prev_hash || canonical_json(content))
//
// so editing any historical field invalidates every hash after it. Verify
// reports the first break by sequence number.
//
// # Payload rule
//
// Before/after payloads must contain only strings, booleans, integers, null,
// and nested objects or arrays of those. Floating-point numbers are forbidden:
// they are reformatted unpredictably by JSON round-trips, which would make a
// correct chain fail verification. Amounts belong in the log as exact decimal
// strings, which is the right representation for money regardless.
package audit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GlobalChain is the default chain. The Phase 2 scale design replaces this
// single chain with per-partition chains and a daily Merkle root, because one
// global chain serialises every write behind one lock.
const GlobalChain = "global"

// GenesisHash is the predecessor of the first row in a chain.
const GenesisHash = "0000000000000000000000000000000000000000000000000000000000000000"

// Entry is a decision to record.
type Entry struct {
	// OccurredAt is the simulated clock for financial transitions, and the wall
	// clock for authentication and session events, which are not financial
	// outcomes.
	OccurredAt time.Time
	// Actor is a user_id, or "system:<component>" for automated decisions.
	Actor       string
	Action      string
	SubjectType string
	SubjectID   string
	RuleVersion string
	RunID       string
	Before      any
	After       any
	Reason      string
}

// Record is a persisted entry as read back from the chain.
type Record struct {
	Seq         int64     `json:"seq"`
	ChainID     string    `json:"chain_id"`
	OccurredAt  time.Time `json:"occurred_at"`
	Actor       string    `json:"actor"`
	Action      string    `json:"action"`
	SubjectType string    `json:"subject_type"`
	SubjectID   string    `json:"subject_id"`
	RuleVersion string    `json:"rule_version,omitempty"`
	RunID       string    `json:"run_id,omitempty"`
	Before      any       `json:"before_state,omitempty"`
	After       any       `json:"after_state,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	PrevHash    string    `json:"prev_hash"`
	Hash        string    `json:"hash"`
}

// Append writes one entry to the chain inside the caller's transaction and
// returns the persisted sequence number and hash.
//
// It takes a transaction-scoped advisory lock on the chain so that concurrent
// writers serialise: reading the current tip and appending after it must be
// atomic, or two writers would both chain from the same predecessor and produce
// a fork.
func Append(ctx context.Context, tx pgx.Tx, chainID string, e Entry) (Record, error) {
	if chainID == "" {
		chainID = GlobalChain
	}
	if e.Actor == "" || e.Action == "" || e.SubjectType == "" {
		return Record{}, fmt.Errorf("audit: actor, action and subject_type are required")
	}
	if e.OccurredAt.IsZero() {
		return Record{}, fmt.Errorf("audit: occurred_at is required — pass the simulated clock for financial transitions")
	}

	// Serialise readers of the tip. Released automatically at commit.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, chainID); err != nil {
		return Record{}, fmt.Errorf("audit: locking chain %q: %w", chainID, err)
	}

	prevHash := GenesisHash
	err := tx.QueryRow(ctx,
		`SELECT hash FROM audit_log WHERE chain_id = $1 ORDER BY seq DESC LIMIT 1`,
		chainID).Scan(&prevHash)
	if err != nil && err != pgx.ErrNoRows {
		return Record{}, fmt.Errorf("audit: reading chain tip: %w", err)
	}
	if err == pgx.ErrNoRows {
		prevHash = GenesisHash
	}

	before, err := canonicalJSON(e.Before)
	if err != nil {
		return Record{}, fmt.Errorf("audit: canonicalising before_state: %w", err)
	}
	after, err := canonicalJSON(e.After)
	if err != nil {
		return Record{}, fmt.Errorf("audit: canonicalising after_state: %w", err)
	}

	// Postgres timestamptz resolves to microseconds. Truncating here means the
	// value that is hashed is exactly the value that is stored, so a row read
	// back verifies. Hashing nanosecond precision that the column cannot hold
	// makes every chain fail verification immediately.
	occurredAt := e.OccurredAt.UTC().Truncate(time.Microsecond)

	content := content{
		ChainID:     chainID,
		OccurredAt:  occurredAt.Format(time.RFC3339Nano),
		Actor:       e.Actor,
		Action:      e.Action,
		SubjectType: e.SubjectType,
		SubjectID:   e.SubjectID,
		RuleVersion: e.RuleVersion,
		RunID:       e.RunID,
		Before:      before,
		After:       after,
		Reason:      e.Reason,
		PrevHash:    prevHash,
	}
	hash, err := content.hash()
	if err != nil {
		return Record{}, err
	}

	rec := Record{
		ChainID:     chainID,
		OccurredAt:  occurredAt,
		Actor:       e.Actor,
		Action:      e.Action,
		SubjectType: e.SubjectType,
		SubjectID:   e.SubjectID,
		RuleVersion: e.RuleVersion,
		RunID:       e.RunID,
		Reason:      e.Reason,
		PrevHash:    prevHash,
		Hash:        hash,
	}

	if err := tx.QueryRow(ctx, `
		INSERT INTO audit_log
			(chain_id, occurred_at, actor, action, subject_type, subject_id,
			 rule_version, run_id, before_state, after_state, reason, prev_hash, hash)
		VALUES ($1,$2,$3,$4,$5,$6,
		        NULLIF($7,''), NULLIF($8,''), $9, $10, NULLIF($11,''), $12, $13)
		RETURNING seq`,
		chainID, rec.OccurredAt, e.Actor, e.Action, e.SubjectType, e.SubjectID,
		e.RuleVersion, e.RunID, nullJSON(before), nullJSON(after), e.Reason, prevHash, hash,
	).Scan(&rec.Seq); err != nil {
		return Record{}, fmt.Errorf("audit: appending: %w", err)
	}
	return rec, nil
}

// AppendTx opens a transaction solely to record an entry. Use it only for
// events that change no other state — a login, for example. Anything that
// changes state must share that state's transaction via Append.
func AppendTx(ctx context.Context, pool *pgxpool.Pool, chainID string, e Entry) (Record, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("audit: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	rec, err := Append(ctx, tx, chainID, e)
	if err != nil {
		return Record{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Record{}, fmt.Errorf("audit: commit: %w", err)
	}
	return rec, nil
}

// content is the exact, ordered set of fields covered by the hash. Struct field
// order is the serialisation order, so this type defines the canonical form.
// Adding a field here changes every future hash and must be a migration-level
// decision.
type content struct {
	ChainID     string          `json:"chain_id"`
	OccurredAt  string          `json:"occurred_at"`
	Actor       string          `json:"actor"`
	Action      string          `json:"action"`
	SubjectType string          `json:"subject_type"`
	SubjectID   string          `json:"subject_id"`
	RuleVersion string          `json:"rule_version"`
	RunID       string          `json:"run_id"`
	Before      json.RawMessage `json:"before_state"`
	After       json.RawMessage `json:"after_state"`
	Reason      string          `json:"reason"`
	PrevHash    string          `json:"prev_hash"`
}

func (c content) hash() (string, error) {
	if c.Before == nil {
		c.Before = json.RawMessage("null")
	}
	if c.After == nil {
		c.After = json.RawMessage("null")
	}
	body, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("audit: marshalling content: %w", err)
	}
	sum := sha256.Sum256(append([]byte(c.PrevHash), body...))
	return hex.EncodeToString(sum[:]), nil
}

// VerifyResult is the outcome of walking a chain.
type VerifyResult struct {
	ChainID string `json:"chain_id"`
	Rows    int    `json:"rows"`
	OK      bool   `json:"ok"`
	// BreakAtSeq is the first row that fails verification, 0 when the chain is
	// intact.
	BreakAtSeq int64  `json:"break_at_seq,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

func (r VerifyResult) String() string {
	if r.OK {
		return fmt.Sprintf("chain %q intact: %d rows verified", r.ChainID, r.Rows)
	}
	return fmt.Sprintf("chain %q BROKEN at seq %d after %d verified rows: %s",
		r.ChainID, r.BreakAtSeq, r.Rows, r.Detail)
}

// Verify walks a chain in sequence order, recomputing every hash and checking
// every link, and reports the first break.
func Verify(ctx context.Context, pool *pgxpool.Pool, chainID string) (VerifyResult, error) {
	if chainID == "" {
		chainID = GlobalChain
	}
	res := VerifyResult{ChainID: chainID, OK: true}

	rows, err := pool.Query(ctx, `
		SELECT seq, occurred_at, actor, action, subject_type, subject_id,
		       coalesce(rule_version,''), coalesce(run_id,''),
		       before_state, after_state, coalesce(reason,''), prev_hash, hash
		FROM audit_log
		WHERE chain_id = $1
		ORDER BY seq`, chainID)
	if err != nil {
		return res, fmt.Errorf("audit: reading chain: %w", err)
	}
	defer rows.Close()

	expectedPrev := GenesisHash
	for rows.Next() {
		var (
			seq            int64
			occurredAt     time.Time
			actor          string
			action         string
			subjectType    string
			subjectID      string
			ruleVersion    string
			runID          string
			before, after  []byte
			reason         string
			prevHash, hash string
		)
		if err := rows.Scan(&seq, &occurredAt, &actor, &action, &subjectType, &subjectID,
			&ruleVersion, &runID, &before, &after, &reason, &prevHash, &hash); err != nil {
			return res, err
		}

		if prevHash != expectedPrev {
			res.OK, res.BreakAtSeq = false, seq
			res.Detail = fmt.Sprintf("link mismatch: prev_hash %s does not match the previous row's hash %s",
				short(prevHash), short(expectedPrev))
			return res, nil
		}

		cb, err := canonicalRaw(before)
		if err != nil {
			return res, fmt.Errorf("audit: seq %d before_state: %w", seq, err)
		}
		ca, err := canonicalRaw(after)
		if err != nil {
			return res, fmt.Errorf("audit: seq %d after_state: %w", seq, err)
		}

		want, err := content{
			ChainID:     chainID,
			OccurredAt:  occurredAt.UTC().Format(time.RFC3339Nano),
			Actor:       actor,
			Action:      action,
			SubjectType: subjectType,
			SubjectID:   subjectID,
			RuleVersion: ruleVersion,
			RunID:       runID,
			Before:      cb,
			After:       ca,
			Reason:      reason,
			PrevHash:    prevHash,
		}.hash()
		if err != nil {
			return res, err
		}
		if want != hash {
			res.OK, res.BreakAtSeq = false, seq
			res.Detail = fmt.Sprintf("content altered: stored hash %s, recomputed %s", short(hash), short(want))
			return res, nil
		}

		expectedPrev = hash
		res.Rows++
	}
	return res, rows.Err()
}

// canonicalJSON renders a value in a stable form: object keys sorted, no
// insignificant whitespace, numbers emitted as their original literals.
func canonicalJSON(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return canonicalRaw(raw)
}

func canonicalRaw(raw []byte) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber() // preserve numeric literals exactly
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var b strings.Builder
	if err := writeCanonical(&b, v); err != nil {
		return nil, err
	}
	return json.RawMessage(b.String()), nil
}

func writeCanonical(b *strings.Builder, v any) error {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case json.Number:
		if strings.ContainsAny(t.String(), ".eE") {
			return fmt.Errorf("audit: floating-point value %s is not permitted in an audit payload; "+
				"use an exact decimal string", t.String())
		}
		b.WriteString(t.String())
	case string:
		enc, err := json.Marshal(t)
		if err != nil {
			return err
		}
		b.Write(enc)
	case []any:
		b.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := writeCanonical(b, item); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			enc, err := json.Marshal(k)
			if err != nil {
				return err
			}
			b.Write(enc)
			b.WriteByte(':')
			if err := writeCanonical(b, t[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("audit: unsupported payload type %T", v)
	}
	return nil
}

func nullJSON(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return []byte(raw)
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

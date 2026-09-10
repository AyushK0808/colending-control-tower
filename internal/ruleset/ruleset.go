// Package ruleset implements the versioned, hashed registry of financial
// rules.
//
// A ruleset file is normalised to canonical JSON (sorted keys, stable number
// formatting) and hashed with SHA-256; that hash is the version identity
// every match, close and report refers to as rule_version. Activating an
// unchanged file must produce the same hash and be a documented no-op — that
// is what makes "same inputs, configuration, seed, and rule version produce
// the same result" a property of the system rather than an assertion about
// it.
//
// Environment configuration (internal/config) selects infrastructure and
// never reaches here. If a value can change a rupee, it belongs in a
// ruleset.
package ruleset

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"colending/internal/audit"
)

// Spec is a parsed, hashed ruleset ready to activate.
type Spec struct {
	Name       string
	SourcePath string
	Canonical  json.RawMessage
	ConfigHash string
}

// LoadFile reads and hashes a ruleset YAML file. It requires a top-level
// `name` string so the registry has something human-readable to show
// alongside the hash.
func LoadFile(path string) (Spec, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, fmt.Errorf("ruleset: reading %s: %w", path, err)
	}

	var raw any
	if err := yaml.Unmarshal(body, &raw); err != nil {
		return Spec{}, fmt.Errorf("ruleset: parsing %s: %w", path, err)
	}

	canonical, err := canonicalize(raw)
	if err != nil {
		return Spec{}, fmt.Errorf("ruleset: %s: %w", path, err)
	}

	name, err := topLevelName(raw)
	if err != nil {
		return Spec{}, fmt.Errorf("ruleset: %s: %w", path, err)
	}

	sum := sha256.Sum256(canonical)
	return Spec{
		Name:       name,
		SourcePath: path,
		Canonical:  canonical,
		ConfigHash: hex.EncodeToString(sum[:]),
	}, nil
}

func topLevelName(raw any) (string, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return "", fmt.Errorf("top level must be a mapping")
	}
	name, ok := m["name"].(string)
	if !ok || name == "" {
		return "", fmt.Errorf("a top-level string `name` is required")
	}
	return name, nil
}

// Result reports what Activate changed.
type Result struct {
	ConfigHash string
	Name       string
	NoOp       bool // the requested hash was already active
}

func (r Result) String() string {
	if r.NoOp {
		return fmt.Sprintf("ruleset %q (%s) is already active — no-op", r.Name, short(r.ConfigHash))
	}
	return fmt.Sprintf("activated ruleset %q (%s)", r.Name, short(r.ConfigHash))
}

// Activate makes spec the single active ruleset, audited under actor.
//
// If spec's hash is already the active ruleset, nothing in the database
// changes — but the attempt is still audited, so a rerun of an activation
// step is provably a no-op rather than silently unrecorded.
func Activate(ctx context.Context, pool *pgxpool.Pool, spec Spec, actor string, now time.Time) (Result, error) {
	if actor == "" {
		return Result{}, fmt.Errorf("ruleset: actor is required")
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return Result{}, fmt.Errorf("ruleset: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	var currentActiveHash string
	err = tx.QueryRow(ctx, `SELECT config_hash FROM ruleset WHERE active`).Scan(&currentActiveHash)
	hasActive := true
	if err == pgx.ErrNoRows {
		hasActive = false
	} else if err != nil {
		return Result{}, fmt.Errorf("ruleset: reading current active ruleset: %w", err)
	}

	if hasActive && currentActiveHash == spec.ConfigHash {
		if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
			OccurredAt:  now,
			Actor:       actor,
			Action:      "ruleset.activate_noop",
			SubjectType: "ruleset",
			SubjectID:   spec.ConfigHash,
			Reason:      fmt.Sprintf("%s already active; hash unchanged", spec.SourcePath),
		}); err != nil {
			return Result{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return Result{}, fmt.Errorf("ruleset: commit: %w", err)
		}
		return Result{ConfigHash: spec.ConfigHash, Name: spec.Name, NoOp: true}, nil
	}

	if hasActive {
		if _, err := tx.Exec(ctx, `UPDATE ruleset SET active = false WHERE active`); err != nil {
			return Result{}, fmt.Errorf("ruleset: deactivating current ruleset: %w", err)
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO ruleset (config_hash, name, source_path, canonical, active, created_at, created_by, activated_at, activated_by)
		VALUES ($1, $2, $3, $4, true, $5, $6, $5, $6)
		ON CONFLICT (config_hash) DO UPDATE SET
			active       = true,
			name         = EXCLUDED.name,
			source_path  = EXCLUDED.source_path,
			activated_at = EXCLUDED.activated_at,
			activated_by = EXCLUDED.activated_by`,
		spec.ConfigHash, spec.Name, spec.SourcePath, []byte(spec.Canonical), now, actor,
	); err != nil {
		return Result{}, fmt.Errorf("ruleset: activating: %w", err)
	}

	var before any
	if hasActive {
		before = map[string]any{"config_hash": currentActiveHash}
	}
	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt:  now,
		Actor:       actor,
		Action:      "ruleset.activated",
		SubjectType: "ruleset",
		SubjectID:   spec.ConfigHash,
		Before:      before,
		After:       map[string]any{"config_hash": spec.ConfigHash, "name": spec.Name, "source_path": spec.SourcePath},
		Reason:      fmt.Sprintf("activated from %s", spec.SourcePath),
	}); err != nil {
		return Result{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return Result{}, fmt.Errorf("ruleset: commit: %w", err)
	}
	return Result{ConfigHash: spec.ConfigHash, Name: spec.Name}, nil
}

// Active returns the currently active ruleset's hash and name, or ok=false
// if none has ever been activated.
func Active(ctx context.Context, pool *pgxpool.Pool) (hash, name string, ok bool, err error) {
	err = pool.QueryRow(ctx, `SELECT config_hash, name FROM ruleset WHERE active`).Scan(&hash, &name)
	if err == pgx.ErrNoRows {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("ruleset: reading active ruleset: %w", err)
	}
	return hash, name, true, nil
}

// canonicalize renders a YAML-decoded value as canonical JSON: object keys
// sorted, no insignificant whitespace, so that two byte-different files with
// the same logical content hash identically and the same file hashes
// identically on any machine.
func canonicalize(v any) (json.RawMessage, error) {
	norm, err := normalize(v)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	if err := writeCanonical(&b, norm); err != nil {
		return nil, err
	}
	return json.RawMessage(b.String()), nil
}

// normalize converts YAML's decoded types (map[string]any keys are already
// strings for scalar keys under yaml.v3, but nested maps and slices need
// recursive handling) into the plain-JSON type set writeCanonical expects.
func normalize(v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			nv, err := normalize(val)
			if err != nil {
				return nil, err
			}
			out[k] = nv
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			nv, err := normalize(val)
			if err != nil {
				return nil, err
			}
			out[i] = nv
		}
		return out, nil
	case string, bool, int, int64, float64, nil:
		return t, nil
	default:
		return nil, fmt.Errorf("unsupported YAML value type %T", v)
	}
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
	case int:
		fmt.Fprintf(b, "%d", t)
	case int64:
		fmt.Fprintf(b, "%d", t)
	case float64:
		enc, err := json.Marshal(t)
		if err != nil {
			return err
		}
		b.Write(enc)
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
		return fmt.Errorf("ruleset: unsupported canonical value type %T", v)
	}
	return nil
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"colending/migrations"
)

// migrateLockID guards the whole migration run. Two processes migrating
// concurrently would otherwise race on DDL.
const migrateLockID int64 = 8_314_770_001

// Applied describes one migration that this invocation actually ran.
type Applied struct {
	Name     string
	Checksum string
	Duration time.Duration
}

// Migrate applies every pending migration in lexical order, inside one
// transaction per file, and records each in schema_migrations.
//
// It is idempotent: running it twice applies nothing the second time. It also
// verifies that already-applied files have not since been edited — a changed
// migration means the schema in front of you is not the schema the checksum
// describes, which would silently break reproducibility.
func Migrate(ctx context.Context, pool *pgxpool.Pool) ([]Applied, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: acquiring connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrateLockID); err != nil {
		return nil, fmt.Errorf("store: acquiring migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, migrateLockID)
	}()

	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			name        text PRIMARY KEY,
			checksum    char(64)    NOT NULL,
			applied_at  timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		return nil, fmt.Errorf("store: creating schema_migrations: %w", err)
	}

	seen := map[string]string{}
	rows, err := conn.Query(ctx, `SELECT name, checksum FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("store: reading schema_migrations: %w", err)
	}
	for rows.Next() {
		var name, sum string
		if err := rows.Scan(&name, &sum); err != nil {
			rows.Close()
			return nil, err
		}
		seen[name] = sum
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	names, err := migrationNames()
	if err != nil {
		return nil, err
	}

	var applied []Applied
	for _, name := range names {
		body, err := migrations.FS.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("store: reading %s: %w", name, err)
		}
		sum := sha256.Sum256(body)
		checksum := hex.EncodeToString(sum[:])

		if existing, ok := seen[name]; ok {
			if existing != checksum {
				return nil, fmt.Errorf(
					"store: migration %s has changed since it was applied (recorded %s, now %s); "+
						"migrations are forward-only — add a new file instead of editing this one",
					name, existing[:12], checksum[:12])
			}
			continue
		}

		start := time.Now()
		if err := applyOne(ctx, conn.Conn(), name, string(body), checksum); err != nil {
			return applied, err
		}
		applied = append(applied, Applied{Name: name, Checksum: checksum, Duration: time.Since(start)})
	}
	return applied, nil
}

// applyOne runs a migration and records it in the same transaction, so a
// half-applied migration cannot be recorded as complete.
func applyOne(ctx context.Context, conn *pgx.Conn, name, body, checksum string) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store: begin %s: %w", name, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(ctx, body); err != nil {
		return fmt.Errorf("store: applying %s: %w", name, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO schema_migrations (name, checksum) VALUES ($1, $2)`,
		name, checksum); err != nil {
		return fmt.Errorf("store: recording %s: %w", name, err)
	}
	return tx.Commit(ctx)
}

func migrationNames() ([]string, error) {
	entries, err := fs.ReadDir(migrations.FS, ".")
	if err != nil {
		return nil, fmt.Errorf("store: listing migrations: %w", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

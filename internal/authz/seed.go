package authz

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"colending/internal/audit"
)

// UserFile is the parsed form of config/users.yaml.
type UserFile struct {
	Users []UserSpec `yaml:"users"`
}

// UserSpec is one seeded user. Exactly one of Password or PasswordHash must be
// set: Password is the development convenience and is hashed at seed time;
// PasswordHash lets a deployment seed without ever putting a plaintext
// credential in a file.
type UserSpec struct {
	UserID       string `yaml:"user_id"`
	DisplayName  string `yaml:"display_name"`
	Role         Role   `yaml:"role"`
	Password     string `yaml:"password"`
	PasswordHash string `yaml:"password_hash"`
	Disabled     bool   `yaml:"disabled"`
}

// SeedResult reports what a seed run changed.
type SeedResult struct {
	Created   []string
	Updated   []string
	Unchanged []string
}

func (r SeedResult) String() string {
	return fmt.Sprintf("users: %d created, %d updated, %d unchanged",
		len(r.Created), len(r.Updated), len(r.Unchanged))
}

// LoadUserFile reads and validates a user seed file.
func LoadUserFile(path string) (UserFile, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return UserFile{}, fmt.Errorf("authz: reading %s: %w", path, err)
	}
	var f UserFile
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true) // a typo in a security config must not be ignored
	if err := dec.Decode(&f); err != nil {
		return UserFile{}, fmt.Errorf("authz: parsing %s: %w", path, err)
	}
	if len(f.Users) == 0 {
		return UserFile{}, fmt.Errorf("authz: %s defines no users", path)
	}

	seen := map[string]bool{}
	var approvers int
	for i, u := range f.Users {
		switch {
		case u.UserID == "":
			return UserFile{}, fmt.Errorf("authz: %s: user %d has no user_id", path, i)
		case seen[u.UserID]:
			return UserFile{}, fmt.Errorf("authz: %s: duplicate user_id %q", path, u.UserID)
		case !u.Role.Valid():
			return UserFile{}, fmt.Errorf("authz: %s: user %q has invalid role %q (want operator, approver or auditor)",
				path, u.UserID, u.Role)
		case u.Password == "" && u.PasswordHash == "":
			return UserFile{}, fmt.Errorf("authz: %s: user %q has neither password nor password_hash", path, u.UserID)
		case u.Password != "" && u.PasswordHash != "":
			return UserFile{}, fmt.Errorf("authz: %s: user %q sets both password and password_hash", path, u.UserID)
		}
		seen[u.UserID] = true
		if u.Role == RoleApprover && !u.Disabled {
			approvers++
		}
	}
	// Segregation of duties is unenforceable with a single approver: every
	// approval would necessarily be a self-approval, and the control would look
	// like it passes only because nothing can ever be approved.
	if approvers < 2 {
		return UserFile{}, fmt.Errorf(
			"authz: %s defines %d enabled approver(s); at least 2 are required for "+
				"segregation of duties to be demonstrable", path, approvers)
	}
	return f, nil
}

// Seed applies a user file to the database, idempotently.
//
// A user whose stored record already matches the spec is left untouched and
// writes no audit row: re-running the seed must not manufacture a trail of
// changes that did not happen. Because argon2id salts are random, "matches" is
// determined by verifying the plaintext against the stored hash rather than by
// comparing hashes.
func Seed(ctx context.Context, pool *pgxpool.Pool, f UserFile, actor string, now time.Time) (SeedResult, error) {
	var res SeedResult

	for _, u := range f.Users {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return res, fmt.Errorf("authz: begin: %w", err)
		}

		outcome, err := seedOne(ctx, tx, u, actor, now)
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
			return res, err
		}
		if err := tx.Commit(ctx); err != nil {
			return res, fmt.Errorf("authz: commit for %q: %w", u.UserID, err)
		}

		switch outcome {
		case "created":
			res.Created = append(res.Created, u.UserID)
		case "updated":
			res.Updated = append(res.Updated, u.UserID)
		default:
			res.Unchanged = append(res.Unchanged, u.UserID)
		}
	}
	return res, nil
}

func seedOne(ctx context.Context, tx pgx.Tx, u UserSpec, actor string, now time.Time) (string, error) {
	var (
		existingName     string
		existingRole     Role
		existingHash     string
		existingDisabled bool
	)
	err := tx.QueryRow(ctx,
		`SELECT display_name, role, pw_hash, disabled FROM app_user WHERE user_id = $1 FOR UPDATE`,
		u.UserID,
	).Scan(&existingName, &existingRole, &existingHash, &existingDisabled)

	exists := true
	if errors.Is(err, pgx.ErrNoRows) {
		exists = false
	} else if err != nil {
		return "", fmt.Errorf("authz: reading user %q: %w", u.UserID, err)
	}

	// Decide whether anything actually differs before writing.
	if exists {
		passwordMatches := u.PasswordHash == existingHash
		if u.Password != "" {
			passwordMatches = VerifyPassword(existingHash, u.Password) == nil
		}
		if passwordMatches &&
			existingName == u.DisplayName &&
			existingRole == u.Role &&
			existingDisabled == u.Disabled {
			return "unchanged", nil
		}
	}

	hash := u.PasswordHash
	if u.Password != "" {
		// Reuse the stored hash when the password itself has not changed, so a
		// re-seed does not churn the salt for no reason.
		if exists && VerifyPassword(existingHash, u.Password) == nil {
			hash = existingHash
		} else if hash, err = HashPassword(u.Password); err != nil {
			return "", err
		}
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO app_user (user_id, display_name, pw_hash, role, disabled, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $6)
		ON CONFLICT (user_id) DO UPDATE SET
			display_name = EXCLUDED.display_name,
			pw_hash      = EXCLUDED.pw_hash,
			role         = EXCLUDED.role,
			disabled     = EXCLUDED.disabled,
			updated_at   = EXCLUDED.updated_at`,
		u.UserID, u.DisplayName, hash, string(u.Role), u.Disabled, now,
	); err != nil {
		return "", fmt.Errorf("authz: upserting user %q: %w", u.UserID, err)
	}

	action, before := "user.created", any(nil)
	if exists {
		action = "user.updated"
		before = map[string]any{
			"display_name": existingName,
			"role":         string(existingRole),
			"disabled":     existingDisabled,
		}
	}

	// Credential material never enters the audit log — only the fact that it
	// was set, and by whom.
	if _, err := audit.Append(ctx, tx, audit.GlobalChain, audit.Entry{
		OccurredAt:  now,
		Actor:       actor,
		Action:      action,
		SubjectType: "app_user",
		SubjectID:   u.UserID,
		Before:      before,
		After: map[string]any{
			"display_name": u.DisplayName,
			"role":         string(u.Role),
			"disabled":     u.Disabled,
		},
		Reason: "seeded from config/users.yaml",
	}); err != nil {
		return "", err
	}

	if exists {
		return "updated", nil
	}
	return "created", nil
}

package authz

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrUnknownUser is returned by Lookup for a user that does not exist. It is
// never returned by Authenticate, which collapses every failure into
// ErrInvalidCredentials so the login form cannot be used to enumerate users.
var ErrUnknownUser = errors.New("unknown user")

// Provider resolves and authenticates identities.
//
// The interface is the seam where a real identity provider would attach. The
// local implementation below is config-seeded on purpose: an external IdP would
// make the clean-environment run depend on a third party, which the brief's
// reproducibility requirement does not tolerate.
type Provider interface {
	// Authenticate verifies a credential. Every failure — unknown user, wrong
	// password, disabled account — returns ErrInvalidCredentials.
	Authenticate(ctx context.Context, userID, password string) (Identity, error)
	// Lookup resolves an identity without a credential.
	Lookup(ctx context.Context, userID string) (Identity, error)
}

// PostgresProvider is the local, config-seeded implementation.
type PostgresProvider struct {
	pool *pgxpool.Pool
}

// NewPostgresProvider returns a Provider backed by the app_user table.
func NewPostgresProvider(pool *pgxpool.Pool) *PostgresProvider {
	return &PostgresProvider{pool: pool}
}

var _ Provider = (*PostgresProvider)(nil)

// Authenticate verifies a password against the stored argon2id hash.
func (p *PostgresProvider) Authenticate(ctx context.Context, userID, password string) (Identity, error) {
	var (
		id       Identity
		hash     string
		disabled bool
	)
	err := p.pool.QueryRow(ctx,
		`SELECT user_id, display_name, role, pw_hash, disabled FROM app_user WHERE user_id = $1`,
		userID,
	).Scan(&id.UserID, &id.DisplayName, &id.Role, &hash, &disabled)

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Burn equivalent work so an unknown user and a wrong password are
		// indistinguishable by response time.
		VerifyDummy(password)
		return Identity{}, ErrInvalidCredentials
	case err != nil:
		return Identity{}, fmt.Errorf("authz: reading user: %w", err)
	}

	if err := VerifyPassword(hash, password); err != nil {
		return Identity{}, ErrInvalidCredentials
	}
	if disabled {
		return Identity{}, ErrInvalidCredentials
	}
	if !id.Role.Valid() {
		return Identity{}, fmt.Errorf("authz: user %q has invalid role %q", userID, id.Role)
	}
	return id, nil
}

// Lookup resolves an identity by user ID.
func (p *PostgresProvider) Lookup(ctx context.Context, userID string) (Identity, error) {
	var (
		id       Identity
		disabled bool
	)
	err := p.pool.QueryRow(ctx,
		`SELECT user_id, display_name, role, disabled FROM app_user WHERE user_id = $1`,
		userID,
	).Scan(&id.UserID, &id.DisplayName, &id.Role, &disabled)

	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Identity{}, ErrUnknownUser
	case err != nil:
		return Identity{}, fmt.Errorf("authz: reading user: %w", err)
	case disabled:
		return Identity{}, ErrUnknownUser
	}
	return id, nil
}

// List returns every user, ordered by ID. It backs the approver picker in the
// override flow, and returns no credential material.
func (p *PostgresProvider) List(ctx context.Context) ([]Identity, error) {
	rows, err := p.pool.Query(ctx,
		`SELECT user_id, display_name, role FROM app_user WHERE NOT disabled ORDER BY user_id`)
	if err != nil {
		return nil, fmt.Errorf("authz: listing users: %w", err)
	}
	defer rows.Close()

	var out []Identity
	for rows.Next() {
		var id Identity
		if err := rows.Scan(&id.UserID, &id.DisplayName, &id.Role); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

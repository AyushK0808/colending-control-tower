package authz

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const tokenIssuer = "colending-control-tower"

// ErrInvalidToken is returned for any token that is malformed, expired, signed
// with the wrong key, or signed with an unexpected algorithm.
var ErrInvalidToken = errors.New("invalid or expired session")

// Claims is the session payload. Role travels in the token so that a request
// can be authorised without a database round trip, at the cost of a role change
// taking until token expiry to apply — an acceptable trade at this TTL, and one
// a session table would reverse if revocation mattered more.
type Claims struct {
	Role        Role   `json:"role"`
	DisplayName string `json:"name"`
	jwt.RegisteredClaims
}

// TokenIssuer mints and verifies session tokens.
type TokenIssuer struct {
	secret []byte
	ttl    time.Duration
}

// NewTokenIssuer returns an issuer over an HMAC secret.
func NewTokenIssuer(secret []byte, ttl time.Duration) (*TokenIssuer, error) {
	if len(secret) < 32 {
		return nil, fmt.Errorf("authz: session secret must be at least 32 bytes, got %d", len(secret))
	}
	if ttl <= 0 {
		return nil, errors.New("authz: session ttl must be positive")
	}
	return &TokenIssuer{secret: secret, ttl: ttl}, nil
}

// TTL is the lifetime of issued tokens.
func (t *TokenIssuer) TTL() time.Duration { return t.ttl }

// Issue mints a session token for an identity, and returns it with its expiry.
func (t *TokenIssuer) Issue(id Identity, now time.Time) (string, time.Time, error) {
	if !id.Role.Valid() {
		return "", time.Time{}, fmt.Errorf("authz: cannot issue a token for invalid role %q", id.Role)
	}
	expires := now.Add(t.ttl)
	claims := Claims{
		Role:        id.Role,
		DisplayName: id.DisplayName,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   id.UserID,
			Issuer:    tokenIssuer,
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expires),
		},
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(t.secret)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("authz: signing session: %w", err)
	}
	return signed, expires, nil
}

// Verify validates a token and returns the identity it carries together with
// the moment the session expires.
//
// The signing method is pinned to HS256. Accepting whatever algorithm the token
// declares is the classic JWT vulnerability: it admits "alg":"none" and lets an
// attacker present an RS256 public key as an HMAC secret.
func (t *TokenIssuer) Verify(token string) (Identity, time.Time, error) {
	parsed, err := jwt.ParseWithClaims(token, &Claims{},
		func(tok *jwt.Token) (any, error) {
			if _, ok := tok.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method %v", tok.Header["alg"])
			}
			return t.secret, nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(tokenIssuer),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return Identity{}, time.Time{}, fmt.Errorf("%w: %v", ErrInvalidToken, err)
	}

	claims, ok := parsed.Claims.(*Claims)
	if !ok || !parsed.Valid {
		return Identity{}, time.Time{}, ErrInvalidToken
	}
	if !claims.Role.Valid() {
		return Identity{}, time.Time{}, fmt.Errorf("%w: unknown role %q", ErrInvalidToken, claims.Role)
	}
	if claims.ExpiresAt == nil {
		return Identity{}, time.Time{}, fmt.Errorf("%w: no expiry", ErrInvalidToken)
	}
	return Identity{
		UserID:      claims.Subject,
		DisplayName: claims.DisplayName,
		Role:        claims.Role,
	}, claims.ExpiresAt.Time, nil
}

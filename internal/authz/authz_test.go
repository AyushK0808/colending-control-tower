package authz

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestPasswordRoundTrip(t *testing.T) {
	const pw = "operator-demo-2026"

	hash, err := HashPassword(pw)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("hash is not PHC argon2id format: %q", hash)
	}
	if strings.Contains(hash, pw) {
		t.Fatal("the plaintext appears in the hash")
	}
	if err := VerifyPassword(hash, pw); err != nil {
		t.Fatalf("VerifyPassword with the correct password: %v", err)
	}
	if err := VerifyPassword(hash, pw+"x"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: want ErrInvalidCredentials, got %v", err)
	}
}

// Two hashes of the same password must differ, or the salt is not doing its
// job and identical passwords become visible across the directory.
func TestPasswordHashesAreSalted(t *testing.T) {
	a, err := HashPassword("same")
	if err != nil {
		t.Fatal(err)
	}
	b, err := HashPassword("same")
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("two hashes of the same password are identical; the salt is not random")
	}
}

func TestPasswordRejectsMalformedHash(t *testing.T) {
	for _, bad := range []string{
		"",
		"not-a-hash",
		"$argon2i$v=19$m=65536,t=3,p=2$c2FsdA$a2V5", // wrong variant
		"$argon2id$v=19$m=65536,t=3,p=2$!!!$a2V5",   // unreadable salt
	} {
		if err := VerifyPassword(bad, "whatever"); err == nil {
			t.Errorf("VerifyPassword(%q) accepted a malformed hash", bad)
		}
	}
}

func TestPasswordRejectsEmpty(t *testing.T) {
	if _, err := HashPassword(""); err == nil {
		t.Fatal("HashPassword accepted an empty password")
	}
}

func newIssuer(t *testing.T) *TokenIssuer {
	t.Helper()
	issuer, err := NewTokenIssuer([]byte("test-secret-that-is-long-enough!!"), time.Hour)
	if err != nil {
		t.Fatalf("NewTokenIssuer: %v", err)
	}
	return issuer
}

func TestTokenRoundTrip(t *testing.T) {
	issuer := newIssuer(t)
	want := Identity{UserID: "anita.fin", DisplayName: "Anita Desai", Role: RoleApprover}
	now := time.Now()

	token, expires, err := issuer.Issue(want, now)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !expires.After(now) {
		t.Fatalf("expiry %v is not after %v", expires, now)
	}

	got, gotExpires, err := issuer.Verify(token)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if got != want {
		t.Fatalf("identity round trip: got %+v, want %+v", got, want)
	}
	if !gotExpires.Equal(expires.Truncate(time.Second)) {
		t.Fatalf("expiry round trip: got %v, want %v", gotExpires, expires.Truncate(time.Second))
	}
}

func TestTokenRejectsWrongSecret(t *testing.T) {
	token, _, err := newIssuer(t).Issue(Identity{UserID: "u", Role: RoleOperator}, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	other, err := NewTokenIssuer([]byte("a-completely-different-secret!!!!"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := other.Verify(token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("token signed with another key was accepted: %v", err)
	}
}

// The classic JWT vulnerability: a token declaring "alg":"none" must never
// verify, however well-formed its claims are.
func TestTokenRejectsNoneAlgorithm(t *testing.T) {
	claims := Claims{
		Role:        RoleApprover,
		DisplayName: "Mallory",
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "mallory",
			Issuer:    tokenIssuer,
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	forged, err := jwt.NewWithClaims(jwt.SigningMethodNone, claims).
		SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatalf("constructing the forged token: %v", err)
	}

	if _, _, err := newIssuer(t).Verify(forged); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("an alg=none token was accepted: %v", err)
	}
}

func TestTokenRejectsExpired(t *testing.T) {
	issuer := newIssuer(t)
	// Issued far enough in the past that it has already expired.
	token, _, err := issuer.Issue(Identity{UserID: "u", Role: RoleOperator}, time.Now().Add(-2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := issuer.Verify(token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("an expired token was accepted: %v", err)
	}
}

func TestTokenIssuerRejectsShortSecret(t *testing.T) {
	if _, err := NewTokenIssuer([]byte("too-short"), time.Hour); err == nil {
		t.Fatal("NewTokenIssuer accepted a secret shorter than 32 bytes")
	}
}

func TestRolePermissions(t *testing.T) {
	cases := []struct {
		role Role
		perm Permission
		want bool
	}{
		{RoleAuditor, PermRead, true},
		{RoleAuditor, PermAct, false},
		{RoleAuditor, PermApprove, false},
		{RoleAuditor, PermClose, false},

		{RoleOperator, PermRead, true},
		{RoleOperator, PermAct, true},
		{RoleOperator, PermApprove, false},
		{RoleOperator, PermClose, false},

		{RoleApprover, PermRead, true},
		{RoleApprover, PermAct, true},
		{RoleApprover, PermApprove, true},
		{RoleApprover, PermClose, true},
	}
	for _, c := range cases {
		if got := c.role.Can(c.perm); got != c.want {
			t.Errorf("%s.Can(%s) = %v, want %v", c.role, c.perm, got, c.want)
		}
	}

	if Role("root").Valid() {
		t.Error("an unknown role reported itself valid")
	}
	if Role("root").Can(PermRead) {
		t.Error("an unknown role was granted a permission")
	}
}

func TestSegregationOfDuties(t *testing.T) {
	if err := CheckSegregationOfDuties("priya.ops", "priya.ops", "EXC-1"); err == nil {
		t.Fatal("a self-approval was permitted")
	} else {
		var sde *SelfApprovalError
		if !errors.As(err, &sde) {
			t.Fatalf("want *SelfApprovalError, got %T", err)
		}
		if !strings.Contains(err.Error(), "EXC-1") {
			t.Errorf("the refusal does not name the subject: %v", err)
		}
	}

	if err := CheckSegregationOfDuties("priya.ops", "anita.fin", "EXC-1"); err != nil {
		t.Fatalf("a distinct approver was refused: %v", err)
	}
}

func TestLoadUserFileRequiresTwoApprovers(t *testing.T) {
	// The committed directory must satisfy the rule, or segregation of duties
	// is undemonstrable in the shipped product.
	f, err := LoadUserFile("../../config/users.yaml")
	if err != nil {
		t.Fatalf("config/users.yaml does not load: %v", err)
	}

	var approvers int
	for _, u := range f.Users {
		if u.Role == RoleApprover && !u.Disabled {
			approvers++
		}
	}
	if approvers < 2 {
		t.Fatalf("config/users.yaml defines %d approvers, want at least 2", approvers)
	}
}

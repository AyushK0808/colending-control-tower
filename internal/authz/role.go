// Package authz owns identity, authentication, and the role boundaries the
// gate controls require.
//
// The brief asks for demonstrable operator and approver boundaries and for
// segregation of duties: a material override or a close approval must not be
// silently self-approved. Both are enforced here and audited on refusal — a
// refused action that still writes an audit row is the point, not an
// afterthought.
//
// Identity is deliberately behind a Provider interface. The local, config-
// seeded implementation keeps the clean-environment run free of any external
// identity provider, while the seam shows where a real IdP would attach.
package authz

import "fmt"

// Role is a user's assigned role. Roles are coarse on purpose: the brief asks
// for operator and approver boundaries, and inventing a fine-grained
// permission matrix would be scope this exercise does not need.
type Role string

const (
	// RoleOperator investigates and acts on exceptions, and requests approval
	// for anything material.
	RoleOperator Role = "operator"
	// RoleApprover can do everything an operator can, and additionally
	// authorises material overrides and close decisions — but never their own.
	RoleApprover Role = "approver"
	// RoleAuditor is read-only. It exists so that the audit trail can be
	// inspected without holding any capability to change state.
	RoleAuditor Role = "auditor"
)

// Roles lists every valid role, in order of increasing capability.
func Roles() []Role { return []Role{RoleAuditor, RoleOperator, RoleApprover} }

// Valid reports whether r is a known role.
func (r Role) Valid() bool {
	switch r {
	case RoleOperator, RoleApprover, RoleAuditor:
		return true
	}
	return false
}

func (r Role) String() string { return string(r) }

// Permission is a capability a role may hold.
type Permission string

const (
	// PermRead covers the ledger, queue, exception detail, audit and metrics
	// views. Every authenticated role holds it.
	PermRead Permission = "read"
	// PermAct covers taking ownership of an exception, adding evidence, and
	// requesting approval.
	PermAct Permission = "act"
	// PermApprove covers authorising a material override.
	PermApprove Permission = "approve"
	// PermClose covers recording a close-or-hold decision.
	PermClose Permission = "close"
)

var grants = map[Role]map[Permission]bool{
	RoleAuditor:  {PermRead: true},
	RoleOperator: {PermRead: true, PermAct: true},
	RoleApprover: {PermRead: true, PermAct: true, PermApprove: true, PermClose: true},
}

// Can reports whether the role holds the permission.
func (r Role) Can(p Permission) bool { return grants[r][p] }

// Identity is an authenticated user.
type Identity struct {
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	Role        Role   `json:"role"`
}

// Can reports whether the identity holds the permission.
func (i Identity) Can(p Permission) bool { return i.Role.Can(p) }

// SelfApprovalError is returned when an approval would be granted by the same
// user who requested it. It carries both parties so the refusal can be audited
// with evidence rather than as an opaque denial.
type SelfApprovalError struct {
	Actor    string
	Approver string
	Subject  string
}

func (e *SelfApprovalError) Error() string {
	return fmt.Sprintf("segregation of duties: %q cannot approve their own action on %s "+
		"(close-policy.yaml: self_approval_permitted=false)", e.Approver, e.Subject)
}

// CheckSegregationOfDuties refuses an approval granted by the requesting actor.
//
// It is a function rather than a method so that every call site is greppable:
// the control is only as good as the guarantee that no approval path bypasses
// it, and a reviewer should be able to enumerate the call sites in one search.
func CheckSegregationOfDuties(actor, approver, subject string) error {
	if actor != "" && actor == approver {
		return &SelfApprovalError{Actor: actor, Approver: approver, Subject: subject}
	}
	return nil
}

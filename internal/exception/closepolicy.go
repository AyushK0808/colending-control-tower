package exception

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"

	"colending/internal/money"
)

// ClosePolicy is the parsed, hashed form of config/close-policy.yaml. Every
// value here can change whether a business date closes, so every value here
// is versioned by the hash of the file it came from — recorded on every
// close_run row as policy_hash — never a Go constant.
type ClosePolicy struct {
	Name string
	Hash string

	// BlockingStatuses are the exception statuses that hold a business date
	// closed. An exception leaves this set only by being resolved or, where
	// its classification permits it, overridden.
	BlockingStatuses []Status

	// OverrideApprovalThreshold is the INR exposure above which an override
	// requires an approver distinct from the acting operator.
	OverrideApprovalThreshold money.Amount

	// SelfApprovalPermitted is always false in this build (brief §8:
	// "Material override and close approval cannot be silently
	// self-approved"). It is still read from configuration, not hard-coded,
	// per brief §7's close-policy instruction, so the refusal is a stated
	// policy an auditor can read rather than an assumption buried in code.
	SelfApprovalPermitted bool
}

type closePolicyFile struct {
	Name  string `yaml:"name"`
	Close struct {
		BlockingStatuses          []string `yaml:"blocking_statuses"`
		OverrideApprovalThreshold string   `yaml:"override_approval_threshold_inr"`
		SelfApprovalPermitted     bool     `yaml:"self_approval_permitted"`
	} `yaml:"close"`
}

// IsBlocking reports whether a status is one that holds a business date
// closed under this policy.
func (p ClosePolicy) IsBlocking(s Status) bool {
	for _, b := range p.BlockingStatuses {
		if b == s {
			return true
		}
	}
	return false
}

// LoadClosePolicy reads and validates the close policy file.
func LoadClosePolicy(path string) (ClosePolicy, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return ClosePolicy{}, fmt.Errorf("exception: reading %s: %w", path, err)
	}
	var f closePolicyFile
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return ClosePolicy{}, fmt.Errorf("exception: parsing %s: %w", path, err)
	}
	if f.Name == "" {
		return ClosePolicy{}, fmt.Errorf("exception: %s: a top-level `name` is required", path)
	}
	if len(f.Close.BlockingStatuses) == 0 {
		return ClosePolicy{}, fmt.Errorf("exception: %s: close.blocking_statuses must not be empty", path)
	}

	sum := sha256.Sum256(body)
	policy := ClosePolicy{
		Name:                  f.Name,
		Hash:                  hex.EncodeToString(sum[:]),
		SelfApprovalPermitted: f.Close.SelfApprovalPermitted,
	}
	if policy.SelfApprovalPermitted {
		// self_approval_permitted: false is a documented brief §8 requirement,
		// not a preference. A file that sets it true would silently defeat
		// segregation of duties, so it is refused at load time rather than
		// honoured at the handler.
		return ClosePolicy{}, fmt.Errorf(
			"exception: %s: self_approval_permitted=true is refused — brief §8 segregation of duties requires false", path)
	}

	for _, s := range f.Close.BlockingStatuses {
		st := Status(s)
		switch st {
		case StatusOpen, StatusOwned, StatusPendingApproval, StatusOverridden, StatusResolved:
		default:
			return ClosePolicy{}, fmt.Errorf("exception: %s: unknown blocking status %q", path, s)
		}
		policy.BlockingStatuses = append(policy.BlockingStatuses, st)
	}

	threshold, err := money.ParseDecimal(f.Close.OverrideApprovalThreshold)
	if err != nil {
		return ClosePolicy{}, fmt.Errorf("exception: %s: override_approval_threshold_inr: %w", path, err)
	}
	policy.OverrideApprovalThreshold = threshold

	return policy, nil
}

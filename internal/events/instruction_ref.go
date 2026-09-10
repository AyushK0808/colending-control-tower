package events

import "strings"

// InstructionRefPrefix is the prefix the originator puts in front of a
// business event id to form the instruction reference it publishes. The bank
// echoes that reference back on a settlement where it has one, which is what
// makes level 1 matching possible at all.
const InstructionRefPrefix = "INS-"

// idLength is the length of a business event id: the first 20 characters of
// the base32 encoding of the derivation hash.
const idLength = 20

// InstructionRef renders the instruction reference for a business event id.
func InstructionRef(businessEventID string) string {
	return InstructionRefPrefix + businessEventID
}

// BusinessEventIDFromInstructionRef recovers a business event id from an
// instruction reference, reporting whether the reference was well formed.
//
// A stale or mangled reference — "INS-<id>-STALE", a truncated id, a
// reference from another system entirely — returns ok=false rather than a
// best guess. That is deliberate: a reference we cannot verify must leave the
// record with no business event id at all, so it reaches the matcher as
// something to be resolved on evidence rather than as a confident and wrong
// identity.
func BusinessEventIDFromInstructionRef(ref string) (string, bool) {
	rest, found := strings.CutPrefix(ref, InstructionRefPrefix)
	if !found {
		return "", false
	}
	if !IsBusinessEventID(rest) {
		return "", false
	}
	return rest, true
}

// IsBusinessEventID reports whether s has the exact shape BusinessEventID
// produces: 20 characters of lowercase RFC 4648 base32.
func IsBusinessEventID(s string) bool {
	if len(s) != idLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '2' && c <= '7') {
			continue
		}
		return false
	}
	return true
}

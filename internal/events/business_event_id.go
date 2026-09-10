// Package events holds the small set of pure derivations that must produce
// byte-identical results wherever they are called: today that is the
// generator (which writes business_event_id into ground truth) and,
// starting at milestone M3, the ingestion path (which recomputes it from
// arriving source records). Sharing one function is what keeps those two
// call sites from drifting apart.
package events

import (
	"crypto/sha256"
	"encoding/base32"
	"strings"
)

// BusinessEventID derives the identifier that ties together every source
// record produced for the same underlying business event, independent of
// which source emitted it or in what order it arrives.
//
//	business_event_id = base32(sha256(partner ‖ partner_loan_ref ‖ event_type ‖ business_date))[:20]
//
// The brief's ‖ is realised here as a "|" field separator, chosen because it
// cannot appear inside any of the four inputs (partner codes, loan
// references and event types are alphanumeric; business_date is
// YYYY-MM-DD) — so no two distinct input tuples can collide by having their
// separators land differently.
func BusinessEventID(partner, partnerLoanRef, eventType, businessDate string) string {
	sum := sha256.Sum256([]byte(partner + "|" + partnerLoanRef + "|" + eventType + "|" + businessDate))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return strings.ToLower(enc[:20])
}

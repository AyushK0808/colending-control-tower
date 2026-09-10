package generator

import (
	"fmt"
	"math/rand/v2"
	"strings"
)

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// recordID returns a 20-character Crockford base32 identifier drawn from r.
// It carries no ordering and no partner tell by construction (every
// character is uniformly drawn), which is required for the anti-leakage exit
// gate: an ID must not let an evaluator infer which records are anomalous.
func recordID(r *rand.Rand, prefix string) string {
	var b strings.Builder
	b.WriteString(prefix)
	b.WriteByte('-')
	for i := 0; i < 20; i++ {
		b.WriteByte(crockford[r.IntN(len(crockford))])
	}
	return b.String()
}

// loanReference returns a partner loan reference with no ordering tell.
func loanReference(r *rand.Rand) string {
	return fmt.Sprintf("LN-%09d", r.IntN(900_000_000)+100_000_000)
}

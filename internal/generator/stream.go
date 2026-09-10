package generator

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
)

// Streams holds one independently seeded PCG stream per generation concern.
// Keeping them separate is the whole point: changing the anomaly rate in
// config must not reshuffle who exists in the population, or the live
// evaluation question "increase one anomaly rate and explain the resulting
// metrics" becomes unanswerable. Each stage of generation is written to draw
// from exactly one of these and never another.
type Streams struct {
	Population *rand.Rand
	Timing     *rand.Rand
	Anomaly    *rand.Rand
	Amounts    *rand.Rand
	Decoy      *rand.Rand
}

// NewStreams derives five independent streams from one master seed. Deriving
// by hashing the seed with a concern label, rather than by drawing five
// sub-seeds from a single source, means the streams are independent of the
// order in which they happen to be constructed.
func NewStreams(seed uint64) Streams {
	return Streams{
		Population: newStream(seed, "population"),
		Timing:     newStream(seed, "timing"),
		Anomaly:    newStream(seed, "anomaly"),
		Amounts:    newStream(seed, "amounts"),
		Decoy:      newStream(seed, "decoy"),
	}
}

func newStream(seed uint64, concern string) *rand.Rand {
	sum := sha256.Sum256([]byte(fmt.Sprintf("colending-generator:%d:%s", seed, concern)))
	s1 := binary.BigEndian.Uint64(sum[0:8])
	s2 := binary.BigEndian.Uint64(sum[8:16])
	return rand.New(rand.NewPCG(s1, s2))
}

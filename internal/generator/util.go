package generator

import (
	"fmt"
	"math/rand/v2"
)

// pickUnique draws count distinct indices in [0,n) that are not already in
// used, marking each as used as it is drawn. Rejection sampling is fine at
// the population sizes this generator works with.
func pickUnique(r *rand.Rand, n, count int, used map[int]bool) ([]int, error) {
	available := 0
	for i := 0; i < n; i++ {
		if !used[i] {
			available++
		}
	}
	if count > available {
		return nil, fmt.Errorf("generator: requested %d unique indices but only %d are available", count, available)
	}
	picked := make([]int, 0, count)
	for len(picked) < count {
		i := r.IntN(n)
		if used[i] {
			continue
		}
		used[i] = true
		picked = append(picked, i)
	}
	return picked, nil
}

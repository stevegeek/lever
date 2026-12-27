package treebackup

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

// A filter for a few digests takes none for another: the seeds are random,
// so a small filter's false positives came and went between runs.
func TestSmallBloomHasNoFalsePositives(t *testing.T) {
	sum := func(i int) string { return fmt.Sprintf("%x", sha256.Sum256([]byte{byte(i)})) }
	for range 5000 {
		b := newBloom(6)
		for i := range 6 {
			if b.has(sum(i)) {
				t.Fatalf("digest %d is held before it was added", i)
			}
			b.add(sum(i))
			if !b.has(sum(i)) {
				t.Fatalf("digest %d is not held once added", i)
			}
		}
	}
}

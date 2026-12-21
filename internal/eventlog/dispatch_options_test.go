package eventlog

import (
	"slices"
	"testing"
)

// Dispatches started in the same millisecond, as a test or a script starts them, keep apart.
func TestDispatchIDsAreUnique(t *testing.T) {
	var ids []string
	for range 200 {
		ids = append(ids, NewDispatchID())
	}
	if !slices.IsSorted(ids) || len(slices.Compact(slices.Clone(ids))) != len(ids) {
		t.Errorf("ids repeat or go back: %v", ids[:5])
	}
}

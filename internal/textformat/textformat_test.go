package textformat

import "testing"

// TestParseRejectAllocs: most lines are ordinary text, so telling that they
// are must cost no allocation.
func TestParseRejectAllocs(t *testing.T) {
	for _, s := range []string{"Compiling foo v1.2", "error: something failed", "12:30:00 lunch"} {
		line := []byte(s)
		if n := testing.AllocsPerRun(100, func() {
			if _, ok := Parse(line); ok {
				t.Errorf("%q was taken for a format", s)
			}
		}); n != 0 {
			t.Errorf("%q: %v allocations, want 0", s, n)
		}
	}
}

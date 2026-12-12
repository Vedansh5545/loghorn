package duckstore

import (
	"runtime"
	"testing"

	"github.com/jimbeveridge/loghorn/internal/config"
)

func TestMemoryAndThreads(t *testing.T) {
	const gib = 1 << 30
	for _, c := range []struct {
		ram     uint64
		cores   int
		memory  int64
		threads int
	}{
		{0, 8, 2 * gib, 8},        // RAM unknown
		{8 * gib, 2, 1 * gib, 2},  // floor
		{8 * gib, 8, 1 * gib, 4},  // one thread per 256 MiB
		{16 * gib, 4, 2 * gib, 4}, // a common laptop: unchanged
		{16 * gib, 8, 2 * gib, 8},
		{48 * gib, 18, 4 * gib, 16}, // many cores: capped
		{256 * gib, 64, 4 * gib, 16},
	} {
		m := memoryFor(c.ram)
		if th := threadsFor(m, c.cores); m != c.memory || th != c.threads {
			t.Errorf("%d GiB, %d cores: %d MiB, %d threads; want %d MiB, %d", c.ram/gib, c.cores, m>>20, th, c.memory>>20, c.threads)
		}
	}
	if th := threadsFor(100<<20, 8); th != 1 {
		t.Errorf("100 MiB: %d threads, want 1", th)
	}
}

// TestEngineThreads: an opened engine uses the limit and the thread count.
func TestEngineThreads(t *testing.T) {
	old := memoryLimit
	memoryLimit = 512 << 20
	t.Cleanup(func() { memoryLimit = old })
	e, err := OpenMemory(config.Input{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var threads int
	var limit string
	if err := e.DB().QueryRow("SELECT current_setting('threads'), current_setting('memory_limit')").Scan(&threads, &limit); err != nil {
		t.Fatal(err)
	}
	if want := min(2, runtime.NumCPU()); threads != want || limit != "512.0 MiB" {
		t.Errorf("threads %d, want %d; memory_limit %s", threads, want, limit)
	}
}

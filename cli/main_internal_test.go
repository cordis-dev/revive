package cli

import (
	"os"
	"runtime/debug"
	"testing"
)

func TestTuneGC(t *testing.T) {
	const before = 150
	restore := debug.SetGCPercent(before)
	t.Cleanup(func() { debug.SetGCPercent(restore) })

	t.Run("GOGC set", func(t *testing.T) {
		t.Setenv("GOGC", "150")
		tuneGC()
		if got := debug.SetGCPercent(before); got != before {
			t.Errorf("tuneGC set the GC target to %d, want %d as GOGC sets it", got, before)
		}
	})

	t.Run("GOGC unset", func(t *testing.T) {
		t.Setenv("GOGC", "") // restores GOGC when the test ends
		if err := os.Unsetenv("GOGC"); err != nil {
			t.Fatal(err)
		}
		tuneGC()
		if got := debug.SetGCPercent(before); got != gcPercent {
			t.Errorf("tuneGC set the GC target to %d, want %d", got, gcPercent)
		}
	})

	t.Run("GOGC empty", func(t *testing.T) {
		t.Setenv("GOGC", "")
		tuneGC()
		if got := debug.SetGCPercent(before); got != gcPercent {
			t.Errorf("tuneGC set the GC target to %d, want %d", got, gcPercent)
		}
	})
}

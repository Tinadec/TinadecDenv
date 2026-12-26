// Package testutil provides cache fixtures for SDK consumers.
package testutil

import (
	"errors"
	"os"
	"runtime"
	"testing"
	"time"
)

// CacheDir returns a private temporary directory for snapshot and attachment tests.
func CacheDir(t testing.TB) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Cleanup(func() {
			// A renamed snapshot can briefly keep an empty directory busy.
			// Retry only that directory, never remove files left by a late writer.
			err := os.RemoveAll(dir)
			var pe *os.PathError
			if errors.As(err, &pe) && errors.Is(err, os.ErrExist) {
				for delay := time.Millisecond; delay <= 64*time.Millisecond; delay *= 2 {
					time.Sleep(delay)
					err = os.Remove(pe.Path)
					if !errors.Is(err, os.ErrExist) {
						break
					}
				}
			}
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		})
	}
	return dir
}

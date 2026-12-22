package cmd

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// Clear host XDG overrides (e.g. GitHub Actions pre-sets XDG_CONFIG_HOME)
	// so tests that isolate HOME never leak into or read from the host runner.
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		_ = os.Unsetenv(key)
	}
	os.Exit(m.Run())
}

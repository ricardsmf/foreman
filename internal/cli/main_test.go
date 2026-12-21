package cli

import (
	"testing"

	"foreman/internal/place"
	"foreman/internal/rex/rextest"
	"foreman/internal/testkit"
)

func TestMain(m *testing.M) {
	// A fake agent host runs its foreman host commands in this process.
	rextest.HostBin, rextest.HostCmd = place.HostForemanBin, RunHostCmd
	testkit.Main(m)
}

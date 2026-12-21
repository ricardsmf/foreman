package ui

import (
	"testing"

	"foreman/internal/cli"
	"foreman/internal/core"
	"foreman/internal/rex/rextest"
	"foreman/internal/testkit"
)

func TestMain(m *testing.M) {
	// A fake agent host runs its foreman host commands in this process.
	rextest.HostBin, rextest.HostCmd = core.HostForemanBin, cli.RunHostCmd
	testkit.Main(m)
}

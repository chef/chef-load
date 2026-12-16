//go:build windows

package chef_load

import (
	"os"
	"syscall"
)

// stopSignals are the signals that make chef-load print its final report and
// exit. Windows has no SIGUSR1, so only Ctrl+C / Ctrl+Break (os.Interrupt) and
// SIGTERM are handled.
var stopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

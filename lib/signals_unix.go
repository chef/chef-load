//go:build !windows

package chef_load

import (
	"os"
	"syscall"
)

// stopSignals are the signals that make chef-load print its final report and
// exit. SIGUSR1 lets an operator request the report without stopping the host
// service manager's SIGTERM handling.
var stopSignals = []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGUSR1}

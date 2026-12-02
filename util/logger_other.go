//go:build !linux

package util

import (
	"fmt"
	"io"
	"os"
)

// platformLogWriter: journald is only available on Linux.
func platformLogWriter(withJournald bool) (w io.Writer, ok bool) {
	if withJournald {
		fmt.Fprintln(os.Stderr, "Warning: Journald logging is not supported on this operating system; using standard logging")
	}
	return nil, false
}

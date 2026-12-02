//go:build linux

package util

import (
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/coreos/go-systemd/v22/journal"
)

// journaldWriter sends each log line to journald with a priority derived from
// the slog level in the line.
type journaldWriter struct{}

func (w *journaldWriter) Write(p []byte) (n int, err error) {
	// Remove trailing newline if present (journald adds its own)
	msg := strings.TrimSuffix(string(p), "\n")

	err = journal.Send(msg, journalPriority(msg), map[string]string{
		"SYSLOG_IDENTIFIER": "stegodon",
	})
	if err != nil {
		// If journald write fails, fall back to stderr
		return fmt.Fprintf(os.Stderr, "%s", p)
	}
	return len(p), nil
}

// journalPriority maps the level written by the text or JSON slog handler.
func journalPriority(line string) journal.Priority {
	for _, l := range []struct {
		level slog.Level
		prio  journal.Priority
	}{
		{slog.LevelError, journal.PriErr},
		{slog.LevelWarn, journal.PriWarning},
		{slog.LevelDebug, journal.PriDebug},
	} {
		name := l.level.String()
		if strings.Contains(line, "level="+name) || strings.Contains(line, `"level":"`+name+`"`) {
			return l.prio
		}
	}
	return journal.PriInfo
}

// platformLogWriter returns the journald writer if requested and available.
func platformLogWriter(withJournald bool) (w *journaldWriter, ok bool) {
	if !withJournald {
		return nil, false
	}
	if !journal.Enabled() {
		fmt.Fprintln(os.Stderr, "Warning: Journald not available on this system; using standard logging")
		return nil, false
	}
	return &journaldWriter{}, true
}

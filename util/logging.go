package util

import (
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
)

var logWriter io.Writer = os.Stderr

// GetLogWriter returns the current log writer (for use by other packages)
func GetLogWriter() io.Writer {
	return logWriter
}

// ParseLogLevel maps a level name to a slog level (default info).
func ParseLogLevel(level string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// NewLogHandler builds the slog handler for the given format ("json" or text).
// omitTime drops the timestamp, for sinks that add their own (journald).
func NewLogHandler(w io.Writer, format, level string, omitTime bool) slog.Handler {
	opts := &slog.HandlerOptions{Level: ParseLogLevel(level)}
	if omitTime {
		opts.ReplaceAttr = func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		}
	}
	if strings.EqualFold(strings.TrimSpace(format), "json") {
		return slog.NewJSONHandler(w, opts)
	}
	return slog.NewTextHandler(w, opts)
}

// SetupLogging installs a structured slog logger as the process default.
// Output from the standard log package (Printf, Println etc.) is routed through the
// same handler at INFO level, so all output shares one format.
func SetupLogging(conf *AppConfig) {
	var journald bool
	if w, ok := platformLogWriter(conf.Conf.WithJournald); ok {
		logWriter = w
		journald = true
	}
	slog.SetDefault(slog.New(NewLogHandler(logWriter, conf.Conf.LogFormat, conf.Conf.LogLevel, journald)))
	if journald {
		log.SetFlags(0)
		slog.Info("Logging initialized with journald support")
	}
}

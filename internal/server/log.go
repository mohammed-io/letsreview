package server

import (
	"log/slog"
	"os"
)

// stderrWriter routes every write to the process's current os.Stderr. The
// JSON handler below is built once at package init; capturing the *os.File
// value at that moment would freeze the destination and hide boot
// diagnostics from tests (and embedders) that redirect os.Stderr around
// the code under test.
type stderrWriter struct{}

func (stderrWriter) Write(p []byte) (int, error) { return os.Stderr.Write(p) }

// Log is the server package's structured diagnostics logger: slog with a
// JSON handler on stderr at info level. main.go replaces it with the
// process logger (SetLogger) so --log-level / LETSREVIEW_LOG govern server
// lines too; embedded and test use keeps this default.
var Log = slog.New(slog.NewJSONHandler(stderrWriter{}, &slog.HandlerOptions{Level: slog.LevelInfo}))

// SetLogger installs l as the server package's diagnostics logger. Call it
// once at process startup, before the server starts serving; nil is
// ignored.
func SetLogger(l *slog.Logger) {
	if l != nil {
		Log = l
	}
}

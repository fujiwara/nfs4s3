package sqlitestore

import (
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/fujiwara/nfs4s3/objstore"
)

// logLines collects every line a logger gets, at the debug level and above.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (w *logLines) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, strings.TrimSpace(string(p)))
	return len(p), nil
}

func (w *logLines) with(msg string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(w.lines), func(line string) bool {
		return !strings.Contains(line, `msg="`+msg+`"`)
	})
}

// TestLitestreamIsQuiet checks that what Litestream does on the clock is in
// the log at the debug level: a server that is well says nothing every
// fifteen seconds. What the store says itself is at the info level.
func TestLitestreamIsQuiet(t *testing.T) {
	store := objstore.NewMemory()
	var logs logLines
	s := openStore(t, store, withFastCompaction, func(o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	commitTen(t, s, "a")
	of := []string{"compaction complete", "starting compaction monitor"}
	for _, msg := range of {
		waitFor(t, "Litestream to log "+msg, func() bool { return len(logs.with(msg)) > 0 })
		for _, line := range logs.with(msg) {
			if !strings.Contains(line, "level=DEBUG") {
				t.Errorf("Litestream logs above the debug level: %s", line)
			}
		}
	}
	own := "claimed the metadata store"
	waitFor(t, "the store to log that it claimed the metadata", func() bool { return len(logs.with(own)) > 0 })
	if line := logs.with(own)[0]; !strings.Contains(line, "level=INFO") {
		t.Errorf("the store logs its own message at another level than info: %s", line)
	}
}

// TestQuietLogger checks the logger that Litestream gets: its info is
// debug, and is not asked for when debug is off; a warning stays one.
func TestQuietLogger(t *testing.T) {
	var logs logLines
	l := quiet(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))).With("db", "meta")
	if l.Enabled(t.Context(), slog.LevelInfo) {
		t.Error("the info of Litestream is enabled where debug is off")
	}
	l.Info("compaction complete")
	l.Warn("something is wrong")
	if got := logs.with("compaction complete"); len(got) != 0 {
		t.Errorf("the info of Litestream is logged where debug is off: %v", got)
	}
	if got := logs.with("something is wrong"); len(got) != 1 || !strings.Contains(got[0], "level=WARN") || !strings.Contains(got[0], "db=meta") {
		t.Errorf("a warning of Litestream is logged as %v, want one at the level of a warning with its attributes", got)
	}
}

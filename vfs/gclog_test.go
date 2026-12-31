package vfs

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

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

func (w *logLines) first(msg string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range w.lines {
		if strings.Contains(line, `msg="`+msg+`"`) {
			return line
		}
	}
	return ""
}

// TestIdleGCLogsAtDebug checks that a pass of the garbage collection that
// deleted, repacked and merged nothing is logged at the debug level: every
// ten minutes a server that is idle would say that nothing happened.
func TestIdleGCLogsAtDebug(t *testing.T) {
	var logs logLines
	newEnv(t, func(o *Options) {
		o.GCInterval = 10 * time.Millisecond
		o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	deadline := time.Now().Add(time.Minute)
	for logs.first("garbage collection") == "" {
		if time.Now().After(deadline) {
			t.Fatal("no pass of the garbage collection was logged")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if line := logs.first("garbage collection"); !strings.Contains(line, "level=DEBUG") {
		t.Errorf("a pass that changed nothing is logged as: %s", line)
	}
}

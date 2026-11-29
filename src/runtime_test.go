package main

import (
	"io"
	"log/slog"
	"runtime/debug"
	"testing"
)

func TestRuntimeMemoryTargetHonorsExplicitGoSettings(t *testing.T) {
	previousMemory := debug.SetMemoryLimit(-1)
	previousGC := debug.SetGCPercent(100)
	defer debug.SetMemoryLimit(previousMemory)
	defer debug.SetGCPercent(previousGC)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	t.Setenv("GOMEMLIMIT", "")
	t.Setenv("GOGC", "")
	configureRuntime(256<<20, logger)
	if debug.SetMemoryLimit(-1) != 256<<20 {
		t.Fatal("default memory target was not applied")
	}
	if got := debug.SetGCPercent(75); got != 50 {
		t.Fatalf("GC percentage = %d, want 50", got)
	}
	t.Setenv("GOMEMLIMIT", "384MiB")
	t.Setenv("GOGC", "75")
	debug.SetMemoryLimit(384 << 20)
	configureRuntime(128<<20, logger)
	if debug.SetMemoryLimit(-1) != 384<<20 {
		t.Fatal("explicit Go memory limit was overwritten")
	}
	if got := debug.SetGCPercent(100); got != 75 {
		t.Fatal("explicit GC setting was overwritten")
	}
}

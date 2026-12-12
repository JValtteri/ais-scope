package main

import (
	"runtime/debug"
	"testing"
)

func TestApplyDefaultMemoryLimit(t *testing.T) {
	old := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(old)

	t.Setenv("GOMEMLIMIT", "123MiB")
	if applyDefaultMemoryLimit() {
		t.Fatal("limit applied despite GOMEMLIMIT")
	}
}

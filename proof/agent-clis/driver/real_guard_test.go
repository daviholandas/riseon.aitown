package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestRealModeFailsClosed(t *testing.T) {
	err := realCmdTotal(context.Background(), []string{"claude"})
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("unverified real run should be blocked, got %v", err)
	}
}

func TestOmpLoginDoesNotUseClaude(t *testing.T) {
	out, err := exec.Command("bash", "../login.sh", "omp").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "not implemented") {
		t.Fatalf("omp login should fail closed: %v: %s", err, out)
	}
}

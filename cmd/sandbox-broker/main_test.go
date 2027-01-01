package main

import "testing"

// Without the variable the broker keeps the limits it always had: a factory without agents opens one sandbox of up
// to BROKER_MAX_MEMORY_MB, and a hidden default pool below that would refuse every one of them.
func TestLoadPolicyReadsTotalMemoryPool(t *testing.T) {
	t.Setenv("BROKER_MAX_MEMORY_MB", "8192")
	for raw, want := range map[string]int64{"": 0, "5120": 5120, "0": 8192, "-1": 8192, "not-a-number": 8192} {
		t.Setenv("BROKER_MAX_TOTAL_MEMORY_MB", raw)
		if got := loadPolicyFromEnv().MaxTotalMemoryBytes / (1024 * 1024); got != want {
			t.Errorf("BROKER_MAX_TOTAL_MEMORY_MB=%q: pool = %d MiB, want %d", raw, got, want)
		}
	}
}

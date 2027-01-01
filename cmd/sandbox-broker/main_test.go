package main

import "testing"

// The total-memory pool is how the broker bounds every open sandbox together; an unreadable or zero value must
// fall back to the policy default instead of silently disabling the limit.
func TestLoadPolicyReadsTotalMemoryPool(t *testing.T) {
	t.Setenv("BROKER_MAX_TOTAL_MEMORY_MB", "5120")
	if got := loadPolicyFromEnv().MaxTotalMemoryBytes; got != 5120*1024*1024 {
		t.Fatalf("MaxTotalMemoryBytes = %d, want 5120 MiB", got)
	}
	for _, raw := range []string{"", "0", "-1", "not-a-number"} {
		t.Setenv("BROKER_MAX_TOTAL_MEMORY_MB", raw)
		if got, want := loadPolicyFromEnv().MaxTotalMemoryBytes, int64(4096*1024*1024); got != want {
			t.Errorf("BROKER_MAX_TOTAL_MEMORY_MB=%q: MaxTotalMemoryBytes = %d, want the default %d", raw, got, want)
		}
	}
}

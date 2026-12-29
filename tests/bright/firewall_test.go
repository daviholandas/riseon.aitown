package bright

import (
	"os"
	"strings"
	"testing"
)

func TestNftablesTemplateDeletesTableAndExpiresMeters(t *testing.T) {
	raw, err := os.ReadFile("../../ansible/roles/nftables/templates/nftables.conf.j2")
	if err != nil {
		t.Fatal(err)
	}
	tpl := string(raw)
	if strings.Contains(tpl, "flush ruleset\n") || strings.Contains(tpl, "flush table inet aitown_filter") {
		t.Fatal("nftables reload must preserve Docker rules and replace dynamic meters")
	}
	for _, want := range []string{
		"delete table inet aitown_filter",
		"type filter hook input priority filter; policy drop;",
		"type filter hook forward priority filter; policy drop;",
		"meter ssh_ratelimit_v4 { ip saddr timeout 5m limit rate 120/minute burst 30 packets }",
		"meter ssh_ratelimit_v6 { ip6 saddr timeout 5m limit rate 120/minute burst 30 packets }",
		"meta l4proto tcp ct status dnat ct original proto-dst {{ port }} accept",
		"meta l4proto udp ct status dnat ct original proto-dst {{ port }} accept",
	} {
		if !strings.Contains(tpl, want) {
			t.Fatalf("nftables template missing %q", want)
		}
	}
	// Accepting by output interface would open every published container port to the internet.
	if strings.Contains(tpl, "oifname \"") {
		t.Fatal("the forward chain must not accept by output interface")
	}
}

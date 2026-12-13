package provider

import (
	"errors"
	"strings"
	"testing"
)

func vps(id, host, state, ip string) VPSInfo {
	return VPSInfo{ID: id, Hostname: host, State: state, IPv4: ip}
}

func TestSelectNodesExplicitIDsAlwaysWin(t *testing.T) {
	all := []VPSInfo{vps("1", "srv1.example.net", "running", "203.0.113.1"), vps("2", "srv2.example.net", "running", "203.0.113.2"), vps("3", "srv3.example.net", "running", "203.0.113.3")}
	hub, spoke, err := SelectNodes(all, "3", "1")
	if err != nil || hub.ID != "3" || spoke.ID != "1" {
		t.Fatalf("hub=%+v spoke=%+v err=%v", hub, spoke, err)
	}
}

func TestSelectNodesUsesHostNameHints(t *testing.T) {
	all := []VPSInfo{vps("7", "aitown-spoke.example.net", "running", "203.0.113.7"), vps("8", "aitown-hub.example.net", "running", "203.0.113.8"), vps("9", "blog.example.net", "running", "203.0.113.9")}
	hub, spoke, err := SelectNodes(all, "", "")
	if err != nil || hub.ID != "8" || spoke.ID != "7" {
		t.Fatalf("hub=%+v spoke=%+v err=%v", hub, spoke, err)
	}
}

func TestSelectNodesTakesTheLeftOverOnceOneRoleIsKnown(t *testing.T) {
	all := []VPSInfo{vps("1", "srv1.example.net", "running", "203.0.113.1"), vps("2", "srv2.example.net", "running", "203.0.113.2")}
	hub, spoke, err := SelectNodes(all, "2", "")
	if err != nil || hub.ID != "2" || spoke.ID != "1" {
		t.Fatalf("hub=%+v spoke=%+v err=%v", hub, spoke, err)
	}
}

func TestSelectNodesNeverGuessesBetweenLookAlikes(t *testing.T) {
	all := []VPSInfo{vps("1", "srv1.example.net", "running", "203.0.113.1"), vps("2", "srv2.example.net", "running", "203.0.113.2")}
	_, _, err := SelectNodes(all, "", "")
	var sel *NodeSelectionError
	if !errors.As(err, &sel) || sel.Role != "hub" || len(sel.Candidates) != 2 {
		t.Fatalf("want a NodeSelectionError for the hub with both candidates, got %v", err)
	}
	if !strings.Contains(err.Error(), "--hub-vps-id") || !strings.Contains(err.Error(), "203.0.113.2") {
		t.Fatalf("the error must list the candidates and the flags to use: %v", err)
	}
}

func TestSelectNodesIgnoresDestroyedAndNeedsTwo(t *testing.T) {
	all := []VPSInfo{vps("1", "old-hub", "destroyed", ""), vps("2", "hub", "running", "203.0.113.2")}
	_, _, err := SelectNodes(all, "", "")
	var sel *NodeSelectionError
	if !errors.As(err, &sel) || sel.Role != "spoke" || !strings.Contains(sel.Reason, "needs two") {
		t.Fatalf("a destroyed VPS must not count, got %v", err)
	}
	if _, _, err := SelectNodes(all, "1", ""); err == nil {
		t.Fatal("an explicit id of a destroyed VPS must be refused")
	}
}

func TestSelectNodesRefusesUnknownSameAndAddresslessVPS(t *testing.T) {
	all := []VPSInfo{vps("1", "hub", "running", "203.0.113.1"), vps("2", "spoke", "creating", "")}
	if _, _, err := SelectNodes(all, "99", ""); err == nil {
		t.Fatal("an id outside the account must be refused")
	}
	if _, _, err := SelectNodes(all, "1", "1"); err == nil || !strings.Contains(err.Error(), "different") {
		t.Fatalf("hub and spoke must differ, got %v", err)
	}
	if _, _, err := SelectNodes(all, "", ""); err == nil || !strings.Contains(err.Error(), "no IPv4 yet") {
		t.Fatalf("a VPS without an address must be refused, got %v", err)
	}
}

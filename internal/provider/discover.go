package provider

import (
	"fmt"
	"strings"
)

// NodeSelectionError reports that the Hub or the Spoke could not be told apart among the account's VPS. Candidates
// are the VPS still unassigned, so an interactive caller can ask which one is Role.
type NodeSelectionError struct {
	Role       string // "hub" or "spoke"
	Candidates []VPSInfo
	Reason     string
}

func (e *NodeSelectionError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "cannot tell which VPS is the %s: %s", e.Role, e.Reason)
	for _, c := range e.Candidates {
		fmt.Fprintf(&b, "\n  id %s  %s  %s  ipv4 %s", c.ID, c.Hostname, c.State, orDash(c.IPv4))
	}
	fmt.Fprintf(&b, "\npass --hub-vps-id and --spoke-vps-id")
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func gone(state string) bool {
	switch strings.ToLower(state) {
	case "destroyed", "destroying":
		return true
	}
	return false
}

// SelectNodes chooses the Hub and the Spoke among an account's VPS. Explicit ids always win. Otherwise a VPS is
// taken for a role only when its host name says so ("hub" or "spoke") or it is the only one left once the other
// role is known. It never guesses between look-alikes: a wrong guess would put the Hub stack on the Spoke machine.
func SelectNodes(all []VPSInfo, hubID, spokeID string) (hub, spoke VPSInfo, err error) {
	var live []VPSInfo
	for _, v := range all {
		if !gone(v.State) {
			live = append(live, v)
		}
	}
	find := func(id string) (VPSInfo, bool) {
		for _, v := range live {
			if v.ID == strings.TrimSpace(id) {
				return v, true
			}
		}
		return VPSInfo{}, false
	}
	var haveHub, haveSpoke bool
	if strings.TrimSpace(hubID) != "" {
		if hub, haveHub = find(hubID); !haveHub {
			return hub, spoke, fmt.Errorf("VPS %s is not in this account (or is being destroyed)", hubID)
		}
	}
	if strings.TrimSpace(spokeID) != "" {
		if spoke, haveSpoke = find(spokeID); !haveSpoke {
			return hub, spoke, fmt.Errorf("VPS %s is not in this account (or is being destroyed)", spokeID)
		}
	}
	remaining := func() []VPSInfo {
		var out []VPSInfo
		for _, v := range live {
			if (haveHub && v.ID == hub.ID) || (haveSpoke && v.ID == spoke.ID) {
				continue
			}
			out = append(out, v)
		}
		return out
	}
	hinted := func(role, other string) []VPSInfo {
		var out []VPSInfo
		for _, v := range remaining() {
			name := strings.ToLower(v.Hostname)
			if strings.Contains(name, role) && !strings.Contains(name, other) {
				out = append(out, v)
			}
		}
		return out
	}
	if !haveHub {
		if c := hinted("hub", "spoke"); len(c) == 1 {
			hub, haveHub = c[0], true
		}
	}
	if !haveSpoke {
		if c := hinted("spoke", "hub"); len(c) == 1 && !(haveHub && c[0].ID == hub.ID) {
			spoke, haveSpoke = c[0], true
		}
	}
	// With one role known and a single VPS left, the left-over one is the other role.
	if haveHub != haveSpoke {
		if rest := remaining(); len(rest) == 1 {
			if haveHub {
				spoke, haveSpoke = rest[0], true
			} else {
				hub, haveHub = rest[0], true
			}
		}
	}
	switch {
	case !haveHub:
		return hub, spoke, &NodeSelectionError{Role: "hub", Candidates: remaining(), Reason: selectionReason(len(live))}
	case !haveSpoke:
		return hub, spoke, &NodeSelectionError{Role: "spoke", Candidates: remaining(), Reason: selectionReason(len(live))}
	}
	if hub.ID == spoke.ID {
		return hub, spoke, fmt.Errorf("the Hub and the Spoke must be different VPS (both are %s)", hub.ID)
	}
	for _, n := range []struct {
		role string
		vps  VPSInfo
	}{{"hub", hub}, {"spoke", spoke}} {
		if strings.TrimSpace(n.vps.IPv4) == "" {
			return hub, spoke, fmt.Errorf("the %s VPS %s (%s) has no IPv4 yet (state %q): wait until it is running", n.role, n.vps.ID, n.vps.Hostname, n.vps.State)
		}
	}
	return hub, spoke, nil
}

func selectionReason(live int) string {
	switch {
	case live < 2:
		return fmt.Sprintf("the account has %d VPS and the platform needs two", live)
	default:
		return "no host name says hub or spoke"
	}
}

package egressproxy

import "net/netip"

func IsBlockedIP(addr netip.Addr, allowTailnet bool) bool { return addr.IsLoopback() }

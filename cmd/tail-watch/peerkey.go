package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/types/key"
)

type peerKeyInfo struct {
	name    string
	expiry  time.Time
	expired bool
}

// peerKey resolves addr to the tailnet peer that owns it and returns its key
// expiry state. A subnet route never matches.
func (r *tsResolver) peerKey(ctx context.Context, addr string) (peerKeyInfo, bool, error) {
	if r == nil {
		return peerKeyInfo{}, false, errors.New("tailnet status unavailable")
	}
	if r.presence != nil && r.presence.seededNow() {
		if info, handled := r.peerKeyFromPresence(ctx, addr); handled {
			return info, true, nil
		}
	}
	st, err := r.cache.get(ctx)
	if err != nil {
		return peerKeyInfo{}, false, fmt.Errorf("tailscaled status: %w", err)
	}
	ps, ok := statusPeerByAddr(st, addr)
	if !ok {
		return peerKeyInfo{}, false, nil
	}
	return peerKeyFromStatus(ps, addr), true, nil
}

func (r *tsResolver) peerKeyFromPresence(ctx context.Context, addr string) (peerKeyInfo, bool) {
	trimmed := strings.TrimSpace(addr)
	if ip, err := netip.ParseAddr(trimmed); err == nil {
		info, ok := r.presence.ByIP(ip)
		if !ok {
			return peerKeyInfo{}, false
		}
		return peerKeyFromInfo(info, addr), true
	}
	info, prio, ok := r.presence.byNameWithPrio(trimmed)
	if !ok {
		return peerKeyInfo{}, false
	}
	// A hostname-only match in presence must not shadow Status.Self matching by
	// full or short MagicDNS name, since Status.Self is absent from presence.
	if prio == namePrioHost {
		if st, err := r.cache.get(ctx); err == nil && statusSelfBeatsHost(st, trimmed) {
			return peerKeyFromStatus(st.Self, addr), true
		}
	}
	return peerKeyFromInfo(info, addr), true
}

func statusSelfBeatsHost(st *ipnstate.Status, addr string) bool {
	if st == nil || st.Self == nil {
		return false
	}
	want := strings.TrimSuffix(strings.TrimSpace(addr), ".")
	suffix := strings.TrimSuffix(magicSuffix(st), ".")
	hit, ok := matchPeerName(st.Self, want, suffix)
	return ok && hit.prio < namePrioHost
}

func peerKeyFromInfo(info peerInfo, addr string) peerKeyInfo {
	return peerKeyInfo{
		name:    peerKeyDisplayName(info.DNSName, info.Name, info.HostName, addr),
		expiry:  info.KeyExpiry,
		expired: info.Expired,
	}
}

func peerKeyFromStatus(ps *ipnstate.PeerStatus, addr string) peerKeyInfo {
	var expiry time.Time
	if ps.KeyExpiry != nil {
		expiry = *ps.KeyExpiry
	}
	return peerKeyInfo{
		name:    peerKeyDisplayName(ps.DNSName, shortDNSName(ps.DNSName), ps.HostName, addr),
		expiry:  expiry,
		expired: ps.Expired,
	}
}

func statusPeerByAddr(st *ipnstate.Status, addr string) (*ipnstate.PeerStatus, bool) {
	if st == nil {
		return nil, false
	}
	addr = strings.TrimSpace(addr)
	if ip, err := netip.ParseAddr(addr); err == nil {
		return peerStatusAt(st, ip.Unmap())
	}
	ip, _, ok := matchPeer(addr, st)
	if !ok {
		return nil, false
	}
	return peerStatusAt(st, ip)
}

func peerStatusAt(st *ipnstate.Status, ip netip.Addr) (*ipnstate.PeerStatus, bool) {
	peers := make([]*ipnstate.PeerStatus, 0, 1+len(st.Peer))
	if st.Self != nil {
		peers = append(peers, st.Self)
	}
	keys := make([]key.NodePublic, 0, len(st.Peer))
	for k := range st.Peer {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key.NodePublic) int { return a.Compare(b) })
	for _, k := range keys {
		peers = append(peers, st.Peer[k])
	}
	var matches []*ipnstate.PeerStatus
	for _, ps := range peers {
		if ps != nil && peerOwnsIP(ps, ip) {
			matches = append(matches, ps)
		}
	}
	if len(matches) == 0 {
		return nil, false
	}
	slices.SortFunc(matches, func(a, b *ipnstate.PeerStatus) int {
		na, _ := trimmedDNS(a.DNSName)
		nb, _ := trimmedDNS(b.DNSName)
		if c := strings.Compare(na, nb); c != 0 {
			return c
		}
		return strings.Compare(a.HostName, b.HostName)
	})
	return matches[0], true
}

func peerKeyDisplayName(dns, name, host, addr string) string {
	if trimmed, ok := trimmedDNS(dns); ok {
		return trimmed
	}
	if name != "" {
		return name
	}
	if host != "" {
		return host
	}
	return strings.TrimSuffix(strings.TrimSpace(addr), ".")
}

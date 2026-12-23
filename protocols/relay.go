package protocols

import (
	"log"
	"net/netip"
	"strconv"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/internal/connectivity"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// Native pair relay through the shared connectivity service.
//
// Direct Pia mesh fails for some pairs (unreachable advertised addresses,
// one-sided NAT, broken LAN paths) while the signalling plane is healthy.
// The relay pool forwards UDP between two exact bound endpoints, so a pair
// that cannot meet directly can still mesh through it. The relay is purely
// additive: direct stations keep flowing untouched, and every relay failure
// degrades to direct-only play. Nothing here ever fails a matchmaking call.
//
// A stock NEX client is never told about TURN and never speaks a new
// transport. The only thing handed to it is one more station URL — a clone
// of the peer's own public station with the address and port replaced by
// the pair relay's endpoint. Whether Pia probes and uses an injected relay
// station must be measured per title. Only the connectivity service can
// attest a bound pair. Station reports do not prove a relay mapping.
type pairRelay struct {
	id       string
	pair     [2]uint64
	endpoint string
	expires  time.Time
	leases   [2]string
}

// pairKey orders two PIDs so a pair maps to one entry whichever side joins.
func pairKey(a, b uint64) string {
	if a < b {
		return strconv.FormatUint(a, 10) + "<" + strconv.FormatUint(b, 10)
	}
	return strconv.FormatUint(b, 10) + "<" + strconv.FormatUint(a, 10)
}

const relayTTLSeconds = 3600

// relayLeaseID returns the live endpoint-lease ID for pid, if any.
func (e *Env) relayLeaseID(pid uint64) (string, bool) {
	want := strconv.FormatUint(pid, 10)
	best := ""
	var bestExp time.Time
	for _, lease := range e.connectivityLeases {
		if lease.Key.Player != want || lease.ID == "" {
			continue
		}
		if time.Now().After(lease.ExpiresAt) {
			continue
		}
		if best == "" || lease.ExpiresAt.After(bestExp) {
			best, bestExp = lease.ID, lease.ExpiresAt
		}
	}
	return best, best != ""
}

// ensurePairRelays checks each peer once on join. Direct stations remain available.
func (e *Env) ensurePairRelays(gid uint32, joined uint64) {
	g, ok := e.Match.get(gid)
	if !ok {
		return
	}
	for _, pid := range participantPIDs(g) {
		if pid == joined {
			continue
		}
		e.ensurePairRelay(gid, joined, pid)
	}
}

// ensurePairRelay accepts an already verified allocation or an explicit probe.
func (e *Env) ensurePairRelay(gid uint32, a, b uint64) {
	if !e.UseRelay || e.Connectivity == nil || a == 0 || b == 0 || a == b {
		return
	}
	key := pairKey(a, b)
	if links := e.relayLinks[gid]; links != nil {
		if link := links[key]; link != nil && e.linkLive(link) {
			return
		}
	}
	first, ok := e.relayLeaseID(a)
	if !ok {
		return
	}
	second, ok := e.relayLeaseID(b)
	if !ok {
		return
	}
	// Allocation is idempotent for an ordered lease pair.
	if first > second {
		first, second = second, first
	}
	var relay connectivity.Relay
	var err error
	if e.RelayProbeOnly {
		relay, err = e.Connectivity.AllocateRelay(first, second, relayTTLSeconds)
	} else {
		relay = e.verifiedPair(first, second)
	}
	if err != nil {
		e.Network.RelayErrors.Add(1)
		return
	}
	// A fresh allocation is inactive. Never submit LAN or reported public
	// addresses as observations. Only explicit probes may expose an inactive socket.
	if relay.Bound && e.RelayProbeOnly {
		return
	}
	if !relay.Bound && !e.RelayProbeOnly {
		e.Network.RelayMissing.Add(1)
		return
	}
	if relay.Bound {
		e.Network.RelayBound.Add(1)
	} else {
		e.Network.RelayProbes.Add(1)
	}
	log.Printf("[%s] relay: gid=%d bound=%t endpoint=%s", e.Name, gid, relay.Bound, relay.Endpoint)
	if e.relayLinks == nil {
		e.relayLinks = map[uint32]map[string]*pairRelay{}
	}
	if e.relayLinks[gid] == nil {
		e.relayLinks[gid] = map[string]*pairRelay{}
	}
	e.relayLinks[gid][key] = &pairRelay{id: relay.ID, pair: [2]uint64{a, b}, endpoint: relay.Endpoint, expires: relay.ExpiresAt, leases: relay.Participants}
}

// relayStationFor clones the peer's public station with the pair relay's
// address and port, for self to probe. Empty when no bound relay joins the
// two, or when either side is missing — the caller then sends direct
// stations only.
func (e *Env) relayStationFor(gid uint32, self, peer uint64) string {
	if !e.UseRelay || self == 0 || peer == 0 || self == peer {
		return ""
	}
	// Proofs can finish after the room was joined. Recheck the local
	// snapshot when clients request stations, without allocating during reads.
	if !e.RelayProbeOnly && e.Match != nil {
		if g, exists := e.Match.get(gid); exists && g.participants[self] && g.participants[peer] {
			a, _ := e.relayLeaseID(self)
			b, _ := e.relayLeaseID(peer)
			if e.verifiedPair(a, b).Bound {
				e.ensurePairRelay(gid, self, peer)
			}
		}
	}
	links := e.relayLinks[gid]
	link, ok := links[pairKey(self, peer)]
	if !ok || !e.linkLive(link) {
		return ""
	}
	peerConn, connected := e.push.connection(peer)
	if !connected {
		return ""
	}
	return buildRelayStation(peerConn.Stations(), link.endpoint)
}

// buildRelayStation clones the peer's public station with the pair relay's
// address and port. Identity fields (PID, CID, RVCID, sid, type) stay exactly
// as the peer reported them: the prober addresses the same principal through
// a different path. Empty when there is nothing to clone or the relay
// endpoint does not parse.
func buildRelayStation(peerStations []string, relayEndpoint string) string {
	source := ""
	for _, raw := range peerStations {
		u := switchnex.Parse(raw)
		if source == "" {
			source = raw
		}
		if !isPrivateAddr(u.Get("address")) {
			source = raw
			break
		}
	}
	if source == "" {
		return ""
	}
	endpoint, err := netip.ParseAddrPort(relayEndpoint)
	if err != nil || !endpoint.IsValid() {
		return ""
	}
	u := switchnex.Parse(source)
	u.Set("address", endpoint.Addr().String())
	u.SetInt("port", uint64(endpoint.Port()))
	return u.String()
}

// appendStationURL adds one URL to an encoded list<StationURL> body. Any
// parse failure returns the input untouched: a relay station must never
// corrupt the direct stations it rides with.
func appendStationURL(encoded []byte, extra string) []byte {
	r := rmc.NewReader(encoded)
	n, err := r.ListHeader()
	if err != nil {
		return encoded
	}
	stations := make([]string, 0, n+1)
	for range n {
		s, err := r.String()
		if err != nil {
			return encoded
		}
		stations = append(stations, s)
	}
	if r.Remaining() != 0 {
		return encoded
	}
	stations = append(stations, extra)
	w := rmc.NewWriter()
	w.List(len(stations))
	for _, s := range stations {
		w.String(s)
	}
	return w.Bytes()
}

// dropPairRelays releases every pair relay involving leaving in gid.
func (e *Env) dropPairRelays(gid uint32, leaving uint64) {
	links := e.relayLinks[gid]
	if len(links) == 0 {
		return
	}
	for key, link := range links {
		if link.pair[0] != leaving && link.pair[1] != leaving {
			continue
		}
		delete(e.harborPairs, orderedLeases(link.leases[0], link.leases[1]))
		if e.Connectivity != nil {
			if err := e.Connectivity.ReleaseRelay(link.id); err != nil {
				log.Printf("[%s] relay: release gid=%d deferred: %v", e.Name, gid, err)
			}
		}
		delete(links, key)
	}
	if len(links) == 0 {
		delete(e.relayLinks, gid)
	}
}

// dropGatheringRelays releases every pair relay of a torn-down gathering.
func (e *Env) dropGatheringRelays(gid uint32) {
	links := e.relayLinks[gid]
	if len(links) == 0 {
		return
	}
	for _, link := range links {
		delete(e.harborPairs, orderedLeases(link.leases[0], link.leases[1]))
		if e.Connectivity != nil {
			if err := e.Connectivity.ReleaseRelay(link.id); err != nil {
				log.Printf("[%s] relay: release gid=%d deferred: %v", e.Name, gid, err)
			}
		}
	}
	delete(e.relayLinks, gid)
}

// Poll outside the secure-stage lock. A stale snapshot cannot admit a peer.
type relaySnapshot struct {
	until time.Time
	pairs map[[2]string]connectivity.Relay
}

func orderedLeases(a, b string) [2]string {
	if a > b {
		a, b = b, a
	}
	return [2]string{a, b}
}
func (e *Env) RefreshVerifiedRelays() {
	snap := &relaySnapshot{until: time.Now().Add(3 * time.Second), pairs: map[[2]string]connectivity.Relay{}}
	rows, err := e.Connectivity.BoundRelays(e.Name)
	if err != nil {
		e.Network.RelayErrors.Add(1)
	}
	for _, r := range rows {
		snap.pairs[orderedLeases(r.Participants[0], r.Participants[1])] = r
	}
	e.verified.Store(snap)
	for _, group := range e.playGroups {
		group.verified.Store(snap)
	}
}
func (e *Env) WatchVerifiedRelays() {
	if !e.UseRelay || e.RelayProbeOnly || e.Connectivity == nil {
		return
	}
	go func() {
		for {
			e.RefreshVerifiedRelays()
			time.Sleep(time.Second)
		}
	}()
}
func (e *Env) verifiedPair(a, b string) connectivity.Relay {
	snap := e.verified.Load()
	now := time.Now()
	if snap != nil && now.Before(snap.until) {
		r := snap.pairs[orderedLeases(a, b)]
		if e.HarborLab && r.Bound {
			// A released allocation may remain in the previous polling snapshot.
			p := e.harborPairs[orderedLeases(a, b)]
			if p == nil || p.relay.ID != r.ID || !now.Before(p.until) || !e.currentPair(p) {
				return connectivity.Relay{}
			}
		}
		if r.Bound && now.Before(r.ExpiresAt) {
			return r
		}
	}
	return connectivity.Relay{}
}
func (e *Env) linkLive(l *pairRelay) bool {
	if !time.Now().Before(l.expires) {
		return false
	}
	a, ok := e.relayLeaseID(l.pair[0])
	if !ok {
		return false
	}
	b, ok := e.relayLeaseID(l.pair[1])
	if !ok || orderedLeases(a, b) != orderedLeases(l.leases[0], l.leases[1]) {
		return false
	}
	return e.RelayProbeOnly || e.verifiedPair(a, b).ID == l.id
}
func (e *Env) canSeat(g *gathering, c *prudplite.Connection) bool {
	pid := c.PID
	if !g.nativeVisible(pid) {
		return false
	}
	if e.Eagle || e.directCompatibleWith(g, pid) {
		return true
	}
	if e.nativeRelayReady(g, c) {
		return true
	}
	if e.UseRelay && !e.RelayProbeOnly && e.Connectivity != nil {
		a, ok := e.relayLeaseID(pid)
		if ok {
			covered := true
			for other := range g.participants {
				if e.directCompatible(pid, other) {
					continue
				}
				b, live := e.relayLeaseID(other)
				if !live || !e.verifiedPair(a, b).Bound {
					covered = false
					break
				}
			}
			if covered {
				return true
			}
		}
	}
	e.Network.NATRejected.Add(1)
	return false
}

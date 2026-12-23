// NAT traversal (0x03) — hole-punch coordination. The punch itself happens
// directly between consoles; what the server owes them is a probe that fires
// from BOTH ends at once, an honest answer about relays, and enough knowledge of
// each peer's NAT to avoid seating two that can never reach each other.
//
//	0x01 RequestProbeInitiation        -> empty success
//	0x02 InitiateProbe                 -> empty success
//	0x03 RequestProbeInitiationExt     -> empty success, and InitiateProbe is
//	                                      PUSHED to every named target
//	0x04 ReportNATTraversalResult      -> empty success
//	0x05 ReportNATProperties           -> empty success, properties recorded
//	0x06 GetRelaySignatureKey          -> six-field descriptor (disabled by default)
//	0x07 ReportNATTraversalResultDetail-> empty success
//
// Answering 0x06 with an empty body is not the same as declining a relay: the
// newer Pia (Strikers' RelayMesh stack) performs this handshake before starting
// the match, cannot parse an empty answer, and never completes its match-start —
// the match connects and then never renders.
package protocols

import (
	"log"
	"net"
	"os"
	"strconv"
	"time"

	switchnex "github.com/openpak/switch-nex"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

func natTraversalHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	if c != nil {
		env.traceNAT(c.PID, c.Host, uint32(msg.MethodID), len(msg.Body))
	}
	switch msg.MethodID {
	case 0x03: // RequestProbeInitiationExt(list<StationURL> targets, StationURL self)
		pushInitiateProbe(env, c, msg)
		return success(msg, nil)

	case 0x05: // ReportNATProperties(u32 natMapping, u32 natFiltering, u32 rtt)
		recordNATProperties(env, c, msg)
		return success(msg, nil)

	case 0x06: // GetRelaySignatureKey -> relay descriptor
		env.Network.RelayRequests.Add(1)
		if c != nil && c.PID != 0 && len(msg.Body) == 0 && env.nativeRelay != nil && !env.nativeRelay.closed.Load() {
			c.NativeRelayRequested.Store(true)
		}
		return success(msg, env.relaySignatureKey())

	case 0x04, 0x07: // ReportNATTraversalResult(Ext): the client's own verdict
		reportNATResult(env, c, msg)
		return success(msg, nil)

	case 0x01, 0x02:
		return success(msg, nil)

	default:
		return notImplemented(env, msg)
	}
}

// NativeRelayDescriptor is the NEX method 6 response, not an OpenPak
// socket proof. Mode and address type are specific to the measured client.
type NativeRelayDescriptor struct {
	Mode         int32  `json:"mode"`
	Address      string `json:"address"`
	Port         uint16 `json:"port"`
	AddressType  int32  `json:"address_type"`
	GameServerID uint32 `json:"game_server_id"`
}

func (env *Env) relaySignatureKey() []byte {
	d := env.NativeProbe
	if env.nativeRelay != nil {
		d = env.nativeRelay.Descriptor()
	} else if env.lab != nil && env.lab.closed.Load() {
		d = NativeRelayDescriptor{}
	}
	w := rmc.NewWriter()
	w.U32(uint32(d.Mode))
	w.U64(nowDateTime())
	w.String(d.Address)
	w.U16(d.Port)
	w.U32(uint32(d.AddressType))
	w.U32(d.GameServerID)
	return w.Bytes()
}

// pushInitiateProbe relays a server-to-client InitiateProbe to every target the
// caller named, carrying the caller's own station so each target probes back.
// Without it only the joiner's NAT opens and the other console's Pia waits for a
// punch that never arrives.
func pushInitiateProbe(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) {
	r := rmc.NewReader(msg.Body)
	n, err := r.ListHeader()
	if err != nil || n > 32 {
		return
	}
	targets := make([]string, 0, n)
	for range n {
		s, err := r.String()
		if err != nil {
			return
		}
		targets = append(targets, s)
	}
	station, err := r.String()
	if err != nil {
		return
	}

	// Which station a peer is told to probe decides whether the punch can land
	// at all, so both halves are logged: what the caller asked us to push, and
	// every station it has registered. Two peers in one household advertise a
	// LAN address, and the port they pair it with is the one their NAT was seen
	// to use -- which is not their local port unless the router preserved it
	// (2026-09-20, Mario Kart 8 Deluxe: race starts, dies ten seconds in).
	log.Printf("[%s] nat: probe request pid=%s targets=%d stations=%d",
		env.Name, redact.Tag(c.PID), len(targets), len(c.Stations()))
	diagStations(env, c.PID, "probe-targets", targets)
	diagStations(env, c.PID, "probe-self", []string{station})

	self := switchnex.Parse(station)
	env.recordStationNAT(c.PID, "probe", self)
	publicSelf := self.Get("address") != "" && !isPrivateAddr(self.Get("address"))
	keepHairpin := diagEnabled(env.Name, os.Getenv("SWITCH_NEX_HAIRPIN_PROBES"))

	params := rmc.NewWriter()
	params.String(station)
	for _, t := range targets {
		pid := stationPID(t)
		if pid == 0 || pid == c.PID {
			continue
		}
		peer, ok := env.push.connection(pid)
		if !ok {
			env.minecraftProbe(c, pid, self)
			continue
		}
		pair := strconv.FormatUint(c.PID, 10) + ">" + strconv.FormatUint(pid, 10)
		if !publicSelf {
			if env.lanProbes == nil {
				env.lanProbes = map[string]time.Time{}
			}
			env.lanProbes[pair] = time.Now()
		} else if !keepHairpin && time.Since(env.lanProbes[pair]) < lanProbeWindow && sameLAN(c, peer) {
			// Same uplink, same LAN subnet: the LAN push for this pair is
			// (or was) sent on its own request. Pushing the public one too
			// has the peer punch through the router's hairpin NAT, and once
			// Pia locks onto that path every game packet loops through the
			// router -- the household that went dark for six minutes in
			// Clubhouse Games 51 (2026-10-25).
			log.Printf("[%s] nat: same-LAN pair pid=%s -> pid=%s, public probe withheld", env.Name, redact.Tag(c.PID), redact.Tag(pid))
			continue
		}
		req := rmc.EncodeRequest(ProtoNatTraversal, 0x02, env.push.nextCallID(), params.Bytes())
		if err := peer.SendRMC(req); err != nil {
			env.Network.ProbeErrors.Add(1)
			log.Printf("[%s] nat: probe push to pid=%s failed: %v", env.Name, redact.Tag(pid), err)
			continue
		}
		env.Network.Probes.Add(1)
		log.Printf("[%s] nat: pushed InitiateProbe pid=%s -> pid=%s", env.Name, redact.Tag(c.PID), redact.Tag(pid))
	}
}

// lanProbeWindow is how recently the caller's LAN push to a peer must have gone
// out for its public push to that peer to be withheld. Pia sends the two
// RequestProbeInitiationExt calls back to back (same millisecond in every
// trace); the window only has to cover that, and expire before a later,
// unrelated session between the same two players.
const lanProbeWindow = 10 * time.Second

// sameLAN reports whether two connections are one LAN behind one uplink: the
// same observed public address AND private LAN stations in the same subnet
// (/24 for IPv4, /64 for IPv6). A shared public address alone is not enough --
// unrelated households share carrier-grade NAT addresses, and one household
// can put devices on separate subnets (guest network, a mesh node in router
// mode) that only meet through the router. Those keep the hairpin path.
func sameLAN(a, b *prudplite.Connection) bool {
	if a.Host == "" || a.Host != b.Host {
		return false
	}
	la, lb := lanIP(a), lanIP(b)
	if la == nil || lb == nil {
		return false
	}
	if v4a, v4b := la.To4(), lb.To4(); v4a != nil && v4b != nil {
		return v4a.Mask(net.CIDRMask(24, 32)).Equal(v4b.Mask(net.CIDRMask(24, 32)))
	}
	return la.Mask(net.CIDRMask(64, 128)).Equal(lb.Mask(net.CIDRMask(64, 128)))
}

// lanIP is the connection's RFC1918 / ULA station address, or nil. Carrier
// grade NAT (100.64/10) is deliberately not a LAN here: two phones on one
// carrier are not on one network.
func lanIP(c *prudplite.Connection) net.IP {
	for _, raw := range c.Stations() {
		ip := net.ParseIP(switchnex.Parse(raw).Get("address"))
		if ip != nil && ip.IsPrivate() {
			return ip
		}
	}
	return nil
}

// natClass buckets a peer's reported NAT behaviour.
type natClass int

// NAT buckets. Unknown stays optimistic: a peer we cannot classify yet is never
// isolated on a guess.
const (
	natUnknown natClass = iota
	natOpen
	natModerate
	natStrict
)

func (n natClass) String() string {
	switch n {
	case natOpen:
		return "open"
	case natModerate:
		return "moderate"
	case natStrict:
		return "strict"
	default:
		return "unknown"
	}
}

// classifyNAT buckets from the mapping and filtering behaviour the console
// reports: both endpoint-independent is open, independent mapping with stricter
// filtering is moderate, and a symmetric mapping is strict. Switch Pia packs
// upper flag bits into natf (e.g. 34 = 0x22 = 0x20 | 2), so the RFC 4787 mode
// is read from the low nibble. An unreported mapping (0) never classifies as
// open.
func classifyNAT(mapping, filtering uint32) natClass {
	m, f := mapping&0x0f, filtering&0x0f
	if m == 0 {
		if f >= 2 {
			return natModerate
		}
		return natUnknown
	}
	if m == 1 {
		if f == 0 {
			return natUnknown
		}
		if f == 1 {
			return natOpen
		}
		return natModerate
	}
	return natStrict
}

// natCompatible reports whether two peers can likely punch to each other. Only
// the pairs that reliably fail are refused; unknown is fail-open. Seating a
// pair that cannot connect gives EVERYONE in that lobby a communication error,
// not just the two of them.
func natCompatible(a, b natClass) bool {
	if a == natUnknown || b == natUnknown {
		return true
	}
	if a == natStrict && (b == natStrict || b == natModerate) {
		return false
	}
	if b == natStrict && (a == natStrict || a == natModerate) {
		return false
	}
	return true
}

// directCompatible reports whether a and b can likely connect directly: either
// their NAT classes can hole-punch to each other, or both consoles are on the
// same household LAN (where Pia talks directly over RFC1918/ULA without NAT).
func (e *Env) directCompatible(a, b uint64) bool {
	if a == b || natCompatible(e.nat.get(a), e.nat.get(b)) {
		return true
	}
	ca, okA := e.push.connection(a)
	cb, okB := e.push.connection(b)
	return okA && okB && sameLAN(ca, cb)
}

// directCompatibleWith reports whether pid can directly reach every other
// participant already in g.
func (e *Env) directCompatibleWith(g *gathering, pid uint64) bool {
	for _, other := range participantPIDs(g) {
		if !e.directCompatible(pid, other) {
			return false
		}
	}
	return true
}

// recordNATProperties stores what a peer reports about its own NAT. An
// unclassified (0, 0) report never clears a class already learned from
// StationURL natm/natf fields.
func recordNATProperties(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) {
	r := rmc.NewReader(msg.Body)
	mapping, err := r.U32()
	if err != nil {
		return
	}
	filtering, err := r.U32()
	if err != nil {
		return
	}
	class := classifyNAT(mapping, filtering)
	if class != natUnknown {
		env.nat.put(c.PID, class)
	}
	log.Printf("[%s] nat: pid=%s mapping=%d filtering=%d -> %s", env.Name, redact.Tag(c.PID), mapping, filtering, class)
}

// recordStationNAT infers a peer's NAT class from the natm/natf parameters on
// its reported StationURLs. Titles such as MK8DX do not supply a usable NAT
// type via ReportNATProperties; they carry natm/natf on Register/RegisterEx,
// ReplaceURL and RequestProbeInitiationExt. Unclassified URLs (0, 0) never
// overwrite a previously known class.
func (e *Env) recordStationNAT(pid uint64, source string, urls ...*switchnex.URL) {
	if pid == 0 {
		return
	}
	best := natUnknown
	var bestM, bestF uint32
	for _, u := range urls {
		if u == nil {
			continue
		}
		m, f := uint32(u.GetInt("natm")), uint32(u.GetInt("natf"))
		c := classifyNAT(m, f)
		if c > best {
			best, bestM, bestF = c, m, f
		}
	}
	if best == natUnknown {
		return
	}
	prev := e.nat.get(pid)
	e.nat.put(pid, best)
	if prev != best {
		log.Printf("[%s] nat: pid=%s (%s) natm=%d natf=%d -> %s", e.Name, redact.Tag(pid), source, bestM, bestF, best)
	}
}

// stationPID reads the PID parameter out of a station URL string.
func stationPID(station string) uint64 {
	return parseStationPID(station)
}

// reportNATResult reads the verdict a client gives on its own hole punch. The
// answer is an empty acknowledgement either way -- the punch happens between
// the consoles and nothing here can change it -- but the verdict is the only
// place the client says whether it reached its peer, which is otherwise
// guesswork from the outside (2026-09-20, a race that plays and then ends).
//
// Layout: connection id of the peer, bool result, (detail i32 on 0x07), rtt.
func reportNATResult(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) {
	r := rmc.NewReader(msg.Body)
	cid, err := r.U32()
	if err != nil {
		return
	}
	ok, err := r.Bool()
	if err != nil {
		return
	}
	detail := uint32(0)
	if msg.MethodID == 0x07 {
		if detail, err = r.U32(); err != nil {
			return
		}
	}
	rtt, _ := r.U32()
	verdict := "FAILED"
	if ok {
		verdict = "ok"
		env.Network.PunchOK.Add(1)
	} else {
		env.Network.PunchFailed.Add(1)
	}
	log.Printf("[%s] nat: pid=%s punch to cid=%d %s (rtt=%dms detail=%d)", env.Name, redact.Tag(c.PID), cid, verdict, rtt, detail)
}

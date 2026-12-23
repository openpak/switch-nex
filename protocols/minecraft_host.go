package protocols

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// MinecraftPeer.GID identifies the source Wii U world. Switch uses a separate
// allocation so a native room can never alias a Wii U gathering.
type MinecraftListing struct {
	MinecraftConnection
	Probe     string `json:"probe,omitempty"`
	Gathering uint32 `json:"gathering"`
	AppField  string `json:"app_field"`
	Joined    bool   `json:"joined"`
}

type minecraftHost struct {
	minecraftSeat
	room      *gathering
	probe     string
	probeSent bool
}

// ReserveMinecraftHost requires a freshly verified friend pair. Keep these
// rooms out of byGID, including its browse, auto-match and migration paths.
func (e *Env) ReserveMinecraftHost(p MinecraftPeer) (MinecraftListing, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var zero MinecraftListing
	if e.Name != "minecraft" || e.Match == nil || p.GID == 0 || p.Host == 0 || p.Guest == 0 || p.Host == p.Guest || p.CID == 0 || p.Lease == "" || !p.Address.Addr().Is4() || p.Address.Port() == 0 {
		return zero, false
	}
	if _, online := e.push.connection(p.Host); online {
		return zero, false
	}
	for _, g := range e.Match.all() {
		if g.participants[p.Host] || g.participants[p.Guest] {
			return zero, false
		}
	}
	m := e.Match
	var h *minecraftHost
	for _, other := range m.minecraftHosts {
		q := other.peer
		if q == p {
			h = other
			continue
		}
		if q.GID == p.GID || q.Host == p.Host || q.Guest == p.Guest || q.Host == p.Guest || q.Guest == p.Host || q.Lease == p.Lease {
			return zero, false
		}
	}
	if h == nil {
		// Switch Edition 1.0.17 solo friends-only world. Leave console-specific
		// opaque data empty and use a neutral display label in both name fields.
		b := make([]byte, 356)
		binary.LittleEndian.PutUint16(b, 1920)
		copy(b[2:18], "Wii U Host")
		copy(b[39:55], "Wii U Host")
		// Source flags 3e 88 from the saved Peaceful superflat trial.
		// Use the native Switch saved Peaceful superflat profile (8c 3e 30).
		b[336], b[337], b[338] = 0x8c, 0x3e, 48
		b[345], b[346], b[347], b[348] = 1, 1, 1, 240
		s := &Session{GID: m.allocGID(), OwnerPID: p.Host, HostPID: p.Host, MinParticipants: 1, MaxParticipants: 8, OpenParticipation: true, ParticipationPolicy: 95, ApplicationBuffer: b}
		finalizeCreatedSession(e, s)
		if len(s.SessionKey) != 32 {
			return zero, false
		}
		station := fmt.Sprintf("prudp:/address=%s;port=%d;PID=%d;CID=%d;RVCID=65520;Pl=2;sid=15;type=3;natm=1;natf=1;upnp=0;pmp=0;probeinit=1", p.Address.Addr(), p.Address.Port(), p.Host, p.CID)
		h = &minecraftHost{minecraftSeat: minecraftSeat{peer: p, station: station}, room: &gathering{sess: s, participants: map[uint64]bool{p.Host: true}, version: "00110000", wiiuStation: station}}
		if m.minecraftHosts == nil {
			m.minecraftHosts = make(map[uint32]*minecraftHost)
		}
		m.minecraftHosts[s.GID] = h
	}
	s := h.room.sess
	if h.timer != nil {
		h.timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(45*time.Second, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if m.minecraftHosts[s.GID] == h && h.timer == timer {
			delete(m.minecraftHosts, s.GID)
		}
	})
	h.timer = timer
	var field [32]byte
	binary.LittleEndian.PutUint32(field[:], 1)
	binary.LittleEndian.PutUint32(field[4:], s.GID)
	binary.LittleEndian.PutUint64(field[8:], p.Host)
	binary.LittleEndian.PutUint32(field[20:], 1920)
	binary.LittleEndian.PutUint32(field[24:], 15)
	return MinecraftListing{Probe: h.probe, MinecraftConnection: MinecraftConnection{Host: p.Host, Guest: p.Guest, SessionKey: append([]byte(nil), s.SessionKey...)}, Gathering: s.GID, AppField: fmt.Sprintf(`{"sys_description":"Playing Alone - Enjoying the view!","0":"%x"}`, field), Joined: h.room.participants[p.Guest]}, true
}

func (e *Env) ReleaseMinecraftHost(source uint32, lease string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Match == nil {
		return
	}
	for gid, h := range e.Match.minecraftHosts {
		if h.peer.GID == source && h.peer.Lease == lease {
			h.timer.Stop()
			delete(e.Match.minecraftHosts, gid)
		}
	}
}

// Called under Env.mu only from targeted detail, join and roster requests.
func (e *Env) lookupGathering(gid uint32, pid uint64) (*gathering, bool) {
	if h := e.Match.minecraftHosts[gid]; h != nil {
		if pid != h.peer.Guest || e.AppVersion(pid) != h.room.version {
			return nil, false
		}
		return h.room, true
	}
	return e.Match.nativeRoom(gid, pid)
}

func (e *Env) leaveMinecraftHost(gid uint32, pid uint64) {
	if h := e.Match.minecraftHosts[gid]; h != nil && h.peer.Guest == pid {
		h.probe = ""
		h.probeSent = false
		delete(h.room.participants, pid)
		h.room.sess.ParticipationCount = 1
		h.room.sess.ApplicationBuffer[346] = 1
	}
}

func minecraftStationResponse(msg *rmc.RMCMessage, station string) []byte {
	w := rmc.NewWriter()
	w.List(1)
	w.String(station)
	return success(msg, w.Bytes())
}

// A guest can ask the station to probe only its own registered public
// endpoint. Never forward a caller-supplied target or private address.
func (e *Env) minecraftProbe(c *prudplite.Connection, target uint64, self *switchnex.URL) {
	if e.Name != "minecraft" || e.Match == nil {
		return
	}
	for _, h := range e.Match.minecraftHosts {
		if h.peer.Host != target || h.peer.Guest != c.PID || !h.room.participants[c.PID] {
			continue
		}
		// A console host asks the guest to probe its own station too.
		// Send only the configured relay, never a URL from this request.
		// A Switch answers InitiateProbe with another request. Acknowledge
		// retries without creating a loop of reciprocal pushes.
		if !h.probeSent {
			h.probeSent = true
			params := rmc.NewWriter()
			params.String(h.station)
			if err := c.SendRMC(rmc.EncodeRequest(ProtoNatTraversal, 2, e.push.nextCallID(), params.Bytes())); err != nil {
				e.Network.ProbeErrors.Add(1)
			} else {
				e.Network.Probes.Add(1)
			}
		}
		ip, err := netip.ParseAddr(c.Host)
		ip = ip.Unmap()
		port := self.GetInt("port")
		if err != nil || !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() || port < 1024 || port > 65535 {
			return
		}
		// The NAT socket can be ephemeral. Accept a different port only
		// when the probe and the registered station both name the secure
		// connection's public address. Never take the destination IP from self.
		for _, raw := range c.Stations() {
			station := switchnex.Parse(raw)
			if station.Get("address") != ip.String() {
				continue
			}
			if station.GetInt("port") != port && self.Get("address") != ip.String() {
				continue
			}
			h.probe = netip.AddrPortFrom(ip, uint16(port)).String()
			return
		}
		return
	}
}

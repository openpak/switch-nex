package protocols

import (
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/openpak/switch-nex/rmc"
)

// MinecraftPeer is the authenticated bridge's claim on one guest seat.
// A new attempt uses a new lease so delayed leaves cannot evict a rejoin.
type MinecraftPeer struct {
	Host, Guest uint64
	GID, CID    uint32
	Address     netip.AddrPort
	Lease       string
}

type MinecraftConnection struct {
	Host       uint64 `json:"host_pid"`
	Guest      uint64 `json:"guest_pid"`
	SessionKey []byte `json:"session_key"`
}

type minecraftSeat struct {
	peer    MinecraftPeer
	station string
	timer   *time.Timer
}

func (g *gathering) minecraftRestricted() bool {
	s := g.sess
	return s.CodeWord != "" || s.UserPasswordEnabled || s.SystemPasswordEnabled || s.UserPassword != "" || g.systemPassword != ""
}

// AdmitMinecraftPeer requires a verified friend pair. The HTTP boundary
// resolves both identities before this method takes the matchmaking lock.
func (e *Env) AdmitMinecraftPeer(p MinecraftPeer) (MinecraftConnection, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var zero MinecraftConnection
	refused := errors.New("Minecraft world unavailable")
	if e.Name != "minecraft" || e.Match == nil || p.Guest == 0 || p.Host == 0 || p.Host == p.Guest || p.CID == 0 || p.Lease == "" || !p.Address.IsValid() || p.Address.Port() == 0 {
		return zero, refused
	}
	for _, h := range e.Match.minecraftHosts {
		if h.peer.Host == p.Guest || h.peer.Guest == p.Guest {
			return zero, refused
		}
	}
	g, ok := e.Match.get(p.GID)
	if !ok || !g.participants[p.Host] || g.sess.HostPID != p.Host || g.sess.OwnerPID != p.Host || g.version != "00110000" || g.minecraftRestricted() || len(g.sess.SessionKey) != 32 {
		return zero, refused
	}
	if g.pair != nil && (p.Host != g.pair.host || p.Guest != g.pair.guest) {
		return zero, refused
	}
	s := g.sess
	b := s.ApplicationBuffer
	if s.MaxParticipants != 8 || s.ParticipationPolicy != 95 || len(b) != 356 || b[0] != 0x80 || b[1] != 7 || (b[336] != 0x89 && b[336] != 0x8d) || b[347] != 1 {
		return zero, refused
	}
	host, ok := e.push.connection(p.Host)
	if !ok {
		return zero, refused
	}
	if _, live := e.push.connection(p.Guest); live {
		return zero, refused
	}
	stations := host.Stations()
	if len(stations) == 0 {
		return zero, refused
	}
	seat := g.minecraft
	if seat == nil {
		if !e.Match.isOpen(g) || len(g.participants) != 1 || b[346] != 1 {
			return zero, refused
		}
		for _, other := range e.Match.all() {
			if other.participants[p.Guest] {
				return zero, refused
			}
		}
		station := fmt.Sprintf("prudp:/address=%s;port=%d;PID=%d;CID=%d;RVCID=65521;Pl=2;sid=15;type=3;natm=1;natf=1;upnp=0;pmp=0;probeinit=1", p.Address.Addr(), p.Address.Port(), p.Guest, p.CID)
		seat = &minecraftSeat{peer: p, station: station}
		g.minecraft = seat
		g.participants[p.Guest] = true
		s.ParticipationCount++
		e.notify(p.Host, notificationEvent{SourcePID: p.Guest, Type: NotifyParticipate, Param1: uint64(p.GID), Param2: p.Guest, Param3: 2})
		params := rmc.NewWriter()
		params.String(station)
		if err := host.SendRMC(rmc.EncodeRequest(ProtoNatTraversal, 2, e.push.nextCallID(), params.Bytes())); err != nil {
			leaveGathering(e, p.GID, g, p.Guest)
			return zero, refused
		}
		e.Network.Probes.Add(1)
		e.Network.Joins.Add(1)
	} else if seat.peer != p || !g.participants[p.Guest] {
		return zero, refused
	}
	// Replace the timer, checking its identity under the same lock as renewal.
	if seat.timer != nil {
		seat.timer.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(45*time.Second, func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		if current, ok := e.Match.get(p.GID); ok && current == g && g.minecraft == seat && seat.timer == timer {
			leaveGathering(e, p.GID, g, p.Guest)
		}
	})
	seat.timer = timer
	return MinecraftConnection{Host: p.Host, Guest: p.Guest, SessionKey: append([]byte(nil), s.SessionKey...)}, nil
}

func (e *Env) ReleaseMinecraftPeer(gid uint32, lease string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.Name != "minecraft" || e.Match == nil {
		return
	}
	if g, ok := e.Match.get(gid); ok && g.minecraft != nil && g.minecraft.peer.Lease == lease {
		leaveGathering(e, gid, g, g.minecraft.peer.Guest)
	}
}

// Release before migration: the bridge must never inherit world ownership.
func (e *Env) detachMinecraft(g *gathering, pid uint64) {
	seat := g.minecraft
	if seat == nil || (seat.peer.Host != pid && seat.peer.Guest != pid) {
		return
	}
	g.minecraft = nil
	if seat.timer != nil {
		seat.timer.Stop()
	}
	if pid == seat.peer.Host {
		leaveGathering(e, g.sess.GID, g, seat.peer.Guest)
	}
}

// MinecraftNativeConnected gives a real console precedence over a bridge.
// Do this before it can join or reuse a seat under the same principal.
func (e *Env) MinecraftNativeConnected(pid uint64) {
	if e.Name != "minecraft" || e.Match == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for gid, h := range e.Match.minecraftHosts {
		if h.peer.Host == pid {
			h.timer.Stop()
			delete(e.Match.minecraftHosts, gid)
		}
	}
	for _, g := range e.Match.all() {
		if seat := g.minecraft; seat != nil && seat.peer.Guest == pid {
			leaveGathering(e, g.sess.GID, g, pid)
		}
	}
}

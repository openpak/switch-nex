package protocols

import (
	"encoding/hex"
	"errors"
)

// MinecraftWorld contains only the host and game metadata needed for discovery.
// ApplicationBuffer is opaque, client-supplied data, never an access decision.
type MinecraftWorld struct {
	Gathering  uint32 `json:"gathering"`
	HostPID    uint64 `json:"-"`
	Players    int    `json:"players"`
	Max        uint16 `json:"max_participants"`
	Open       bool   `json:"open"`
	Policy     uint32 `json:"policy"`
	Restricted bool   `json:"restricted"`
	BridgeOnly bool   `json:"bridge_only,omitempty"`
	Version    string `json:"title_version"`
	Buffer     string `json:"application_buffer"`
}

func (e *Env) MinecraftWorlds() []MinecraftWorld {
	e.mu.Lock()
	defer e.mu.Unlock()
	var worlds []MinecraftWorld
	if e.Name != "minecraft" || e.Match == nil {
		return nil
	}
	for _, g := range e.Match.all() {
		s := g.sess
		if !g.participants[s.HostPID] || s.HostPID == 0 {
			continue
		}
		n := 0
		for _, in := range g.participants {
			if in {
				n++
			}
		}
		worlds = append(worlds, MinecraftWorld{
			Gathering: s.GID, HostPID: s.HostPID,
			Players: n, Max: s.MaxParticipants, Open: e.Match.isOpen(g),
			Policy:     s.ParticipationPolicy,
			Restricted: g.minecraftRestricted(),
			BridgeOnly: g.pair != nil,
			Version:    g.version, Buffer: hex.EncodeToString(s.ApplicationBuffer),
		})
	}
	return worlds
}

// minecraftPair is fixed before the listener starts. A room inherits the
// restriction from its authenticated creator, independent of session updates,
// native friend visibility, and the lifetime of a particular bridge seat.
type minecraftPair struct {
	host, guest uint64
}

// SetMinecraftPair confines one Switch host to a single bridged guest.
// Call during startup, before accepting connections.
func (e *Env) SetMinecraftPair(host, guest uint64) error {
	if e.Name != "minecraft" || e.Match == nil || host == 0 || guest == 0 || host == guest {
		return errors.New("invalid Minecraft pair")
	}
	m := e.Match
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.byGID) != 0 || m.pair != nil {
		return errors.New("configure Minecraft pair before serving")
	}
	m.pair = &minecraftPair{host, guest}
	return nil
}

// Native callers can only see the isolated world on the hosting console.
// The verified guest uses AdmitMinecraftPeer, never a native join.
func (g *gathering) nativeVisible(pid uint64) bool {
	return g.pair == nil || g.pair.host == pid
}

func (m *MatchmakingStore) nativeRoom(gid uint32, pid uint64) (*gathering, bool) {
	g, ok := m.get(gid)
	if !ok || !g.nativeVisible(pid) {
		return nil, false
	}
	return g, true
}

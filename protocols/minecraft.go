package protocols

import "encoding/hex"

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
			Restricted: s.CodeWord != "" || s.UserPasswordEnabled || s.SystemPasswordEnabled || s.UserPassword != "" || g.systemPassword != "",
			Version:    g.version, Buffer: hex.EncodeToString(s.ApplicationBuffer),
		})
	}
	return worlds
}

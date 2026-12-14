package protocols

import (
	"log"
	"time"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
)

// picoRoom is called under the secure dispatch lock. Check the live roster
// as well as the advertised count, including between browse and join.
func (e *Env) picoRoom(g *gathering, pid uint64) (*prudplite.Connection, string) {
	s := g.sess
	switch {
	case !s.OpenParticipation:
		return nil, "closed"
	case !e.versionFits(g, pid):
		return nil, "version"
	case !g.participants[s.HostPID]:
		return nil, "missing-host"
	case len(g.participants) >= int(s.MaxParticipants) || s.ParticipationCount >= uint32(s.MaxParticipants):
		return nil, "full"
	}
	host, ok := e.push.connection(s.HostPID)
	if !ok {
		return nil, "offline-host"
	}
	return host, ""
}

// PICO PARK sends the seven-digit lobby ID as a codeword. An empty
// codeword is a public search and must not enumerate private rooms.
func (e *Env) picoBrowse(c *prudplite.Connection, code string) []byte {
	var sessions []*Session
	skipped := make(map[string]int)
	for _, g := range e.Match.all() {
		s := g.sess
		if s.CodeWord != code {
			continue
		}
		host, reason := e.picoRoom(g, c.PID)
		if reason != "" {
			skipped[reason]++
			continue
		}
		sessions = append(sessions, s)
		if code != "" {
			// Compare retries without logging the lobby ID, addresses, session
			// keys, names, raw attributes or application data.
			log.Printf("[pico-park] matchmake: private result pid=%s gid=%d age=%s mode=%d attrs=%s app=%dB players=%d/%d roster=%d hostStations=%d hostNAT=%s",
				redact.Tag(c.PID), s.GID, time.Since(g.created).Round(time.Second), s.GameMode,
				redact.Tag(s.Attributes), len(s.ApplicationBuffer), s.ParticipationCount,
				s.MaxParticipants, len(g.participants), len(host.Stations()), e.nat.get(s.HostPID))
		}
	}
	body := sessionList(sessions)
	log.Printf("[pico-park] matchmake: browse code=%v -> %d session(s) pid=%s version=%s stations=%d nat=%s bytes=%d skipped=%v",
		code != "", len(sessions), redact.Tag(c.PID), e.AppVersion(c.PID), len(c.Stations()), e.nat.get(c.PID), len(body), skipped)
	return body
}

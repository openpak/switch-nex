// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"log"
	"sort"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
)

// smashBrowse serves MatchmakeExtension 0x6D/0x34
// (BrowseMatchmakeSessionNoHolderNoResultRange) for Super Smash Bros. Ultimate
// Battle Arena discovery (openpak/prds#720).
//
// Quickplay sessions are created via AutoMatchmakeWithParamPostpone (0x6D/0x28,
// g.auto == true) while Battle Arenas are created via CreateMatchmakeSessionWithParam
// (0x6D/0x26, g.auto == false). Filtering out g.auto keeps Quickplay lobbies out
// of the Battle Arena browser, alongside standard NEX criteria checks.
func (e *Env) smashBrowse(c *prudplite.Connection, criteria browseCriteria, valid bool) []byte {
	var sessions []*Session
	skipped := map[string]int{}
	rooms := e.Match.all()
	sort.Slice(rooms, func(i, j int) bool { return rooms[i].sess.GID < rooms[j].sess.GID })
	for _, g := range rooms {
		s := g.sess
		if g.auto {
			skipped["quickplay"]++
			continue
		}
		if !e.Match.isOpen(g) {
			skipped["closed"]++
			continue
		}
		if !e.versionFits(g, c.PID) {
			skipped["version"]++
			continue
		}
		if !g.participants[s.HostPID] {
			skipped["missing-host"]++
			continue
		}
		if e.push.bound() {
			if _, online := e.push.connection(s.HostPID); !online {
				skipped["offline-host"]++
				continue
			}
		}
		if valid {
			if criteria.CodeWord != "" && s.CodeWord != criteria.CodeWord {
				skipped["codeword"]++
				continue
			}
			if criteria.GameMode != "" && !numberMatch(criteria.GameMode, uint64(s.GameMode)) {
				skipped["mode"]++
				continue
			}
			if criteria.MatchmakeSystemType != "" && !numberMatch(criteria.MatchmakeSystemType, uint64(s.MatchmakeSystemType)) {
				skipped["system"]++
				continue
			}
			if criteria.VacantOnly && s.MaxParticipants > 0 {
				need := int(criteria.VacantParticipants)
				if need < 1 {
					need = 1
				}
				if len(g.participants)+need > int(s.MaxParticipants) || s.ParticipationCount+uint32(need) > uint32(s.MaxParticipants) {
					skipped["full"]++
					continue
				}
			}
			if criteria.ExcludeUserPassword && (s.UserPasswordEnabled || s.UserPassword != "") {
				skipped["user-pw"]++
				continue
			}
			if criteria.ExcludeSystemPassword && s.SystemPasswordEnabled {
				skipped["sys-pw"]++
				continue
			}
		}
		clone := *s
		clone.UserPassword = ""
		sessions = append(sessions, &clone)
	}
	log.Printf("[super-smash-bros-ultimate] matchmake: browse pid=%s mode=%q sys=%q -> %d session(s) skipped=%v",
		redact.Tag(c.PID), criteria.GameMode, criteria.MatchmakeSystemType, len(sessions), skipped)
	return sessionList(sessions)
}

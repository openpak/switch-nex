// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"log"
	"sort"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
)

// Risk of Rain Returns v1.0.3 (0100D1801A0F4000, GameMaker YYC, NEX 4.6)
// SetMatchmakeSystemType (main.nso 0x1824b08):
//   - systemType 1 (Global / Public)  -> ParticipationPolicy 95 (0x5F)
//   - systemType 2 (Friends Only)     -> ParticipationPolicy 98 (0x62)
//   - systemType 3                    -> ParticipationPolicy 98 (0x62)
//   - other                           -> ParticipationPolicy 96 (0x60)
const (
	rorrSystemGlobal  uint32 = 1
	rorrSystemFriends uint32 = 2

	rorrPolicyGlobal  uint32 = 95
	rorrPolicyPrivate uint32 = 96
	rorrPolicyFriends uint32 = 98
)

// RoRRIsFriendsLobby reports whether a Risk of Rain Returns session is
// restricted to friends (SetMatchmakeSystemType(2) / ParticipationPolicy 98).
func RoRRIsFriendsLobby(s *Session) bool {
	return s != nil && (s.MatchmakeSystemType == rorrSystemFriends || s.ParticipationPolicy == rorrPolicyFriends)
}

// RoRRIsPrivateLobby reports whether a Risk of Rain Returns session uses the
// private participation policy (96).
func RoRRIsPrivateLobby(s *Session) bool {
	return s != nil && s.ParticipationPolicy == rorrPolicyPrivate
}

// rorrCanAccess checks whether caller is permitted to see or join g.
// Public rooms are open to everyone; Friends-Only rooms are restricted to the
// owner, current participants, and mutual/recorded friends; Private rooms are
// restricted to the owner and current participants.
func rorrCanAccess(e *Env, g *gathering, caller uint64) bool {
	if g == nil || g.sess == nil {
		return false
	}
	if caller == g.sess.OwnerPID || g.participants[caller] {
		return true
	}
	if RoRRIsPrivateLobby(g.sess) {
		return false
	}
	if RoRRIsFriendsLobby(g.sess) {
		return e.IsFriend(caller, g.sess.OwnerPID)
	}
	return true
}

// rorrBrowse serves MatchmakeExtension 0x6D/0x34
// (BrowseMatchmakeSessionNoHolderNoResultRange) for Risk of Rain Returns.
//
// The GameMaker SwitchNEX wrapper populates MatchmakeSessionSearchCriteria with
// GameMode (separating Quickplay from Custom Lobbies), MatchmakeSystemType
// (1 = Public Lobbies, 2 = Friends' Lobbies), VacantOnly = true,
// VacantParticipants = 1, and ExcludeLocked = true.
func (e *Env) rorrBrowse(c *prudplite.Connection, criteria browseCriteria, valid bool) []byte {
	var sessions []*Session
	skipped := map[string]int{}
	rooms := e.Match.all()
	sort.Slice(rooms, func(i, j int) bool { return rooms[i].sess.GID < rooms[j].sess.GID })
	for _, g := range rooms {
		s := g.sess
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
		if !rorrCanAccess(e, g, c.PID) {
			skipped["access"]++
			continue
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
	log.Printf("[risk-of-rain-returns] matchmake: browse pid=%s mode=%q sys=%q -> %d session(s) skipped=%v",
		redact.Tag(c.PID), criteria.GameMode, criteria.MatchmakeSystemType, len(sessions), skipped)
	return sessionList(sessions)
}

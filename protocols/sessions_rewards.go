package protocols

// Online sessions for rewards: a player counts once they have shared a gathering with at least
// one other player for SessionMin of unbroken time. The title's own matchmaking store is the
// source, so it proves presence in an online lobby, not a finished match. One event per
// (gathering, player); the gathering id plus its creation time is the event id and the distinct
// key, because gathering ids restart with the process.

import (
	"context"
	"fmt"
	"os"
	"time"

	emit "github.com/openpak/rewards-emit"
)

// SessionMin is how long two players must share a gathering before it counts.
func SessionMin() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("REWARDS_SESSION_MIN")); err == nil && d > 0 {
		return d
	}
	return 3 * time.Minute
}

// sessionRooms copies each gathering's participants under the title's lock. The room id is the
// gathering id plus its creation time: gathering ids restart with the process.
func (e *Env) sessionRooms() []emit.Room {
	return e.sessionRoomsFiltered(nil)
}

func (e *Env) sessionRoomsFiltered(allow func(*Session) bool) []emit.Room {
	if allow == nil {
		return e.sessionRoomsWhere(nil)
	}
	return e.sessionRoomsWhere(func(g *gathering) bool {
		return g.sess != nil && allow(g.sess)
	})
}

func (e *Env) sessionRoomsWhere(allow func(*gathering) bool) []emit.Room {
	e.mu.Lock()
	defer e.mu.Unlock()
	var rooms []emit.Room
	if e.Match == nil {
		return rooms
	}
	for _, g := range e.Match.all() {
		if allow != nil && !allow(g) {
			continue
		}
		r := emit.Room{ID: fmt.Sprintf("%d-%d", g.sess.GID, g.created.Unix())}
		for pid := range g.participants {
			r.Players = append(r.Players, emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", pid)})
		}
		rooms = append(rooms, r)
	}
	return rooms
}

// FairPlayRooms takes a snapshot before doing any external I/O.
func (e *Env) FairPlayRooms() []emit.Room {
	rooms := e.sessionRooms()
	seen := map[*Env]bool{}
	for _, group := range e.playGroups {
		if !seen[group] {
			rooms = append(rooms, group.sessionRooms()...)
			seen[group] = true
		}
	}
	return rooms
}

// WatchSessions reports this title's online sessions to rewards under metric (for example
// "kart_sessions.mk8dx"). The session clock is kept in the rewards-emit database when one is
// configured, so a restart loses no half-served session. It returns a stop function; with
// rewards unconfigured it does nothing.
func (e *Env) WatchSessions(metric string, min, every time.Duration) (stop func()) {
	return e.WatchSessionsFiltered(metric, min, every, nil)
}

// WatchSessionsFiltered reports online sessions matching allow to rewards under metric.
func (e *Env) WatchSessionsFiltered(metric string, min, every time.Duration, allow func(*Session) bool) (stop func()) {
	if allow == nil {
		return e.WatchSessionsWhere(metric, min, every, nil)
	}
	return e.WatchSessionsWhere(metric, min, every, func(g *gathering) bool {
		return g.sess != nil && allow(g.sess)
	})
}

// WatchSessionsWhere reports online sessions matching the gathering predicate to rewards under metric.
func (e *Env) WatchSessionsWhere(metric string, min, every time.Duration, allow func(*gathering) bool) (stop func()) {
	if !e.Rewards.Enabled() {
		return func() {}
	}
	s := emit.NewSessions(e.Rewards, metric, min)
	e.Rewards.PersistSessions("sessions/"+metric, s)
	ctx, cancel := context.WithCancel(context.Background())
	s.Watch(ctx, every, func() []emit.Room { return e.sessionRoomsWhere(allow) })
	return cancel
}

// ARMS v5.5.1 GameMode classification (binary-verified in arms.elf 0x1a3d54..0x1a3d9c):
//   - Party Match: 1, 101, 1001, 1101
//   - Party Crash: 11, 111, 1011, 1111
//   - Ranked Match: 2
//   - Friends: 3
func ArmsIsPartyMatch(gameMode uint32) bool {
	return gameMode == 1 || gameMode == 101 || gameMode == 1001 || gameMode == 1101
}

func ArmsIsRankedMatch(gameMode uint32) bool {
	return gameMode == 2
}

func ArmsIsFriendLobby(gameMode uint32) bool {
	return gameMode == 3
}

// WatchArmsModeSessions reports mode-scoped ARMS online sessions to Rewards:
// arms_party_sessions, arms_ranked_sessions, and arms_friend_sessions.
func (e *Env) WatchArmsModeSessions(min, every time.Duration) (stop func()) {
	stops := []func(){
		e.WatchSessionsFiltered("arms_party_sessions", min, every, func(s *Session) bool { return ArmsIsPartyMatch(s.GameMode) }),
		e.WatchSessionsFiltered("arms_ranked_sessions", min, every, func(s *Session) bool { return ArmsIsRankedMatch(s.GameMode) }),
		e.WatchSessionsFiltered("arms_friend_sessions", min, every, func(s *Session) bool { return ArmsIsFriendLobby(s.GameMode) }),
	}
	return func() {
		for _, fn := range stops {
			fn()
		}
	}
}

// WatchRoRRModeSessions reports Risk of Rain Returns mode and squad sessions
// to Rewards: rorr_quickplay_sessions (auto-matched Quickplay rooms),
// rorr_friends_sessions (Friends-Only lobbies), and rorr_squad_sessions
// (full 4-survivor online squads).
func (e *Env) WatchRoRRModeSessions(min, every time.Duration) (stop func()) {
	stops := []func(){
		e.WatchSessionsWhere("rorr_quickplay_sessions", min, every, func(g *gathering) bool {
			return g.auto
		}),
		e.WatchSessionsWhere("rorr_friends_sessions", min, every, func(g *gathering) bool {
			return RoRRIsFriendsLobby(g.sess)
		}),
		e.WatchSessionsWhere("rorr_squad_sessions", min, every, func(g *gathering) bool {
			return len(g.participants) >= 4
		}),
	}
	return func() {
		for _, fn := range stops {
			fn()
		}
	}
}

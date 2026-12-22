// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func smashSuccessBody(t *testing.T, resp []byte) []byte {
	t.Helper()
	msg, err := rmc.Decode(resp)
	if err != nil {
		t.Fatalf("decode RMC reply: %v", err)
	}
	if !msg.IsSuccess {
		t.Fatalf("RMC reply error: %#x", msg.ErrorCode)
	}
	return msg.Body
}

func smashEnv() *Env {
	e := NewEnv("super-smash-bros-ultimate", "10.0.0.1", 22350)
	e.Match = NewMatchmakingStore()
	e.FinalizeCreateSession = true
	e.JoinEchoSession = true
	e.JoinRecapParticipate = true
	e.MatchModeAttribute = true
	e.FindByParticipant = true
	return e
}

func smashCreateArena(t *testing.T, e *Env, hostPID uint64, sess *Session) uint32 {
	t.Helper()
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		sess.write(w)
	})
	resp := Dispatch(e, conn(hostPID), request(ProtoMatchmakeExt, 0x26, w.Bytes()))
	r := rmc.NewReader(smashSuccessBody(t, resp))
	created, err := readSession(r)
	if err != nil {
		t.Fatalf("read created arena: %v", err)
	}
	return created.GID
}

func smashBrowseCriteriaBody(gameMode, sysType string, vacantOnly, excludeUserPw, excludeSysPw bool, codeWord string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.List(6)
		for range 6 {
			w.String("")
		}
		w.String(gameMode)
		w.String("") // min
		w.String("") // max
		w.String(sysType)
		w.Bool(vacantOnly)
		w.Bool(false) // excludeLocked
		w.Bool(false) // excludeNonHostPID
		w.U32(0)      // selectionMethod
		w.U16(1)      // vacantParticipants
		writeStringVariantMap(w, nil)
		w.Bool(excludeUserPw)
		w.Bool(excludeSysPw)
		w.U32(0) // referGID
		w.String(codeWord)
	})
	return w.Bytes()
}

func smashDecodeSessionList(t *testing.T, resp []byte) []*Session {
	t.Helper()
	r := rmc.NewReader(smashSuccessBody(t, resp))
	n, err := r.ListHeader()
	if err != nil {
		t.Fatalf("list header: %v", err)
	}
	out := make([]*Session, 0, n)
	for range n {
		s, err := readSession(r)
		if err != nil {
			t.Fatalf("read session: %v", err)
		}
		out = append(out, s)
	}
	return out
}

// TestSmashQuickplayNeverJoinsBattleArena verifies that Quickplay (0x6D/0x28)
// cannot auto-join an active Battle Arena (0x6D/0x26), even if both are open
// and carry the same GameMode/Attributes, while two Quickplay searchers still
// match together cleanly (openpak/prds#720).
func TestSmashQuickplayNeverJoinsBattleArena(t *testing.T) {
	e := smashEnv()

	arenaGID := smashCreateArena(t, e, 100, &Session{
		MaxParticipants:   6,
		OpenParticipation: true,
		GameMode:          1,
		Attributes:        []uint32{1, 0, 0, 0, 0, 0},
	})
	// Mint an Arena ID (0x6D/0x37) just as SSBU does after CreateMatchmakeSessionWithParam.
	_ = Dispatch(e, conn(100), request(ProtoMatchmakeExt, 0x37, nil))

	qpCrit := []*searchCriteria{{GameMode: "1", Attribs: []string{"1", "0", "0", "", "", ""}}}
	autoMatchmake(e, conn(200), request(ProtoMatchmakeExt, 0x28, nil), &Session{
		MaxParticipants:   4,
		OpenParticipation: true,
		GameMode:          1,
		Attributes:        []uint32{1, 0, 0, 0, 0, 0},
	}, qpCrit)

	qpSessions := e.Match.sessionsOf(200)
	if len(qpSessions) != 1 {
		t.Fatalf("quickplay searcher 200 in %d sessions, want 1", len(qpSessions))
	}
	if qpSessions[0].GID == arenaGID {
		t.Fatalf("quickplay searcher auto-joined Battle Arena gid=%d", arenaGID)
	}
	if g, _ := e.Match.get(arenaGID); len(g.participants) != 1 || !g.participants[100] {
		t.Fatalf("Battle Arena participants polluted: %v", g.participants)
	}

	// A second Quickplay searcher must match with player 200, not the Arena.
	autoMatchmake(e, conn(201), request(ProtoMatchmakeExt, 0x28, nil), &Session{
		MaxParticipants:   4,
		OpenParticipation: true,
		GameMode:          1,
		Attributes:        []uint32{1, 0, 0, 0, 0, 0},
	}, qpCrit)
	qp2 := e.Match.sessionsOf(201)
	if len(qp2) != 1 || qp2[0].GID != qpSessions[0].GID {
		t.Fatalf("quickplay searcher 201 joined %v, want gid=%d", qp2, qpSessions[0].GID)
	}
}

// TestSmashBrowseFiltersQuickplayAndCriteria verifies that Battle Arena browse
// (0x6D/0x34) returns only open Battle Arenas (never Quickplay rooms), respects
// password/vacancy criteria, and scrubs UserPassword (openpak/prds#720).
func TestSmashBrowseFiltersQuickplayAndCriteria(t *testing.T) {
	e := smashEnv()

	publicArena := smashCreateArena(t, e, 100, &Session{
		MaxParticipants:   6,
		OpenParticipation: true,
		GameMode:          2,
	})
	pwArena := smashCreateArena(t, e, 101, &Session{
		MaxParticipants:     4,
		OpenParticipation:   true,
		GameMode:            2,
		UserPassword:        "1234",
		UserPasswordEnabled: true,
	})
	fullArena := smashCreateArena(t, e, 102, &Session{
		MaxParticipants:   1,
		OpenParticipation: true,
		GameMode:          2,
	})
	// Quickplay session (auto=true) must never appear in Battle Arena browse.
	autoMatchmake(e, conn(200), request(ProtoMatchmakeExt, 0x28, nil), &Session{
		MaxParticipants:   4,
		OpenParticipation: true,
		GameMode:          1,
		Attributes:        []uint32{1, 0, 0, 0, 0, 0},
	}, []*searchCriteria{{GameMode: "1", Attribs: []string{"1"}}})

	// Browse open, vacant, non-password Battle Arenas.
	resp := Dispatch(e, conn(300), request(ProtoMatchmakeExt, 0x34, smashBrowseCriteriaBody("", "", true, true, false, "")))
	got := smashDecodeSessionList(t, resp)
	if len(got) != 1 || got[0].GID != publicArena {
		t.Fatalf("browse vacant non-pw = %d sessions (want only publicArena %d), fullArena=%d pwArena=%d", len(got), publicArena, fullArena, pwArena)
	}

	// Including password arenas returns both publicArena and pwArena, with UserPassword scrubbed.
	respAll := Dispatch(e, conn(300), request(ProtoMatchmakeExt, 0x34, smashBrowseCriteriaBody("", "", true, false, false, "")))
	gotAll := smashDecodeSessionList(t, respAll)
	if len(gotAll) != 2 {
		t.Fatalf("browse vacant all = %d sessions, want 2", len(gotAll))
	}
	for _, s := range gotAll {
		if s.GID == pwArena && s.UserPassword != "" {
			t.Fatalf("pwArena UserPassword leaked in browse: %q", s.UserPassword)
		}
	}
}

// TestSmashFriendsArenasExcludeQuickplay verifies that 0x6D/0x33
// (FindMatchmakeSessionByParticipant) returns friends' Battle Arenas while
// excluding friends' Quickplay sessions (openpak/prds#720).
func TestSmashFriendsArenasExcludeQuickplay(t *testing.T) {
	e := smashEnv()
	arenaGID := smashCreateArena(t, e, 100, &Session{
		MaxParticipants:   6,
		OpenParticipation: true,
		GameMode:          2,
	})
	autoMatchmake(e, conn(200), request(ProtoMatchmakeExt, 0x28, nil), &Session{
		MaxParticipants:   4,
		OpenParticipation: true,
		GameMode:          1,
		Attributes:        []uint32{1},
	}, []*searchCriteria{{GameMode: "1", Attribs: []string{"1"}}})

	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.List(2)
		w.U64(100)
		w.U64(200)
	})
	resp := Dispatch(e, conn(300), request(ProtoMatchmakeExt, 0x33, w.Bytes()))
	r := rmc.NewReader(smashSuccessBody(t, resp))
	n, err := r.ListHeader()
	if err != nil {
		t.Fatalf("list header: %v", err)
	}
	if n != 1 {
		t.Fatalf("FindByParticipant returned %d sessions, want 1 (Battle Arena only)", n)
	}
	_, item, err := r.Struct()
	if err != nil {
		t.Fatalf("struct: %v", err)
	}
	pid, err := item.U64()
	if err != nil {
		t.Fatalf("pid: %v", err)
	}
	s, err := readSession(item)
	if err != nil {
		t.Fatalf("session: %v", err)
	}
	if pid != 100 || s.GID != arenaGID {
		t.Fatalf("got (pid=%d, gid=%d), want (100, %d)", pid, s.GID, arenaGID)
	}
}

// TestSmashExplicitRejoinResendsRecapAndPreJoinCount verifies that when a
// participant retries 0x6D/0x27 JoinMatchmakeSessionWithParam while still
// seated (e.g. after a failed NAT punch without EndParticipation), the server
// still pushes 3001 recap notifications and echoes the pre-join count without
// double-counting the seat (openpak/prds#720).
func TestSmashExplicitRejoinResendsRecapAndPreJoinCount(t *testing.T) {
	e := smashEnv()
	gid := smashCreateArena(t, e, 100, &Session{
		MaxParticipants:   6,
		OpenParticipation: true,
		GameMode:          2,
	})

	joinReq := func() []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(gid)
		})
		return w.Bytes()
	}

	// First join by guest 200.
	resp1 := Dispatch(e, conn(200), request(ProtoMatchmakeExt, 0x27, joinReq()))
	s1, err := readSession(rmc.NewReader(smashSuccessBody(t, resp1)))
	if err != nil {
		t.Fatalf("read first join echo: %v", err)
	}
	if s1.ParticipationCount != 1 {
		t.Fatalf("first join echo ParticipationCount=%d, want 1", s1.ParticipationCount)
	}

	// Record notifications during an explicit re-join without EndParticipation.
	var notifies []notificationEvent
	e.sent = func(pid uint64, ev notificationEvent) {
		if pid == 200 && ev.Type == NotifyParticipate {
			notifies = append(notifies, ev)
		}
	}
	resp2 := Dispatch(e, conn(200), request(ProtoMatchmakeExt, 0x27, joinReq()))
	s2, err := readSession(rmc.NewReader(smashSuccessBody(t, resp2)))
	if err != nil {
		t.Fatalf("read rejoin echo: %v", err)
	}
	if s2.ParticipationCount != 1 {
		t.Fatalf("rejoin echo ParticipationCount=%d, want 1 (pre-join)", s2.ParticipationCount)
	}
	if g, _ := e.Match.get(gid); g.sess.ParticipationCount != 2 {
		t.Fatalf("stored ParticipationCount=%d after rejoin, want 2 (no double increment)", g.sess.ParticipationCount)
	}
	if len(notifies) != 2 {
		t.Fatalf("rejoin sent %d Participate notifications to joiner, want 2 (self + host recap)", len(notifies))
	}
}

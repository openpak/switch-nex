// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"testing"
	"time"

	"github.com/openpak/switch-nex/rmc"
)

func rorrBrowseCriteriaBody(gameMode, systemType string, vacantOnly bool) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.EmptyList()          // Attributes
		w.String(gameMode)     // GameMode
		w.String("")           // MinParticipants
		w.String("")           // MaxParticipants
		w.String(systemType)   // MatchmakeSystemType
		w.Bool(vacantOnly)     // VacantOnly
		w.Bool(true)           // ExcludeLocked
		w.Bool(false)          // ExcludeNonHostPID
		w.U32(0)               // SelectionMethod
		w.U16(1)               // VacantParticipants
		writeStringVariantMap(w, nil)
		w.Bool(false)          // ExcludeUserPassword
		w.Bool(false)          // ExcludeSystemPassword
		w.U32(0)               // ReferGID
		w.String("")           // CodeWord
	})
	return w.Bytes()
}

func rorrAutoMatchmakeBody(gameMode, systemType, policy uint32, critMode, critSys string) []byte {
	w := rmc.NewWriter()
	s := &Session{
		MaxParticipants:     4,
		GameMode:            gameMode,
		MatchmakeSystemType: systemType,
		ParticipationPolicy: policy,
		OpenParticipation:   false, // RoRR opens participation itself after NAT setup
	}
	w.StructOf(0, func(w *rmc.Writer) {
		w.Raw(s.bytes())
	})
	w.EmptyList() // additional participants
	w.U32(0)      // check gid
	w.U32(0)      // option
	w.String("")  // join message
	w.U16(1)      // participation count
	w.List(1)
	w.StructOf(0, func(w *rmc.Writer) {
		w.EmptyList() // Attributes
		w.String(critMode)
		w.String("")      // MinParticipants
		w.String("")      // MaxParticipants
		w.String(critSys) // MatchmakeSystemType
	})
	return w.Bytes()
}

func rorrCreateParamBody(gameMode, systemType, policy uint32, maxP uint16, desc string) []byte {
	s := &Session{
		MaxParticipants:     maxP,
		GameMode:            gameMode,
		MatchmakeSystemType: systemType,
		ParticipationPolicy: policy,
		Description:         desc,
		OpenParticipation:   false,
	}
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		s.write(w)
	})
	return w.Bytes()
}

func rorrUpdateDescBody(gid uint32, desc string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(gid)
		w.U32(0x0400) // Description flag
		w.EmptyList() // Attributes
		w.Bool(false) // OpenParticipation
		w.Buffer(nil) // ApplicationBuffer
		w.U8(0)       // ProgressScore
		writeStringVariantMap(w, nil)
		w.U64(0)      // StartedTime
		w.String("")  // UserPassword
		w.U32(0)      // GameMode
		w.String(desc)
		w.U16(0)      // MinParticipants
		w.U16(0)      // MaxParticipants
		w.U32(0)      // MatchmakeSystemType
		w.U32(0)      // ParticipationPolicy
		w.U32(0)      // PolicyArgument
		w.String("")  // CodeWord
	})
	return w.Bytes()
}

func rorrEnv() *Env {
	env := NewEnv("risk-of-rain-returns", "127.0.0.1", 23000)
	env.StationScheme = "prudps"
	env.Match = NewMatchmakingStore()
	env.MatchModeAttribute = true
	env.FindByParticipant = true
	env.FinalizeCreateSession = true
	env.JoinEchoSession = true
	env.JoinRecapParticipate = true
	env.HoldForOpening = 4 * time.Second
	return env
}

func TestRoRRBrowseAndFriendsIsolation(t *testing.T) {
	env := rorrEnv()

	hostPublic := conn(0x1001)
	hostFriends := conn(0x1002)
	hostQuick := conn(0x1003)
	friend := conn(0x1004)
	stranger := conn(0x1005)
	env.SetFriends(hostFriends.PID, []uint64{friend.PID})
	env.SetFriends(friend.PID, []uint64{hostFriends.PID})
	env.SetFriends(stranger.PID, nil)

	// 1. Public custom lobby (GameMode=1, SystemType=1, Policy=95, max=2).
	_, bPub, cPub := decodeResponse(Dispatch(env, hostPublic, request(ProtoMatchmakeExt, 0x26, rorrCreateParamBody(1, 1, 95, 2, "Public Run"))))
	if cPub != 0 {
		t.Fatalf("create public err=%#x", cPub)
	}
	sPub, _ := readSession(rmc.NewReader(bPub))
	Dispatch(env, hostPublic, request(ProtoMatchmakeExt, 0x02, u32(sPub.GID)))

	// Update description via 0x6D/0x2C (flags=0x400).
	if _, _, code := decodeResponse(Dispatch(env, hostPublic, request(ProtoMatchmakeExt, 0x2C, rorrUpdateDescBody(sPub.GID, "Monsoon Coop")))); code != 0 {
		t.Fatalf("update description err=%#x", code)
	}

	// 2. Friends-only custom lobby (GameMode=1, SystemType=2, Policy=98, max=4).
	_, bFr, cFr := decodeResponse(Dispatch(env, hostFriends, request(ProtoMatchmakeExt, 0x26, rorrCreateParamBody(1, 2, 98, 4, "Friends Only"))))
	if cFr != 0 {
		t.Fatalf("create friends err=%#x", cFr)
	}
	sFr, _ := readSession(rmc.NewReader(bFr))
	Dispatch(env, hostFriends, request(ProtoMatchmakeExt, 0x02, u32(sFr.GID)))

	// 3. Quickplay lobby (GameMode=2, SystemType=1, Policy=95, max=4).
	_, bQp, cQp := decodeResponse(Dispatch(env, hostQuick, request(ProtoMatchmakeExt, 0x28, rorrAutoMatchmakeBody(2, 1, 95, "2", "1"))))
	if cQp != 0 {
		t.Fatalf("create quickplay err=%#x", cQp)
	}
	sQp, _ := readSession(rmc.NewReader(bQp))
	Dispatch(env, hostQuick, request(ProtoMatchmakeExt, 0x02, u32(sQp.GID)))

	// Stranger browsing Public Lobbies (GameMode=1, SystemType=1) sees ONLY Public custom lobby with updated description.
	_, body, code := decodeResponse(Dispatch(env, stranger, request(ProtoMatchmakeExt, 0x34, rorrBrowseCriteriaBody("1", "1", true))))
	if code != 0 {
		t.Fatalf("public browse err=%#x", code)
	}
	r := rmc.NewReader(body)
	n, _ := r.ListHeader()
	if n != 1 {
		t.Fatalf("public browse count=%d, want 1", n)
	}
	gotPub, err := readSession(r)
	if err != nil || gotPub.GID != sPub.GID || gotPub.Description != "Monsoon Coop" {
		t.Fatalf("public browse session=%+v err=%v", gotPub, err)
	}

	// Stranger browsing Friends' Lobbies (GameMode=1, SystemType=2) sees 0 rooms.
	_, body, code = decodeResponse(Dispatch(env, stranger, request(ProtoMatchmakeExt, 0x34, rorrBrowseCriteriaBody("1", "2", true))))
	if code != 0 {
		t.Fatalf("stranger friends browse err=%#x", code)
	}
	if n, _ := rmc.NewReader(body).ListHeader(); n != 0 {
		t.Fatalf("stranger saw %d friends-only rooms, want 0", n)
	}

	// Stranger trying to directly join Friends-Only lobby gets PermissionDenied.
	if _, _, code := decodeResponse(Dispatch(env, stranger, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(sFr.GID, "", "")))); code != rmc.ResultPermissionDenied {
		t.Fatalf("stranger join friends lobby code=%#x, want PermissionDenied", code)
	}

	// Friend browsing Friends' Lobbies (GameMode=1, SystemType=2) sees ONLY the friend's room and can join it.
	_, body, code = decodeResponse(Dispatch(env, friend, request(ProtoMatchmakeExt, 0x34, rorrBrowseCriteriaBody("1", "2", true))))
	if code != 0 {
		t.Fatalf("friend browse err=%#x", code)
	}
	r = rmc.NewReader(body)
	n, _ = r.ListHeader()
	if n != 1 {
		t.Fatalf("friend browse count=%d, want 1", n)
	}
	gotFr, _ := readSession(r)
	if gotFr.GID != sFr.GID {
		t.Fatalf("friend browse gid=%d, want %d", gotFr.GID, sFr.GID)
	}
	if ok, _, code := decodeResponse(Dispatch(env, friend, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(sFr.GID, "", "")))); !ok || code != 0 {
		t.Fatalf("friend join friends lobby failed: ok=%v code=%#x", ok, code)
	}

	// Filling the Public room (max=2) hides it when VacantOnly=true.
	if ok, _, code := decodeResponse(Dispatch(env, stranger, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(sPub.GID, "", "")))); !ok || code != 0 {
		t.Fatalf("stranger join public failed: ok=%v code=%#x", ok, code)
	}
	_, body, code = decodeResponse(Dispatch(env, conn(0x1006), request(ProtoMatchmakeExt, 0x34, rorrBrowseCriteriaBody("1", "1", true))))
	if code != 0 {
		t.Fatalf("browse after full err=%#x", code)
	}
	if n, _ := rmc.NewReader(body).ListHeader(); n != 0 {
		t.Fatalf("full room still shown when VacantOnly=true: count=%d", n)
	}

	// PublicLobbies exposes Quickplay (policy=95, g.auto=true) and keeps Custom/Friends lobbies private.
	pubLobbies := env.PublicLobbies()
	if len(pubLobbies) != 1 || pubLobbies[0].GID != sQp.GID {
		t.Fatalf("PublicLobbies=%+v, want only quickplay gid=%d", pubLobbies, sQp.GID)
	}
}

func TestRoRRQuickplayIsolationAndHoldForOpening(t *testing.T) {
	env := rorrEnv()
	env.HoldForOpening = 800 * time.Millisecond

	hostCustom := conn(0x2001)
	hostFriends := conn(0x2002)
	qp1 := conn(0x2003)
	qp2 := conn(0x2004)

	// Open Custom lobby (GameMode=1, SystemType=1) and Friends lobby (GameMode=2, SystemType=2).
	_, bC, _ := decodeResponse(Dispatch(env, hostCustom, request(ProtoMatchmakeExt, 0x26, rorrCreateParamBody(1, 1, 95, 4, "Custom"))))
	sC, _ := readSession(rmc.NewReader(bC))
	Dispatch(env, hostCustom, request(ProtoMatchmakeExt, 0x02, u32(sC.GID)))

	_, bF, _ := decodeResponse(Dispatch(env, hostFriends, request(ProtoMatchmakeExt, 0x26, rorrCreateParamBody(2, 2, 98, 4, "Friends QP"))))
	sF, _ := readSession(rmc.NewReader(bF))
	Dispatch(env, hostFriends, request(ProtoMatchmakeExt, 0x02, u32(sF.GID)))

	// Quickplay searcher 1 (GameMode=2, SystemType=1) must NOT match Custom (mode 1) or Friends (sys 2 / policy 98).
	_, b1, code1 := decodeResponse(Dispatch(env, qp1, request(ProtoMatchmakeExt, 0x28, rorrAutoMatchmakeBody(2, 1, 95, "2", "1"))))
	if code1 != 0 {
		t.Fatalf("qp1 err=%#x", code1)
	}
	s1, _ := readSession(rmc.NewReader(b1))
	if s1.GID == sC.GID || s1.GID == sF.GID {
		t.Fatalf("qp1 cross-matched into custom=%d or friends=%d (got %d)", sC.GID, sF.GID, s1.GID)
	}

	// Quickplay searcher 2 arrives while qp1's room is still closed; host opens 80ms later -> qp2 joins qp1.
	go func() {
		time.Sleep(80 * time.Millisecond)
		Dispatch(env, qp1, request(ProtoMatchmakeExt, 0x02, u32(s1.GID)))
	}()
	_, b2, code2 := decodeResponse(Dispatch(env, qp2, request(ProtoMatchmakeExt, 0x28, rorrAutoMatchmakeBody(2, 1, 95, "2", "1"))))
	if code2 != 0 {
		t.Fatalf("qp2 err=%#x", code2)
	}
	s2, _ := readSession(rmc.NewReader(b2))
	if s2.GID != s1.GID {
		t.Fatalf("qp2 did not converge into qp1 room: got %d, want %d", s2.GID, s1.GID)
	}
}

func TestRoRRModeRewardsSessions(t *testing.T) {
	sink := newSink(t)
	env := rorrEnv()
	env.Rewards = sink.c

	addRoom := func(gid uint32, auto bool, sysType, policy uint32, pids ...uint64) {
		g := &gathering{
			sess: &Session{
				GID:                 gid,
				OwnerPID:            pids[0],
				HostPID:             pids[0],
				MatchmakeSystemType: sysType,
				ParticipationPolicy: policy,
				OpenParticipation:   true,
			},
			participants: map[uint64]bool{},
			created:      time.Now(),
			auto:         auto,
		}
		for _, p := range pids {
			g.participants[p] = true
		}
		env.Match.mu.Lock()
		env.Match.byGID[gid] = g
		env.Match.mu.Unlock()
	}

	addRoom(10, true, 1, 95, 0xA1, 0xA2)                   // Quickplay (2 players)
	addRoom(20, false, 2, 98, 0xB1, 0xB2)                  // Friends-Only (2 players)
	addRoom(30, false, 1, 95, 0xC1, 0xC2, 0xC3, 0xC4)      // 4-player Public squad

	stop := env.WatchRoRRModeSessions(50*time.Millisecond, 15*time.Millisecond)
	time.Sleep(250 * time.Millisecond)
	stop()

	got := map[string]int{}
	for _, ev := range sink.events() {
		m, _ := ev["metric"].(string)
		got[m]++
	}
	if got["rorr_quickplay_sessions"] != 2 {
		t.Fatalf("rorr_quickplay_sessions=%d, want 2 (all=%v)", got["rorr_quickplay_sessions"], got)
	}
	if got["rorr_friends_sessions"] != 2 {
		t.Fatalf("rorr_friends_sessions=%d, want 2 (all=%v)", got["rorr_friends_sessions"], got)
	}
	if got["rorr_squad_sessions"] != 4 {
		t.Fatalf("rorr_squad_sessions=%d, want 4 (all=%v)", got["rorr_squad_sessions"], got)
	}
}

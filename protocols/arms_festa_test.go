// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"context"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/scorestore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestArmsPartyCrashIntegerSettingsAndDataStore(t *testing.T) {
	sink := newSink(t)
	st := scorestore.NewMemory()
	env := NewEnv("arms", "127.0.0.1", 22140)
	env.Ranking = true
	env.DataStore = DSStub
	env.Scores = st
	env.Rewards = sink.c
	env.IntegerSettings = env.ArmsIntegerSettings

	// Empty when nothing scheduled.
	if m, code := env.IntegerSettings(2); code != 0 || len(m) != 0 {
		t.Fatalf("empty IntegerSettings(2) = %v code=%#x", m, code)
	}

	// Schedule live Party Crash.
	start := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Minute)
	if _, err := env.UpsertArmsFesta(ArmsFestaDef{
		ID:              17,
		Title:           "Spring vs Ribbon",
		Start:           start,
		DurationMinutes: 120,
		ThemeID:         3,
		Seed:            42,
		FighterA:        0,
		FighterB:        1,
		FighterAName:    "Spring Man",
		FighterBName:    "Ribbon Girl",
		BonusSalt:       99,
	}); err != nil {
		t.Fatal(err)
	}

	// Utility::GetIntegerSettings(2) returns keys 0..9 + 1070 in exact format.
	req := rmc.NewWriter()
	req.U32(2)
	_, body, code := decodeResponse(Dispatch(env, conn(55), request(ProtoUtility, 0x07, req.Bytes())))
	if code != 0 {
		t.Fatalf("GetIntegerSettings(2) err=%#x", code)
	}
	r := rmc.NewReader(body)
	n, err := r.U32()
	if err != nil || n != 11 {
		t.Fatalf("settings len=%d err=%v", n, err)
	}
	gotSettings := map[uint16]uint32{}
	var prev uint16
	for i := range int(n) {
		k, _ := r.U16()
		v, _ := r.U32()
		if i > 0 && k <= prev {
			t.Fatalf("settings not ascending: %d after %d", k, prev)
		}
		prev = k
		gotSettings[k] = v
	}
	wantCode := uint32((start.Year()-2000)*100_000_000 + int(start.Month())*1_000_000 + start.Day()*10_000 + start.Hour()*100 + start.Minute())
	if gotSettings[0] != 17 || gotSettings[1] != wantCode || gotSettings[2] != 120 || gotSettings[5] != 0 || gotSettings[6] != 1 || gotSettings[7] != 1 || gotSettings[1070] != 99 {
		t.Fatalf("unexpected settings map: %v (want start=%d)", gotSettings, wantCode)
	}

	// Submit Party Crash score via RateObjectWithPosting (0x73/0x2B).
	rw := rmc.NewWriter()
	rw.StructOf(0, func(w *rmc.Writer) { w.U64(900017); w.U8(1) }) // team B (slot 1)
	rw.StructOf(0, func(w *rmc.Writer) { w.U32(800) })           // 800 pts -> clamped to 500 for rewards
	rw.Raw(preparePostGhost("FestaScore", 1, 0, 0xFFFF))
	rw.Bool(true)
	_, rBody, rCode := decodeResponse(Dispatch(env, &prudplite.Connection{PID: 0x1234}, request(ProtoDataStore, 0x2B, rw.Bytes())))
	if rCode != 0 {
		t.Fatalf("RateObjectWithPosting err=%#x", rCode)
	}
	_, ri, _ := rmc.NewReader(rBody).Struct()
	total, _ := ri.I64()
	cnt, _ := ri.U32()
	if total != 800 || cnt != 1 {
		t.Fatalf("rating total=%d count=%d, want 800/1", total, cnt)
	}

	// GetRatings (0x73/0x11) returns slots 0..2.
	gr := rmc.NewWriter()
	gr.List(1)
	gr.U64(900017)
	gr.U64(0)
	_, gBody, gCode := decodeResponse(Dispatch(env, conn(55), request(ProtoDataStore, 0x11, gr.Bytes())))
	if gCode != 0 {
		t.Fatalf("GetRatings err=%#x", gCode)
	}
	if ln, _ := rmc.NewReader(gBody).ListHeader(); ln != 1 {
		t.Fatalf("GetRatings list=%d", ln)
	}

	// Rewards events emitted with clamped delta.
	evs := sink.events()
	if len(evs) != 2 {
		t.Fatalf("rewards events len=%d: %v", len(evs), evs)
	}
	if evs[0]["metric"] != "arms_party_crash_joined" || evs[1]["metric"] != "arms_party_crash_points" || int(evs[1]["delta"].(float64)) != 500 {
		t.Fatalf("unexpected rewards: %v", evs)
	}

	// Account erasure drops per-player record while keeping slot totals.
	erased, err := st.ErasePIDs(context.Background(), []uint64{0x1234})
	if err != nil || erased == 0 {
		t.Fatalf("ErasePIDs rows=%d err=%v", erased, err)
	}
	env.ForgetPIDs([]uint64{0x1234})
	if ps := env.ArmsFestaParticipants(17); len(ps) != 0 {
		t.Fatalf("participants remain after ForgetPIDs: %v", ps)
	}
	views := env.ArmsFestaViews()
	if len(views) != 1 || views[0].SlotTotals[1].Total != 800 {
		t.Fatalf("anonymous slot tally lost: %+v", views)
	}
}

func armsAutoMatchmakeBody(gameMode uint32, criteriaGameMode string, attribs []string) []byte {
	w := rmc.NewWriter()
	s := &Session{
		GID:             0,
		OwnerPID:        0,
		MaxParticipants: 8,
		GameMode:        gameMode,
		Attributes:        []uint32{0, 0, 0, 0, 191872030, 0},
		OpenParticipation: true,
	}
	// AutoMatchmakeParam{session, additionalParticipants, checkGID, option, joinMsg, partCount, criteria}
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
		w.List(len(attribs))
		for _, a := range attribs {
			w.String(a)
		}
		w.String(criteriaGameMode)
	})
	return w.Bytes()
}

func TestArmsMatchmakingModeIsolationAndFriends(t *testing.T) {
	env := NewEnv("arms", "127.0.0.1", 22140)
	env.StationScheme = "prudps"
	env.Pia = LegacyPia()
	env.Match = NewMatchmakingStore()
	env.MatchModeAttribute = true
	env.FindByParticipant = true
	env.FinalizeCreateSession = true
	env.JoinEchoSession = true
	env.JoinRecapParticipate = true

	cPartyHost := conn(1001)
	cRanked := conn(1002)
	cPartyCrash := conn(1003)
	cPartyJoin := conn(1004)
	cFriendLookup := conn(1005)

	attrs := []string{"", "", "", "", "191872030", ""}

	// 1. Party Match host creates room (gameMode=1).
	_, b1, code1 := decodeResponse(Dispatch(env, cPartyHost, request(ProtoMatchmakeExt, 0x28, armsAutoMatchmakeBody(1, "1", attrs))))
	if code1 != 0 {
		t.Fatalf("party host automatch err=%#x", code1)
	}
	sParty, err := readSession(rmc.NewReader(b1))
	if err != nil || sParty.GID == 0 {
		t.Fatalf("read party session: %v %+v", err, sParty)
	}
	// Open participation (as ARMS host does after station registration).
	op := rmc.NewWriter()
	op.U32(sParty.GID)
	if _, _, code := decodeResponse(Dispatch(env, cPartyHost, request(ProtoMatchmakeExt, 0x02, op.Bytes()))); code != 0 {
		t.Fatalf("OpenParticipation err=%#x", code)
	}

	// 2. Ranked Match searcher (gameMode=2) must NOT join Party Match room.
	_, b2, code2 := decodeResponse(Dispatch(env, cRanked, request(ProtoMatchmakeExt, 0x28, armsAutoMatchmakeBody(2, "2", attrs))))
	if code2 != 0 {
		t.Fatalf("ranked automatch err=%#x", code2)
	}
	sRanked, err := readSession(rmc.NewReader(b2))
	if err != nil || sRanked.GID == sParty.GID {
		t.Fatalf("ranked matched into party room! party=%d ranked=%d err=%v", sParty.GID, sRanked.GID, err)
	}

	// 3. Party Crash searcher (gameMode=11) must NOT join Party Match or Ranked room.
	_, b3, code3 := decodeResponse(Dispatch(env, cPartyCrash, request(ProtoMatchmakeExt, 0x28, armsAutoMatchmakeBody(11, "11", attrs))))
	if code3 != 0 {
		t.Fatalf("party crash automatch err=%#x", code3)
	}
	sCrash, err := readSession(rmc.NewReader(b3))
	if err != nil || sCrash.GID == sParty.GID || sCrash.GID == sRanked.GID {
		t.Fatalf("party crash cross-matched! party=%d ranked=%d crash=%d err=%v", sParty.GID, sRanked.GID, sCrash.GID, err)
	}

	// 4. Second Party Match player (gameMode=1) DOES join Party Match room.
	_, b4, code4 := decodeResponse(Dispatch(env, cPartyJoin, request(ProtoMatchmakeExt, 0x28, armsAutoMatchmakeBody(1, "1", attrs))))
	if code4 != 0 {
		t.Fatalf("party joiner automatch err=%#x", code4)
	}
	sPartyJoin, err := readSession(rmc.NewReader(b4))
	if err != nil || sPartyJoin.GID != sParty.GID {
		t.Fatalf("party joiner got gid=%d, want %d (err=%v)", sPartyJoin.GID, sParty.GID, err)
	}

	// 5. FindMatchmakeSessionByParticipant (0x6D/0x33) finds friend's active lobby.
	fbp := rmc.NewWriter()
	fbp.StructOf(0, func(w *rmc.Writer) {
		w.List(1)
		w.U64(cPartyHost.PID)
	})
	_, fBody, fCode := decodeResponse(Dispatch(env, cFriendLookup, request(ProtoMatchmakeExt, 0x33, fbp.Bytes())))
	if fCode != 0 {
		t.Fatalf("FindByParticipant err=%#x", fCode)
	}
	fr := rmc.NewReader(fBody)
	n, err := fr.ListHeader()
	if err != nil || n != 1 {
		t.Fatalf("FindByParticipant count=%d err=%v, want 1", n, err)
	}

	// 6. 0x6D/0x36 (FindSimpleCommunityByOwner) returns empty list, not NotImplemented.
	sc := rmc.NewWriter()
	sc.U64(cPartyHost.PID)
	_, scBody, scCode := decodeResponse(Dispatch(env, cPartyHost, request(ProtoMatchmakeExt, 0x36, sc.Bytes())))
	if scCode != 0 {
		t.Fatalf("0x6D/0x36 err=%#x, want 0", scCode)
	}
	if n, err := rmc.NewReader(scBody).ListHeader(); err != nil || n != 0 {
		t.Fatalf("0x6D/0x36 list=%d err=%v, want 0", n, err)
	}
}

func TestArmsModeRewardsSessions(t *testing.T) {
	sink := newSink(t)
	env := NewEnv("arms", "127.0.0.1", 22140)
	env.Match = NewMatchmakingStore()
	env.Rewards = sink.c

	addRoom := func(gid uint32, mode uint32, p1, p2 uint64) {
		g := &gathering{
			sess:         &Session{GID: gid, OwnerPID: p1, GameMode: mode, OpenParticipation: true},
			participants: map[uint64]bool{p1: true, p2: true},
			created:      time.Now(),
		}
		env.Match.mu.Lock()
		env.Match.byGID[gid] = g
		env.Match.mu.Unlock()
	}
	addRoom(10, 1, 0xA1, 0xA2)  // Party Match
	addRoom(20, 2, 0xB1, 0xB2)  // Ranked Match
	addRoom(30, 3, 0xC1, 0xC2)  // Friends
	addRoom(40, 11, 0xD1, 0xD2) // Party Crash (must not count as Party/Ranked/Friends)

	stop := env.WatchArmsModeSessions(50*time.Millisecond, 15*time.Millisecond)
	time.Sleep(250 * time.Millisecond)
	stop()

	got := map[string]int{}
	for _, ev := range sink.events() {
		m, _ := ev["metric"].(string)
		got[m]++
	}
	for _, want := range []string{"arms_party_sessions", "arms_ranked_sessions", "arms_friend_sessions"} {
		if got[want] != 2 {
			t.Fatalf("metric %s count=%d, want 2 (all=%v)", want, got[want], got)
		}
	}
	if len(got) != 3 {
		t.Fatalf("unexpected extra metrics emitted: %v", got)
	}
}

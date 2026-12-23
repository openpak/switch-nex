// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"context"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/scorestore"
	"github.com/openpak/switch-nex/rmc"
)

func speedrunnersEnv() *Env {
	env := NewEnv("speedrunners", "127.0.0.1", 22360)
	env.StationScheme = "prudps"
	env.Pia = LegacyPia()
	env.Match = NewMatchmakingStore()
	env.Ranking = true
	env.FinalizeCreateSession = true
	env.JoinEchoSession = true
	env.JoinRecapParticipate = true
	return env
}

func speedrunnersAutoBody(gameMode uint32, attrs []uint32, critMode string, critAttrs []string) []byte {
	w := rmc.NewWriter()
	s := &Session{
		MaxParticipants:   4,
		GameMode:          gameMode,
		Attributes:        attrs,
		OpenParticipation: true,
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
		w.List(len(critAttrs))
		for _, a := range critAttrs {
			w.String(a)
		}
		w.String(critMode)
		w.String("") // MinParticipants
		w.String("") // MaxParticipants
		w.String("") // MatchmakeSystemType
	})
	return w.Bytes()
}

func autoMatchmakeGID(t *testing.T, resp []byte) uint32 {
	t.Helper()
	ok, body, errCode := decodeResponse(resp)
	if !ok || errCode != 0 {
		t.Fatalf("auto-matchmake failed: ok=%v err=%#x", ok, errCode)
	}
	r := rmc.NewReader(body)
	_, sub, err := r.Struct()
	if err != nil {
		t.Fatalf("decode session struct: %v", err)
	}
	gid, err := sub.U32()
	if err != nil || gid == 0 {
		t.Fatalf("decode gid=%d err=%v", gid, err)
	}
	return gid
}

func TestSpeedRunnersSixAttributeMatchmaking(t *testing.T) {
	env := speedrunnersEnv()

	// Ranked host: gameMode=0, proto=0x61 (97), rankScore=500, nPlayers=1, gameModeAttr=1.
	rankedHost := conn(0x2001)
	rankedGID := autoMatchmakeGID(t, Dispatch(env, rankedHost, request(
		ProtoMatchmakeExt, 0x28,
		speedrunnersAutoBody(0, []uint32{97, 500, 1, 1, 0, 0}, "0", []string{"97,97", "400,600", "1,3", "1,1", "", ""}),
	)))

	// Quick-match searcher (gameMode=1, gameModeAttr=2..3) must NOT join the ranked room.
	quickHost := conn(0x2002)
	quickGID := autoMatchmakeGID(t, Dispatch(env, quickHost, request(
		ProtoMatchmakeExt, 0x28,
		speedrunnersAutoBody(1, []uint32{97, 500, 1, 2, 0, 0}, "1", []string{"97,97", "", "1,3", "2,3", "", ""}),
	)))
	if quickGID == rankedGID {
		t.Fatalf("quick-match searcher joined ranked room gid=%d", rankedGID)
	}

	// Ranked searcher with incompatible protocol version (96) must NOT join either room.
	badProto := conn(0x2003)
	badProtoGID := autoMatchmakeGID(t, Dispatch(env, badProto, request(
		ProtoMatchmakeExt, 0x28,
		speedrunnersAutoBody(0, []uint32{96, 500, 1, 1, 0, 0}, "0", []string{"96,96", "400,600", "1,3", "1,1", "", ""}),
	)))
	if badProtoGID == rankedGID || badProtoGID == quickGID {
		t.Fatalf("protocol-96 searcher joined incompatible room gid=%d", badProtoGID)
	}

	// Ranked searcher outside rank window ([800,1000]) must NOT join the 500-rank room.
	highRank := conn(0x2004)
	highRankGID := autoMatchmakeGID(t, Dispatch(env, highRank, request(
		ProtoMatchmakeExt, 0x28,
		speedrunnersAutoBody(0, []uint32{97, 900, 1, 1, 0, 0}, "0", []string{"97,97", "800,1000", "1,3", "1,1", "", ""}),
	)))
	if highRankGID == rankedGID {
		t.Fatalf("out-of-window ranked searcher joined 500-rank room gid=%d", rankedGID)
	}

	// Ranked searcher inside rank window ([400,600]) MUST join rankedGID.
	matchedRanked := conn(0x2005)
	gotRanked := autoMatchmakeGID(t, Dispatch(env, matchedRanked, request(
		ProtoMatchmakeExt, 0x28,
		speedrunnersAutoBody(0, []uint32{97, 520, 1, 1, 0, 0}, "0", []string{"97,97", "400,600", "1,3", "1,1", "", ""}),
	)))
	if gotRanked != rankedGID {
		t.Fatalf("in-window ranked searcher got gid=%d, want %d", gotRanked, rankedGID)
	}

	// Quick-match searcher MUST join quickGID.
	matchedQuick := conn(0x2006)
	gotQuick := autoMatchmakeGID(t, Dispatch(env, matchedQuick, request(
		ProtoMatchmakeExt, 0x28,
		speedrunnersAutoBody(1, []uint32{97, 100, 2, 2, 0, 0}, "1", []string{"97,97", "", "1,3", "2,3", "", ""}),
	)))
	if gotQuick != quickGID {
		t.Fatalf("quick-match searcher got gid=%d, want %d", gotQuick, quickGID)
	}
}

func TestSpeedRunnersRankingV1ModesAndPersistence(t *testing.T) {
	st := scorestore.NewMemory()
	env := speedrunnersEnv()
	env.Scores = st
	tick := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	env.now = func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	}

	upload := func(pid uint64, score uint32, tier uint8, name string) {
		w := rmc.NewWriter()
		scoreData(w, 0, score, 1, 1, []byte{tier}, 0) // category=0, DESC, DELETE_OLD
		w.U64(pid + 100)
		if resp := rankCall(t, env, pid, methodRankingUploadScore, w.Bytes()); len(resp) != 1 || resp[0] != 1 {
			t.Fatalf("upload pid=%d: %x", pid, resp)
		}
		cw := rmc.NewWriter()
		cw.Buffer([]byte(name))
		cw.U64(pid + 100)
		rankCall(t, env, pid, methodRankingUploadCommonData, cw.Bytes())
	}

	// Upload scores across two league tiers (tier 1 and tier 2).
	upload(10, 2_000_500, 2, "Alice")
	upload(20, 2_000_900, 2, "Bob")
	upload(30, 1_000_750, 1, "Carol")
	upload(40, 2_000_300, 2, "Dave")
	// Overwrite mode (updateMode=1) replaces Bob's score even when lower.
	upload(20, 2_000_400, 2, "Bob")

	// Alice is friends with Carol only.
	env.SetFriends(10, []uint64{30})

	getReq := func(mode, groupIdx, groupNum uint8, offset uint32, length uint8, target uint64) []byte {
		w := rmc.NewWriter()
		w.U8(mode)
		w.U32(0) // category 0
		orderParam(w, 1, groupIdx, groupNum, offset, length)
		w.U64(0)
		w.U64(target)
		return w.Bytes()
	}

	// 1. World (RANGE, mode=0, groupIndex=0xFF).
	rows, total := decodeRankingResult(t, rankCall(t, env, 10, methodRankingGetRanking, getReq(RankModeGlobal, 0xFF, 0, 0, 100, 0)))
	if total != 4 || len(rows) != 4 {
		t.Fatalf("world: total=%d rows=%d", total, len(rows))
	}
	wantOrder := []struct {
		pid   uint64
		score uint32
		name  string
	}{
		{10, 2_000_500, "Alice"},
		{20, 2_000_400, "Bob"},
		{40, 2_000_300, "Dave"},
		{30, 1_000_750, "Carol"},
	}
	for i, want := range wantOrder {
		if rows[i].PID != want.pid || rows[i].Score != want.score || rows[i].Order != uint32(i+1) || string(rows[i].CommonData) != want.name {
			t.Fatalf("world[%d] = %+v (name=%q), want %+v", i, rows[i], string(rows[i].CommonData), want)
		}
	}

	// 2. Division (NEAR, mode=1, groupIndex=0, groupNum=2).
	divRows, divTotal := decodeRankingResult(t, rankCall(t, env, 20, methodRankingGetRanking, getReq(RankModeAround, 0, 2, 0, 50, 0)))
	if divTotal != 3 || len(divRows) != 3 {
		t.Fatalf("division: total=%d rows=%d", divTotal, len(divRows))
	}
	if divRows[0].PID != 10 || divRows[1].PID != 20 || divRows[2].PID != 40 {
		t.Fatalf("division order: %+v", divRows)
	}

	// 3. Friends (FRIEND_RANGE, mode=2, groupIndex=0xFF) for Alice (friends: Carol).
	frRows, frTotal := decodeRankingResult(t, rankCall(t, env, 10, methodRankingGetRanking, getReq(RankModeFriendRange, 0xFF, 0, 0, 100, 0)))
	if frTotal != 2 || len(frRows) != 2 || frRows[0].PID != 10 || frRows[1].PID != 30 || frRows[1].Order != 2 {
		t.Fatalf("friends: total=%d rows=%+v", frTotal, frRows)
	}

	// 4. Single user (USER, mode=4, principalId=30).
	userRows, userTotal := decodeRankingResult(t, rankCall(t, env, 10, methodRankingGetRanking, getReq(RankModeSelf, 0xFF, 0, 0, 1, 30)))
	if userTotal != 4 || len(userRows) != 1 || userRows[0].PID != 30 || userRows[0].Order != 4 || string(userRows[0].CommonData) != "Carol" {
		t.Fatalf("single user: total=%d rows=%+v", userTotal, userRows)
	}

	// 5. Persistence across restart (hydrate from scorestore blobs).
	restarted := speedrunnersEnv()
	restarted.Scores = st
	reRows, reTotal := decodeRankingResult(t, rankCall(t, restarted, 10, methodRankingGetRanking, getReq(RankModeGlobal, 0xFF, 0, 0, 100, 0)))
	if reTotal != 4 || len(reRows) != 4 || reRows[0].PID != 10 || string(reRows[0].CommonData) != "Alice" {
		t.Fatalf("restarted world: total=%d rows=%+v", reTotal, reRows)
	}

	// 6. Erasure drops both durable blobs and in-memory rows for the erased PID.
	if n, err := st.ErasePIDs(context.Background(), []uint64{10}); err != nil || n == 0 {
		t.Fatalf("ErasePIDs: n=%d err=%v", n, err)
	}
	restarted.ForgetPIDs([]uint64{10})
	afterRows, afterTotal := decodeRankingResult(t, rankCall(t, restarted, 20, methodRankingGetRanking, getReq(RankModeGlobal, 0xFF, 0, 0, 100, 0)))
	if afterTotal != 3 || len(afterRows) != 3 || afterRows[0].PID != 20 {
		t.Fatalf("after erase: total=%d rows=%+v", afterTotal, afterRows)
	}
}

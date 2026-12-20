// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"context"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/lb"
	"github.com/openpak/switch-nex/internal/lb/lbtest"
	"github.com/openpak/switch-nex/internal/scorestore"
	"github.com/openpak/switch-nex/rmc"
)

func smb35TestEnv(now time.Time) *Env {
	e := NewEnv("super-mario-bros-35", "127.0.0.1", 22160)
	e.Pia = LegacyPia()
	e.Match = NewMatchmakingStore()
	e.MatchModeAttribute = true
	e.Ranking2 = true
	e.MatchmakeReferee = true
	e.MessageDelivery = true
	e.Eagle = true
	e.SourceKeyBytes = 16
	e.IntegerSettings = SMB35IntegerSettings
	e.Scores = scorestore.NewMemory()
	e.now = func() time.Time { return now }
	return e
}

func autoMatchBody(sess *Session, gameModeStr string) []byte {
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.Raw(sess.bytes())
	})
	w.List(0) // additional participants
	w.U32(0)  // check gid
	w.U32(0)  // option
	w.String("")
	w.U16(1)
	w.List(1)
	w.StructOf(1, func(w *rmc.Writer) {
		w.List(1)
		w.String("0")
		w.String(gameModeStr)
	})
	return w.Bytes()
}

func startRoundBody(gid, eventID uint32, pids ...uint64) []byte {
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.U32(0) // personalDataCategory
		w.U32(gid)
		w.List(len(pids))
		for _, p := range pids {
			w.U64(p)
		}
		w.U8(1) // reportSummaryMode
		w.U32(eventID)
	})
	return w.Bytes()
}

func endRoundBody(roundID uint64, entries ...refereePersonalResult) []byte {
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.U64(roundID)
		w.List(len(entries))
		for _, en := range entries {
			w.StructOf(1, func(w *rmc.Writer) {
				w.U64(en.pid)
				w.U32(0)
				w.U32(0)
				w.U32(0)
				w.QBuffer(nil)
				w.U8(en.placement)
				w.U32(en.coins)
			})
		}
	})
	return w.Bytes()
}

func r2GetParamFull(pid uint64, category, offset, length uint32, seasonsBack uint8) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(pid)      // nexUniqueID
		w.U64(pid)      // principalID
		w.U32(category) // category
		w.U32(offset)   // offset
		w.U32(length)   // length
		w.U32(0)        // optionFlags
		w.U32(0)        // sortFlags
		w.U8(2)         // mode (Top 100)
		w.U8(seasonsBack)
	})
	return w.Bytes()
}

func r2EstimateParam(category uint32, seasonsBack uint8) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(category)
		w.U8(seasonsBack)
	})
	return w.Bytes()
}

func TestSMB35IntegerSettingsIndex10(t *testing.T) {
	env := smb35TestEnv(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
	w := rmc.NewWriter()
	w.U32(10)
	ok, body, code := decodeResponse(Dispatch(env, conn(1), request(ProtoUtility, 0x07, w.Bytes())))
	if !ok || code != 0 {
		t.Fatalf("index 10 failed: ok=%v code=%#x", ok, code)
	}
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil || n != 4 {
		t.Fatalf("index 10 count=%d err=%v", n, err)
	}
	got := map[uint16]uint32{}
	for range n {
		k, _ := r.U16()
		v, _ := r.U32()
		got[k] = v
	}
	if got[0] != SMB35CoinRankingEpoch || got[1] != 0 || got[2] != 0 || got[3] != SMB35MaxSingleMatchCoins {
		t.Fatalf("unexpected index 10 settings: %+v", got)
	}
}

func TestSMB35MatchmakingModeAndCodewordIsolation(t *testing.T) {
	env := smb35TestEnv(time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))

	auto := func(pid uint64, mode uint32, modeStr, codeword string) uint32 {
		s := sampleSession()
		s.GID = 0
		s.MaxParticipants = 35
		s.GameMode = mode
		s.Attributes = []uint32{0, 0, 0, 0, 0, 0}
		s.CodeWord = codeword
		ok, body, code := decodeResponse(Dispatch(env, conn(pid), request(ProtoMatchmakeExt, 0x28, autoMatchBody(s, modeStr))))
		if !ok || code != 0 {
			t.Fatalf("auto pid=%d mode=%d code=%#x", pid, mode, code)
		}
		got, err := readSession(rmc.NewReader(body))
		if err != nil {
			t.Fatalf("readSession: %v", err)
		}
		return got.GID
	}

	std1 := auto(1, SMB35GameModeStandard, "10000", "")
	sp1 := auto(2, SMB35GameModeSpecialBase+1, "20001", "")
	pw1 := auto(3, SMB35GameModeStandard, "10000", "1234")
	pwOther := auto(4, SMB35GameModeStandard, "10000", "9999")

	if std1 == sp1 || std1 == pw1 || sp1 == pw1 || pw1 == pwOther {
		t.Fatalf("expected isolated rooms, got std=%d sp=%d pw=%d pwOther=%d", std1, sp1, pw1, pwOther)
	}

	// Matching players join the right room.
	if got := auto(5, SMB35GameModeStandard, "10000", ""); got != std1 {
		t.Fatalf("standard joiner got gid=%d want %d", got, std1)
	}
	if got := auto(6, SMB35GameModeSpecialBase+1, "20001", ""); got != sp1 {
		t.Fatalf("special joiner got gid=%d want %d", got, sp1)
	}
	if got := auto(7, SMB35GameModeStandard, "10000", "1234"); got != pw1 {
		t.Fatalf("password joiner got gid=%d want %d", got, pw1)
	}
}

func TestSMB35WeeklyCoinRankingEndRoundAndRewards(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	wantSeason := SMB35CurrentSeason(now)

	sink := newSink(t)
	env := smb35TestEnv(now)
	env.Rewards = sink.c

	// Create a 2-player standard 35-Player Battle gathering.
	s := sampleSession()
	s.GID = 0
	s.MaxParticipants = 35
	s.GameMode = SMB35GameModeStandard
	s.Attributes = []uint32{0, 0, 0, 0, 0, 0}
	ok, body, code := decodeResponse(Dispatch(env, conn(101), request(ProtoMatchmakeExt, 0x28, autoMatchBody(s, "10000"))))
	if !ok || code != 0 {
		t.Fatalf("host auto: %#x", code)
	}
	created, _ := readSession(rmc.NewReader(body))
	ok, _, code = decodeResponse(Dispatch(env, conn(102), request(ProtoMatchmakeExt, 0x28, autoMatchBody(s, "10000"))))
	if !ok || code != 0 {
		t.Fatalf("joiner auto: %#x", code)
	}

	// PutCommonData for both players (name + 4-byte level/icon).
	putCommon := func(pid uint64, name string, meta []byte) {
		w := rmc.NewWriter()
		w.StructOf(1, func(w *rmc.Writer) {
			w.String(name)
			w.QBuffer(nil)
			w.QBuffer(meta)
		})
		w.U64(pid)
		ok, _, code := decodeResponse(Dispatch(env, conn(pid), request(ProtoRanking2, 0x03, w.Bytes())))
		if !ok || code != 0 {
			t.Fatalf("PutCommonData %d: %#x", pid, code)
		}
	}
	putCommon(101, "MarioOne", []byte{0x0a, 0x00, 0x03, 0x00})
	putCommon(102, "LuigiTwo", []byte{0x14, 0x00, 0x07, 0x00})

	// StartRound with category 100.
	ok, body, code = decodeResponse(Dispatch(env, conn(101), request(ProtoMatchmakeReferee, 0x01, startRoundBody(created.GID, SMB35CoinRankingCat, 101, 102))))
	if !ok || code != 0 {
		t.Fatalf("StartRound: %#x", code)
	}
	roundID, _ := rmc.NewReader(body).U64()

	// Loser (102) submits EndRoundWithPartialReport first.
	ok, _, code = decodeResponse(Dispatch(env, conn(102), request(ProtoMatchmakeReferee, 0x04, endRoundBody(roundID,
		refereePersonalResult{pid: 102, placement: 2, coins: 450},
	))))
	if !ok || code != 0 {
		t.Fatalf("loser partial EndRound: %#x", code)
	}

	// Winner (101) submits full EndRound last (must NOT fail with RoundGone / 2306-1807).
	ok, _, code = decodeResponse(Dispatch(env, conn(101), request(ProtoMatchmakeReferee, 0x03, endRoundBody(roundID,
		refereePersonalResult{pid: 101, placement: 1, coins: 1280},
		refereePersonalResult{pid: 102, placement: 2, coins: 450},
	))))
	if !ok || code != 0 {
		t.Fatalf("winner EndRound: %#x", code)
	}

	// GetCategorySetting(100) must report weekly reset mode (2) and 10 seasons back.
	ok, body, code = decodeResponse(Dispatch(env, conn(101), request(ProtoRanking2, 0x07, u32(SMB35CoinRankingCat))))
	if !ok || code != 0 {
		t.Fatalf("GetCategorySetting: %#x", code)
	}
	_, cs, err := rmc.NewReader(body).Struct()
	if err != nil {
		t.Fatalf("setting struct: %v", err)
	}
	_, _ = cs.U32() // min
	_, _ = cs.U32() // max
	_, _ = cs.U32() // lowest
	_, _ = cs.U16() // resetMonth
	resetDay, _ := cs.U8()
	_, _ = cs.U8()
	resetMode, _ := cs.U8()
	maxBack, _ := cs.U8()
	if resetMode != 2 || maxBack != 10 || resetDay != 1 {
		t.Fatalf("category 100 setting: resetMode=%d maxBack=%d resetDay=%d", resetMode, maxBack, resetDay)
	}

	// GetRanking for This Week (seasonsBack=0) using full 38-byte NEX 4.6 param.
	ok, body, code = decodeResponse(Dispatch(env, conn(101), request(ProtoRanking2, 0x05, r2GetParamFull(101, SMB35CoinRankingCat, 0, 100, 0))))
	if !ok || code != 0 {
		t.Fatalf("GetRanking: %#x", code)
	}
	_, info, err := rmc.NewReader(body).Struct()
	if err != nil {
		t.Fatalf("Ranking2Info: %v", err)
	}
	count, _ := info.ListHeader()
	if count != 2 {
		t.Fatalf("expected 2 ranked entries, got %d", count)
	}
	var scores []uint32
	var names []string
	for range count {
		_, row, err := info.Struct()
		if err != nil {
			t.Fatalf("row struct: %v", err)
		}
		_, _ = row.U64() // misc
		_, _ = row.U64() // uid
		_, _ = row.U64() // pid
		_, _ = row.U32() // rank
		sc, _ := row.U32()
		_, cd, _ := row.Struct()
		nm, _ := cd.String()
		scores = append(scores, sc)
		names = append(names, nm)
	}
	_, _ = info.U32() // lowestRank
	total, _ := info.U32()
	seasonRaw, _ := info.U32()
	if total != 2 || int32(seasonRaw) != wantSeason {
		t.Fatalf("total=%d season=%d want season=%d", total, int32(seasonRaw), wantSeason)
	}
	if scores[0] != 1280 || scores[1] != 450 || names[0] != "MarioOne" || names[1] != "LuigiTwo" {
		t.Fatalf("unexpected board rows: scores=%v names=%v", scores, names)
	}

	// GetEstimateMyRank for This Week (seasonsBack=0) and Last Week (seasonsBack=1).
	ok, body, code = decodeResponse(Dispatch(env, conn(102), request(ProtoRanking2, 0x0B, r2EstimateParam(SMB35CoinRankingCat, 0))))
	if !ok || code != 0 {
		t.Fatalf("EstimateMyRank week 0: %#x", code)
	}
	_, est, _ := rmc.NewReader(body).Struct()
	rank, _ := est.U32()
	estTotal, _ := est.U32()
	estScore, _ := est.U32()
	estCat, _ := est.U32()
	estSeason, _ := est.U32()
	if rank != 2 || estTotal != 2 || estScore != 450 || estCat != SMB35CoinRankingCat || int32(estSeason) != wantSeason {
		t.Fatalf("estimate week 0 mismatch: rank=%d total=%d score=%d cat=%d season=%d", rank, estTotal, estScore, estCat, int32(estSeason))
	}

	ok, body, code = decodeResponse(Dispatch(env, conn(102), request(ProtoRanking2, 0x0B, r2EstimateParam(SMB35CoinRankingCat, 1))))
	if !ok || code != 0 {
		t.Fatalf("EstimateMyRank week 1: %#x", code)
	}
	_, estPrev, _ := rmc.NewReader(body).Struct()
	prevRank, _ := estPrev.U32()
	_, _ = estPrev.U32()
	prevScore, _ := estPrev.U32()
	_, _ = estPrev.U32()
	prevSeason, _ := estPrev.U32()
	if prevRank != 0 || prevScore != 0 || int32(prevSeason) != wantSeason-1 {
		t.Fatalf("estimate week 1 mismatch: rank=%d score=%d season=%d want %d", prevRank, prevScore, int32(prevSeason), wantSeason-1)
	}

	// All-time board r2-100 also received both scores.
	allTime := boardRows(t, env, BoardRanking2(SMB35CoinRankingCat))
	if allTime.Total != 2 || allTime.Rows[0].Score != 1280 {
		t.Fatalf("all-time r2-100: %+v", allTime)
	}

	// Verify emitted Rewards events.
	evs := sink.events()
	counts := map[string]int{}
	for _, ev := range evs {
		counts[ev["metric"].(string)]++
	}
	if counts["smb35_matches_completed"] != 2 || counts["smb35_wins"] != 1 || counts["smb35_top5_finishes"] != 2 || counts["smb35_coin_haul_1000"] != 1 {
		t.Fatalf("unexpected rewards counts: %+v", counts)
	}
}

func TestSMB35SpecialBattleBoardParticipantsAndErasure(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	sink := newSink(t)
	env := smb35TestEnv(now)
	env.Rewards = sink.c

	// Attach core leaderboards to verify core-backed season + special boards too.
	ids := lbtest.NewIDs()
	ids.Auto = true
	env.Scores.UseCore(&scorestore.Core{C: &lb.Client{LB: lbtest.New(), ID: ids}})

	s := sampleSession()
	s.GID = 0
	s.MaxParticipants = 35
	s.GameMode = SMB35GameModeSpecialBase + 7
	s.Attributes = []uint32{0, 0, 0, 0, 0, 0}
	ok, body, code := decodeResponse(Dispatch(env, conn(201), request(ProtoMatchmakeExt, 0x28, autoMatchBody(s, "20007"))))
	if !ok || code != 0 {
		t.Fatalf("special auto host: %#x", code)
	}
	created, _ := readSession(rmc.NewReader(body))
	_, _, _ = decodeResponse(Dispatch(env, conn(202), request(ProtoMatchmakeExt, 0x28, autoMatchBody(s, "20007"))))

	const specialBoard uint32 = 207
	ok, body, code = decodeResponse(Dispatch(env, conn(201), request(ProtoMatchmakeReferee, 0x01, startRoundBody(created.GID, specialBoard, 201, 202))))
	if !ok || code != 0 {
		t.Fatalf("special StartRound: %#x", code)
	}
	roundID, _ := rmc.NewReader(body).U64()

	ok, _, code = decodeResponse(Dispatch(env, conn(201), request(ProtoMatchmakeReferee, 0x03, endRoundBody(roundID,
		refereePersonalResult{pid: 201, placement: 1, coins: 888},
		refereePersonalResult{pid: 202, placement: 3, coins: 333},
	))))
	if !ok || code != 0 {
		t.Fatalf("special EndRound: %#x", code)
	}

	// Special Battle GetRanking returns season=0 and both scores from core.
	ok, body, code = decodeResponse(Dispatch(env, conn(201), request(ProtoRanking2, 0x05, r2GetParamFull(201, specialBoard, 0, 100, 0))))
	if !ok || code != 0 {
		t.Fatalf("special GetRanking: %#x", code)
	}
	_, info, _ := rmc.NewReader(body).Struct()
	n, _ := info.ListHeader()
	if n != 2 {
		t.Fatalf("special board count=%d want 2", n)
	}

	// Participants API records both players with best coins and rank.
	ps := env.SMB35EventParticipants(specialBoard)
	if len(ps) != 2 || ps[0].BestCoins != 888 || ps[0].BestRank != 1 {
		t.Fatalf("unexpected participants: %+v", ps)
	}

	// Hydration into a fresh Env restores participants from scores.blobs.
	env2 := smb35TestEnv(now)
	env2.Scores = env.Scores
	if got := env2.SMB35EventParticipants(specialBoard); len(got) != 2 {
		t.Fatalf("hydrated participants=%+v", got)
	}

	// Erasure removes player 201 cleanly.
	env2.ForgetPIDs([]uint64{201})
	if _, err := env2.Scores.ErasePIDs(context.Background(), []uint64{201}); err != nil {
		t.Fatalf("ErasePIDs: %v", err)
	}
	if got := env2.SMB35EventParticipants(specialBoard); len(got) != 1 || got[0].Subject != "00000000000000ca" {
		t.Fatalf("after erase: %+v", got)
	}

	// Verify Special Battle Rewards emitted.
	evs := sink.events()
	spCount := 0
	for _, ev := range evs {
		if ev["metric"] == "smb35_special_battles_played" {
			spCount++
		}
	}
	if spCount != 2 {
		t.Fatalf("expected 2 smb35_special_battles_played events, got %d", spCount)
	}
}

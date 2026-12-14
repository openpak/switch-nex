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

// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func decodeAnemoGetResp(t *testing.T, resp []byte) (kind, gear, skill, price int32) {
	t.Helper()
	// RMC success packet: [u32 len][u8 proto|0x80][u8 success=1][u32 callID][u32 methodID|0x8000][body...]
	r := rmc.NewReader(resp)
	_, err := r.U32()
	if err != nil {
		t.Fatalf("len: %v", err)
	}
	_, _ = r.U8()
	okByte, err := r.U8()
	if err != nil || okByte != 1 {
		t.Fatalf("expected success=1, got %d err=%v", okByte, err)
	}
	_, _ = r.U32()
	_, _ = r.U32()
	_, sr, err := r.Struct()
	if err != nil {
		t.Fatalf("struct: %v", err)
	}
	k, _ := sr.U32()
	g, _ := sr.U32()
	s, _ := sr.U32()
	p, _ := sr.U32()
	return int32(k), int32(g), int32(s), int32(p)
}

func TestSplatoon2AnemoAutoQueueFromRewardsAndPickupAdvancement(t *testing.T) {
	const pid uint64 = 0x1122334455667788
	var mu sync.Mutex
	etag := `"s2-rev-1"`
	owned := []map[string]any{
		{"game_ref": "1:5006:104:0", "slot": "clothes", "item": "splatoon-2-clothes-black-inky-rider", "source": "shop", "acquired_at": "2026-12-20T12:02:00Z"},
		{"game_ref": "2:3000:201:0", "slot": "head", "item": "splatoon-2-head-studio-headphones", "source": "shop", "acquired_at": "2026-12-20T12:01:00Z"},
		{"game_ref": "0:6006:109:0", "slot": "shoes", "item": "splatoon-2-shoes-punk-whites", "source": "shop", "acquired_at": "2026-12-20T12:03:00Z"},
	}
	notModified := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/internal/v1/adapter/inventory":
			if r.Header.Get("X-Internal-Key") != "s2-rw-key" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.URL.Query().Get("namespace") != "switch" || r.URL.Query().Get("subject") != "1122334455667788" || r.URL.Query().Get("game") != "splatoon-2" {
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			mu.Lock()
			curTag := etag
			curOwned := append([]map[string]any(nil), owned...)
			mu.Unlock()
			w.Header().Set("ETag", curTag)
			if r.Header.Get("If-None-Match") == curTag {
				mu.Lock()
				notModified++
				mu.Unlock()
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"game": "splatoon-2", "owned": curOwned})
		case "/v1/catalog":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"id": "splatoon-2-head-studio-headphones", "name": "Studio Headphones (Main Power Up)", "game": map[string]any{"game_id": "splatoon-2"}},
					{"id": "splatoon-2-clothes-black-inky-rider", "name": "Black Inky Rider (Ninja Squid)", "game": map[string]any{"game_id": "splatoon-2"}},
					{"id": "splatoon-2-shoes-punk-whites", "name": "Punk Whites (Stealth Jump)", "game": map[string]any{"game_id": "splatoon-2"}},
					{"id": "splatoon-2-head-pilot-goggles", "name": "Pilot Goggles (Swim Speed Up)", "game": map[string]any{"game_id": "splatoon-2"}},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("REWARDS_URL", srv.URL)
	t.Setenv("REWARDS_EVENTS_KEY", "s2-rw-key")

	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	env.DataStore = DSStub
	conn := &prudplite.Connection{PID: pid}

	// 1. Console calls 0x73/0x37 GetAnemoOrder -> auto-syncs and returns first item (Studio Headphones, kind=2 gear=3000 skill=201 price=0).
	resp := Dispatch(env, conn, &rmc.RMCMessage{Protocol: 0x73, MethodID: 0x37, CallID: 1})
	k, g, s, p := decodeAnemoGetResp(t, resp)
	if k != 2 || g != 3000 || s != 201 || p != 0 {
		t.Fatalf("first GetAnemoOrder: got (%d,%d,%d,%d), want (2,3000,201,0)", k, g, s, p)
	}

	// OpenSplat GET sees Pending=3000 and Queue=[5006, 6006], and revalidates via ETag 304.
	st := env.S2AnemoStatus(pid)
	if st.Pending == nil || st.Pending.GearID != 3000 || st.Pending.Label != "Studio Headphones (Main Power Up)" || len(st.Queue) != 2 || st.Queue[0].GearID != 5006 || st.Queue[1].GearID != 6006 {
		t.Fatalf("unexpected S2AnemoStatus: %+v", st)
	}
	mu.Lock()
	nm := notModified
	mu.Unlock()
	if nm == 0 {
		t.Fatalf("expected ETag 304 revalidation on second sync")
	}

	// 2. Player picks up item 1 via 0x73/0x38 -> item 2 (5006) immediately promotes into Pending.
	complete := func(kind, gear, skill, price int32) {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(uint32(kind))
			w.U32(uint32(gear))
			w.U32(uint32(skill))
			w.U32(uint32(price))
		})
		Dispatch(env, conn, &rmc.RMCMessage{Protocol: 0x73, MethodID: 0x38, CallID: 2, Body: w.Bytes()})
	}

	complete(2, 3000, 201, 0)
	k, g, s, p = decodeAnemoGetResp(t, Dispatch(env, conn, &rmc.RMCMessage{Protocol: 0x73, MethodID: 0x37, CallID: 3}))
	if k != 1 || g != 5006 || s != 104 || p != 0 {
		t.Fatalf("second GetAnemoOrder after pickup 1: got (%d,%d,%d,%d), want (1,5006,104,0)", k, g, s, p)
	}

	complete(1, 5006, 104, 0)
	k, g, s, p = decodeAnemoGetResp(t, Dispatch(env, conn, &rmc.RMCMessage{Protocol: 0x73, MethodID: 0x37, CallID: 4}))
	if k != 0 || g != 6006 || s != 109 || p != 0 {
		t.Fatalf("third GetAnemoOrder after pickup 2: got (%d,%d,%d,%d), want (0,6006,109,0)", k, g, s, p)
	}

	complete(0, 6006, 109, 0)
	k, g, s, p = decodeAnemoGetResp(t, Dispatch(env, conn, &rmc.RMCMessage{Protocol: 0x73, MethodID: 0x37, CallID: 5}))
	if k != -1 || g != -1 || s != -1 || p != -1 {
		t.Fatalf("empty GetAnemoOrder after final pickup: got (%d,%d,%d,%d), want (-1,-1,-1,-1)", k, g, s, p)
	}

	// 3. Re-querying must NOT re-queue already-delivered items.
	st = env.S2AnemoStatus(pid)
	if st.Pending != nil || len(st.Queue) != 0 || st.CompletedCount != 3 {
		t.Fatalf("expected drained queue with CompletedCount=3, got %+v", st)
	}

	// 4. Player redeems a 4th item (new ETag) -> only item 4 auto-queues!
	mu.Lock()
	etag = `"s2-rev-2"`
	owned = append(owned, map[string]any{
		"game_ref": "2:3002:4:0", "slot": "head", "item": "splatoon-2-head-pilot-goggles", "source": "shop", "acquired_at": "2026-12-20T12:05:00Z",
	})
	mu.Unlock()

	st = env.S2AnemoStatus(pid)
	if st.Pending == nil || st.Pending.GearID != 3002 || len(st.Queue) != 0 {
		t.Fatalf("expected only new item 3002 ready, got %+v", st)
	}
}

func TestSplatoon2AnemoManualQueueManagement(t *testing.T) {
	t.Setenv("REWARDS_URL", "")
	t.Setenv("REWARDS_EVENTS_URL", "")
	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	const pid uint64 = 0x99

	if err := env.SetS2AnemoOrder(pid, AnemoOrder{GearKind: 2, GearID: 3000, MainSkill: 201, Price: 0, Source: "rewards", ItemID: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := env.SetS2AnemoOrder(pid, AnemoOrder{GearKind: 1, GearID: 5006, MainSkill: 104, Price: 0, Source: "rewards", ItemID: "b"}); err != nil {
		t.Fatal(err)
	}
	// Duplicate is ignored.
	if err := env.SetS2AnemoOrder(pid, AnemoOrder{GearKind: 1, GearID: 5006, MainSkill: 104, Price: 0, Source: "rewards", ItemID: "b"}); err != nil {
		t.Fatal(err)
	}
	if err := env.SetS2AnemoOrder(pid, AnemoOrder{GearKind: 0, GearID: 6006, MainSkill: 109, Price: 0, Source: "rewards", ItemID: "c"}); err != nil {
		t.Fatal(err)
	}

	st := env.S2AnemoStatus(pid)
	if st.Pending == nil || st.Pending.GearID != 3000 || len(st.Queue) != 2 {
		t.Fatalf("unexpected status after 3 puts: %+v", st)
	}

	if err := env.DeleteS2AnemoQueueItem(pid, 0); err != nil {
		t.Fatalf("DeleteS2AnemoQueueItem(0): %v", err)
	}
	if err := env.DeleteS2AnemoQueueItem(pid, 9); err == nil {
		t.Fatal("expected error on out-of-range queue index")
	}

	// Cancel active promotes remaining queued item 6006.
	env.CancelS2AnemoOrder(pid)
	st = env.S2AnemoStatus(pid)
	if st.Pending == nil || st.Pending.GearID != 6006 || len(st.Queue) != 0 {
		t.Fatalf("expected 6006 promoted after cancel, got %+v", st)
	}

	// Clear queue vs clear all.
	_ = env.SetS2AnemoOrder(pid, AnemoOrder{GearKind: 2, GearID: 1000, MainSkill: 0, Price: 1500, Source: "annie"})
	env.ClearS2AnemoOrders(pid, false)
	st = env.S2AnemoStatus(pid)
	if st.Pending == nil || st.Pending.GearID != 6006 || len(st.Queue) != 0 {
		t.Fatalf("clear queue only: %+v", st)
	}
	env.ClearS2AnemoOrders(pid, true)
	st = env.S2AnemoStatus(pid)
	if st.Pending != nil || len(st.Queue) != 0 {
		t.Fatalf("clear all: %+v", st)
	}
}

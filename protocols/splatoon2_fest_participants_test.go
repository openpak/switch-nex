// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	emit "github.com/openpak/rewards-emit"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestSplatoon2FestParticipantsAndRewards(t *testing.T) {
	var mu sync.Mutex
	var got []map[string]any
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var in struct{ Events []map[string]any }
		_ = json.Unmarshal(b, &in)
		mu.Lock()
		got = append(got, in.Events...)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer sink.Close()

	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	rw := emit.New(emit.Config{URL: sink.URL, Key: "k", Source: "t", Flush: 10 * time.Millisecond})
	env.Rewards = rw

	c1 := &prudplite.Connection{PID: 0x0102030405060708}
	c2 := &prudplite.Connection{PID: 0x0000000000000002}
	call := func(c *prudplite.Connection, m uint32, body []byte) ([]byte, bool) {
		return rankingSplatoon2(env, c, &rmc.RMCMessage{Protocol: 0x70, MethodID: m, Body: body})
	}
	vote := rmc.NewWriter()
	vote.StructOf(0, func(w *rmc.Writer) { w.U32(9); w.U8(1) })
	call(c1, methodRankingS2UploadFestivalVote, vote.Bytes())

	sendScore := func(c *prudplite.Connection, uniq uint64, team uint8, sc uint32) {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U64(uniq)
			w.U8(0)
			w.U32(9)
			w.U8(team)
			w.U32(sc)
			w.U32(0)
			w.U32(0)
			w.QBuffer(nil)
		})
		if _, ok := call(c, methodRankingS2UploadFestivalScore, w.Bytes()); !ok {
			t.Fatal("score upload not handled")
		}
	}
	sendScore(c1, 1001, 1, 500)
	sendScore(c1, 1002, 1, 300)
	// Player 2 uploads without explicit prior vote, uniqueId == 0 exercises sequential fallback.
	sendScore(c2, 0, 0, 200)

	rw.Close(context.Background())

	parts := env.FestivalParticipants(9)
	if len(parts) != 2 {
		t.Fatalf("participants=%+v", parts)
	}
	if parts[0].Subject != "0102030405060708" || parts[0].Team != 1 || parts[0].Matches != 2 || !parts[0].Voted {
		t.Fatalf("first participant mismatch: %+v", parts[0])
	}
	if parts[1].Subject != "0000000000000002" || parts[1].Team != 0 || parts[1].Matches != 1 || parts[1].Voted {
		t.Fatalf("second participant mismatch: %+v", parts[1])
	}

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 6 {
		t.Fatalf("expected 6 rewards events (3 join + 3 match), got %d: %v", len(got), got)
	}
	matchIDs := map[string]bool{}
	matchesCount := 0
	joinedCount := 0
	for _, ev := range got {
		switch ev["metric"] {
		case "splatfests_joined":
			joinedCount++
			keys, _ := ev["keys"].([]any)
			if len(keys) != 1 || keys[0] != "s2:9" {
				t.Fatalf("expected key s2:9, got %v", keys)
			}
		case "splatfest_matches.s2":
			matchesCount++
			matchIDs[ev["event_id"].(string)] = true
		default:
			t.Fatalf("unexpected metric %v", ev["metric"])
		}
	}
	if joinedCount != 3 || matchesCount != 3 || len(matchIDs) != 3 {
		t.Fatalf("joined=%d matches=%d uniqueMatchIDs=%d", joinedCount, matchesCount, len(matchIDs))
	}
}

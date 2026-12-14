// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"context"
	"testing"

	"github.com/openpak/switch-nex/internal/scorestore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestT99RefereeStartRoundTracksMaximusCupParticipants(t *testing.T) {
	sink := newSink(t)
	st := scorestore.NewMemory()
	env := NewEnv("tetris-99", "127.0.0.1", 23150)
	env.Match = NewMatchmakingStore()
	env.MatchmakeReferee = true
	env.Eagle = true
	env.Scores = st
	env.Rewards = sink.c

	// Create and join a gathering first so StartRound passes participant check.
	s := sampleSession()
	s.GID = 0
	_, sBody, sCode := decodeResponse(Dispatch(env, conn(101), request(ProtoMatchmakeExt, 0x06, sessionHolder(s))))
	if sCode != 0 {
		t.Fatalf("CreateMatchmakeSession err=%#x", sCode)
	}
	created, err := readSession(rmc.NewReader(sBody))
	if err != nil {
		t.Fatal(err)
	}
	gid := created.GID
	if g, ok := env.Match.get(gid); ok {
		g.participants[202] = true
	}

	// StartRound with Eagle trailing reportMode=1 and eventID=42.
	sr := rmc.NewWriter()
	sr.StructOf(0, func(w *rmc.Writer) {
		w.U32(0) // personalDataCategory
		w.U32(gid)
		w.List(2)
		w.U64(101)
		w.U64(202)
		w.U8(1)   // Eagle report mode
		w.U32(42) // Maximus Cup eventID
	})
	if _, _, code := decodeResponse(Dispatch(env, &prudplite.Connection{PID: 101}, request(ProtoMatchmakeReferee, methodRefereeStartRound, sr.Bytes()))); code != 0 {
		t.Fatalf("StartRound err=%#x", code)
	}

	ps := env.T99EventParticipants(42)
	if len(ps) != 2 || ps[0].Rounds != 1 {
		t.Fatalf("unexpected participants: %+v", ps)
	}
	evs := sink.events()
	if len(evs) != 2 || evs[0]["metric"] != "tetris99_maximus_cups_joined" {
		t.Fatalf("unexpected rewards events: %v", evs)
	}

	// Re-hydrating from durable scorestore keeps records, and ErasePIDs scrubs only erased PID.
	env2 := NewEnv("tetris-99", "127.0.0.1", 23150)
	env2.Scores = st
	if got := env2.T99EventParticipants(42); len(got) != 2 {
		t.Fatalf("restart lost T99 participants: %+v", got)
	}
	if _, err := st.ErasePIDs(context.Background(), []uint64{101}); err != nil {
		t.Fatal(err)
	}
	env2.ForgetPIDs([]uint64{101})
	if got := env2.T99EventParticipants(42); len(got) != 1 || got[0].Subject != "00000000000000ca" {
		t.Fatalf("after erase got %+v", got)
	}
}

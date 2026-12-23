package protocols

import (
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func TestMinecraftPairNativeIsolation(t *testing.T) {
	e := testEnv()
	if e.SetMinecraftPair(101, 102) == nil {
		t.Fatal("configured another title")
	}
	e.Name = "minecraft"
	if err := e.SetMinecraftPair(101, 102); err != nil {
		t.Fatal(err)
	}
	create := func(pid uint64) uint32 {
		t.Helper()
		ok, _, _ := decodeResponse(Dispatch(e, conn(pid), request(ProtoMatchmakeExt, 6, sessionHolder(sampleSession()))))
		if !ok {
			t.Fatal("create")
		}
		return e.Match.sessionsOf(pid)[0].GID
	}
	gid := create(101)
	g, _ := e.Match.get(gid)
	if worlds := e.MinecraftWorlds(); len(worlds) != 1 || !worlds[0].BridgeOnly {
		t.Fatal("missing isolation flag")
	}
	if _, ok := e.lookupGathering(gid, 101); !ok || len(e.sameVersionOpen(101)) != 1 {
		t.Fatal("host lost own room")
	}
	for _, pid := range []uint64{102, 103} {
		if len(e.sameVersionOpen(pid)) != 0 || e.canSeat(g, conn(pid)) || e.fitsRoom(g, conn(pid), g.sess, nil) {
			t.Fatal("room offered to native caller")
		}
		for _, op := range []struct {
			proto  uint16
			method uint32
		}{{ProtoMatchMaking, 0x15}, {ProtoMatchMaking, 0x0b}, {ProtoMatchmakeExt, 7}, {ProtoMatchmakeExt, 0x29}} {
			_, _, code := decodeResponse(Dispatch(e, conn(pid), request(op.proto, op.method, u32(gid))))
			if code != rmc.ResultSessionVoid {
				t.Fatalf("native %x/%x status %x", op.proto, op.method, code)
			}
		}
		for _, raw := range [][]byte{playingSessionList(e, pid, []uint64{101}), simplePlayingSessionList(e, pid, []uint64{101}), participantResultList(e, conn(pid), []uint64{101}), participantResultList(e, conn(pid), nil)} {
			if n, err := rmc.NewReader(raw).ListHeader(); err != nil || n != 0 {
				t.Fatal("room appeared in native search")
			}
		}
		if len(g.participants) != 1 {
			t.Fatal("unexpected participant")
		}
	}
	// Isolation follows the creator even if the host updates the session.
	replacement := sampleSession()
	replacement.GID = gid
	replacement.OwnerPID, replacement.HostPID = 101, 101
	Dispatch(e, conn(101), request(ProtoMatchmakeExt, 14, sessionHolder(replacement)))
	if _, ok := e.lookupGathering(gid, 103); ok {
		t.Fatal("session update removed isolation")
	}
	other := create(104)
	if _, ok := e.lookupGathering(other, 103); !ok || len(e.sameVersionOpen(103)) != 1 {
		t.Fatal("unrelated world hidden")
	}
}

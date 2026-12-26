package main

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/openpak/switch-nex/rmc"
)

func mpsSessionStruct(w *rmc.Writer, gameMode uint32, open bool, userPw string) {
	w.StructOf(0, func(w *rmc.Writer) { // Gathering base
		w.U32(0)
		w.U64(0)
		w.U64(0)
		w.U16(1)
		w.U16(4)
		w.U32(3)
		w.U32(0)
		w.U32(0)
		w.U32(0)
		w.String("")
	})
	w.StructOf(0, func(w *rmc.Writer) { // MatchmakeSession sibling
		w.U32(gameMode)
		w.List(6)
		for range 6 {
			w.U32(0)
		}
		w.Bool(open)
		w.U32(0)
		w.Buffer(nil)
		w.U32(0)
		w.U8(100)
		w.Buffer(nil)
		w.U32(0)
		w.StructOf(0, func(w *rmc.Writer) { w.List(0) })
		w.U64(0)
		w.String(userPw)
		w.U32(0)
		w.Bool(userPw != "")
		w.Bool(false)
		w.String("")
	})
}

func mpsCreateWithParamBody(gameMode uint32, open bool, userPw string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		mpsSessionStruct(w, gameMode, open, userPw)
		w.EmptyList() // additional participants
		w.U32(0)      // check gid
		w.U32(0)      // option
		w.String("")  // join message
	})
	return w.Bytes()
}

func mpsJoinWithParamBody(gid uint32, userPw string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(gid)
		w.EmptyList() // additional participants
		w.U32(0)      // check gid
		w.U32(0)      // option
		w.U8(0)       // behavior
		w.String(userPw)
		w.String("") // system password
	})
	return w.Bytes()
}

// Exercise the actual title profile over two secure connections: a second
// search arrives while the first host is still checking NAT, then that host
// opens participation. The second client must join it without searching again.
func TestMarioPartyConcurrentSearchWaitsForHost(t *testing.T) {
	auth, secure, _ := start(t, "mario-party-superstars")
	key := titleAccessKey(t, "mario-party-superstars")
	host := secureSession(t, auth, secure, key, "host")
	joiner := secureSession(t, auth, secure, key, "joiner")
	r := rmc.NewReader(sessionHolderBytes(4, 1, 0))
	_, _ = r.String()
	_, _ = r.U32()
	body, err := r.Buffer()
	if err != nil {
		t.Fatal(err)
	}
	child := 5 + int(binary.LittleEndian.Uint32(body[1:5]))
	// Child header, game mode, attribute count and the single attribute.
	body[child+5+4+4+4] = 0 // participation starts closed
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.Raw(body)
		w.List(0) // search criteria
	})
	w.List(0) // stations
	first := host.call(ProtoMatchmakeExt, 0x28, w.Bytes())
	if first.IsError {
		t.Fatalf("first search: %#x", first.ErrorCode)
	}
	count, _, err := readJoinedSession(first.Body)
	if err != nil || count != 1 {
		t.Fatalf("created room must count its host: count=%d err=%v", count, err)
	}
	gid := binary.LittleEndian.Uint32(first.Body[5:9])
	done := make(chan *rmc.RMCMessage, 1)
	go func() { done <- joiner.call(ProtoMatchmakeExt, 0x28, w.Bytes()) }()
	select {
	case <-done:
		t.Fatal("second search returned before the host opened its room")
	case <-time.After(200 * time.Millisecond):
	}
	opened := host.call(ProtoMatchmakeExt, 0x02, u32le(gid))
	if opened.IsError {
		t.Fatalf("open: %#x", opened.ErrorCode)
	}
	select {
	case second := <-done:
		if second.IsError {
			t.Fatalf("second search: %#x", second.ErrorCode)
		}
		count, _, err := readJoinedSession(second.Body)
		if err != nil || count != 2 {
			t.Fatalf("joined room must count both players: count=%d err=%v", count, err)
		}
		if got := binary.LittleEndian.Uint32(second.Body[5:9]); got != gid {
			t.Fatalf("players split into rooms %d and %d", gid, got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second search did not join the opened room")
	}
}

// Regression test (openpak/prds#780): Mario Party Superstars joins friend,
// Room ID, and invite rooms via JoinMatchmakeSessionWithParam (0x6D/0x27),
// whose client response decoder (0xc26858) parses a full MatchmakeSession
// struct and then waits for NotifyParticipate (3001) on the joiner (0xc01ae0).
// Answering 0x6D/0x27 with a bare Bool(true) caused Switch error 2306-0116.
func TestMarioPartyExplicitJoinEchoesSessionAndRecaps(t *testing.T) {
	auth, secure, _ := start(t, "mario-party-superstars")
	key := titleAccessKey(t, "mario-party-superstars")
	host := secureSessionFrom(t, auth, secure, key, "mps-host", "198.51.100.10")
	friend := secureSessionFrom(t, auth, secure, key, "mps-friend", "198.51.100.20")

	// Friend/Private room created via 0x6D/0x26 with a 4-digit passcode.
	created := host.call(ProtoMatchmakeExt, 0x26, mpsCreateWithParamBody(0x6180, false, "1234"))
	if created.IsError {
		t.Fatalf("CreateMatchmakeSessionWithParam: %#08x", created.ErrorCode|rmc.ErrorCodeBit)
	}
	hostCount, hostKey, err := readJoinedSession(created.Body)
	if err != nil {
		t.Fatalf("created session parse: %v", err)
	}
	if hostCount != 1 {
		t.Fatalf("created session ParticipationCount=%d, want 1", hostCount)
	}
	if len(hostKey) != 32 {
		t.Fatalf("created session SessionKey len=%d, want 32", len(hostKey))
	}
	gid := readSessionGID(t, created.Body)
	if resp := host.call(ProtoMatchmakeExt, 0x02, u32le(gid)); resp.IsError {
		t.Fatalf("OpenParticipation: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}

	// FindByParticipant (0x6D/0x33) discovers the friend's room.
	fbp := rmc.NewWriter()
	fbp.StructOf(0, func(w *rmc.Writer) {
		w.List(1)
		w.U64(host.pid)
	})
	found := friend.call(ProtoMatchmakeExt, 0x33, fbp.Bytes())
	if found.IsError {
		t.Fatalf("FindMatchmakeSessionByParticipant: %#08x", found.ErrorCode|rmc.ErrorCodeBit)
	}
	fr := rmc.NewReader(found.Body)
	n, err := fr.ListHeader()
	if err != nil || n != 1 {
		t.Fatalf("FindMatchmakeSessionByParticipant count=%d err=%v, want 1", n, err)
	}

	// Wrong passcode must be rejected before joining.
	badJoin := friend.call(ProtoMatchmakeExt, 0x27, mpsJoinWithParamBody(gid, "9999"))
	if !badJoin.IsError || badJoin.ErrorCode != rmc.ResultUserPasswordUnmatch {
		t.Fatalf("wrong password join: err=%v code=%#x, want ResultUserPasswordUnmatch", badJoin.IsError, badJoin.ErrorCode)
	}

	// Clear host's create push, then join with the matching passcode.
	host.pushes = nil
	friend.pushes = nil
	joined := friend.call(ProtoMatchmakeExt, 0x27, mpsJoinWithParamBody(gid, "1234"))
	if joined.IsError {
		t.Fatalf("JoinMatchmakeSessionWithParam: %#08x", joined.ErrorCode|rmc.ErrorCodeBit)
	}
	// Must return a full MatchmakeSession (not a 1-byte Bool(true)).
	gotGID := readSessionGID(t, joined.Body)
	if gotGID != gid {
		t.Fatalf("joined session gid=%d, want %d", gotGID, gid)
	}
	preJoinCount, joinKey, err := readJoinedSession(joined.Body)
	if err != nil {
		t.Fatalf("joined session parse (would be 2306-0116 on Switch): %v", err)
	}
	if preJoinCount != 1 {
		t.Fatalf("joined session pre-join ParticipationCount=%d, want 1", preJoinCount)
	}
	if !bytes.Equal(joinKey, hostKey) {
		t.Fatalf("joined session SessionKey mismatch: got %x, want %x", joinKey, hostKey)
	}

	// Joiner must receive NotifyParticipate (3001) for both itself and the host
	// so NexMatchJoinSessionJob::WaitNotification does not time out after 10 s.
	friend.call(ProtoUtility, 0x01, nil)
	var sawSelf, sawHost bool
	for _, p := range friend.pushes {
		if p.Protocol != ProtoNotification {
			continue
		}
		typ, about := pushTypeAbout(t, p)
		if typ == 3001 && about == friend.pid {
			sawSelf = true
		}
		if typ == 3001 && about == host.pid {
			sawHost = true
		}
	}
	if !sawSelf || !sawHost {
		t.Fatalf("joiner 3001 notifications: sawSelf=%v sawHost=%v (pushes=%d)", sawSelf, sawHost, len(friend.pushes))
	}
}

// Worldwide random matchmaking (GameMode=1) must not auto-join an open
// passwordless Friend/Private room (GameMode=0x6xxx).
func TestMarioPartyRandomMatchmakeSkipsFriendRoom(t *testing.T) {
	auth, secure, _ := start(t, "mario-party-superstars")
	key := titleAccessKey(t, "mario-party-superstars")
	friendHost := secureSessionFrom(t, auth, secure, key, "mps-priv", "198.51.100.30")
	randomPlayer := secureSessionFrom(t, auth, secure, key, "mps-rand", "198.51.100.31")

	created := friendHost.call(ProtoMatchmakeExt, 0x26, mpsCreateWithParamBody(0x6180, false, ""))
	if created.IsError {
		t.Fatalf("create friend room: %#08x", created.ErrorCode|rmc.ErrorCodeBit)
	}
	friendGID := readSessionGID(t, created.Body)
	if resp := friendHost.call(ProtoMatchmakeExt, 0x02, u32le(friendGID)); resp.IsError {
		t.Fatalf("open friend room: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}

	// Random searcher asks for GameMode=1.
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		mpsSessionStruct(w, 1, false, "")
		w.EmptyList() // additional participants
		w.U32(0)      // check gid
		w.U32(0)      // option
		w.String("")  // join message
		w.U16(1)      // count
		w.List(1)     // criteria
		w.StructOf(0, func(w *rmc.Writer) {
			w.List(6)
			for range 6 {
				w.String("")
			}
			w.String("1") // GameMode
		})
	})
	resp := randomPlayer.call(ProtoMatchmakeExt, 0x28, w.Bytes())
	if resp.IsError {
		t.Fatalf("random automatchmake: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	if gotGID := readSessionGID(t, resp.Body); gotGID == friendGID {
		t.Fatalf("worldwide random matchmaking auto-joined open Friend room gid=%d", friendGID)
	}
}

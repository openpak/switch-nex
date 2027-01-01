package main

import (
	"encoding/binary"
	"strconv"
	"strings"
	"testing"

	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/rmc"
)

// TestMarioPartyGetsItsSixSettings: MPS looks up keys 0-5 of index 0. An
// empty map sent it back to its menu (sweep 2026-10-10); a missing key aborts it.
func TestMarioPartyGetsItsSixSettings(t *testing.T) {
	const name = "mario-party-superstars"
	t.Setenv("MPS_INTEGER_SETTINGS", "")
	authAddr, secureAddr, _ := start(t, name)
	s := secureSession(t, authAddr, secureAddr, titleAccessKey(t, name), "player")
	resp := s.call(ProtoUtility, 0x07, u32le(0))
	if resp.IsError {
		t.Fatalf("GetIntegerSettings: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	r := rmc.NewReader(resp.Body)
	n, _ := r.ListHeader()
	got := map[uint16]uint32{}
	for range n {
		k, _ := r.U16()
		v, _ := r.U32()
		got[k] = v
	}
	want := map[uint16]uint32{0: 1000, 1: 1000, 2: 500, 3: 250, 4: 20, 5: 1}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("key %d = %d, want %d (map %v)", k, got[k], v, got)
		}
	}
}

// TestMakerTwoBootsThroughGetUsers: SMM2 now gets a prudps station (its
// CONNECT carries the ticket) and its boot GetUsers, framed as the console
// sends it, parses.
func TestMakerTwoBootsThroughGetUsers(t *testing.T) {
	const name = "super-mario-maker-2"
	authAddr, secureAddr, _ := start(t, name)
	key := titleAccessKey(t, name)
	c := dial(t, authAddr, key)
	c.login(randomName("maker"), true)
	if !strings.HasPrefix(c.stationURL, "prudps:/") {
		t.Fatalf("station %q, want prudps", c.stationURL)
	}
	s := dial(t, secureAddr, key)
	s.pid, s.ticket, s.sessionKey = c.pid, c.ticket, c.sessionKey
	s.handshake(s.secureConnectPayload(1))

	body := []byte{0, 16, 0, 0, 0, 1, 0, 0, 0}
	body = binary.LittleEndian.AppendUint64(body, s.pid)
	body = binary.LittleEndian.AppendUint32(body, 0xE284)
	resp := s.call(ProtoDataStore, 0x30, body)
	if resp.IsError {
		t.Fatalf("GetUsers: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	r := rmc.NewReader(resp.Body)
	users, _ := r.ListHeader()
	results, _ := r.ListHeader()
	code, _ := r.U32()
	if users != 0 || results != 1 || code != 0x80690004 {
		t.Fatalf("GetUsers for a new maker: users=%d results=%d code=%#x", users, results, code)
	}
}

func TestSMM2EndlessSetting(t *testing.T) {
	const name = "super-mario-maker-2"
	t.Setenv("SMM2_INTEGER_SETTINGS", "")
	authAddr, secureAddr, _ := start(t, name)
	s := secureSession(t, authAddr, secureAddr, titleAccessKey(t, name), "player")

	resp0 := s.call(ProtoUtility, 7, u32le(0))
	if resp0.IsError {
		t.Fatalf("settings 0 error: %#08x", resp0.ErrorCode|rmc.ErrorCodeBit)
	}
	r := rmc.NewReader(resp0.Body)
	n, err := r.ListHeader()
	if err != nil {
		t.Fatalf("settings 0 header: %v", err)
	}
	got := map[uint16]uint32{}
	var prev uint16
	for i := range n {
		k, err := r.U16()
		if err != nil {
			t.Fatalf("settings 0 key %d: %v", i, err)
		}
		v, err := r.U32()
		if err != nil {
			t.Fatalf("settings 0 val %d: %v", i, err)
		}
		if i > 0 && k <= prev {
			t.Fatalf("settings 0 keys not ascending: %d after %d", k, prev)
		}
		prev = k
		got[k] = v
	}
	want, _ := protocols.SMM2IntegerSettingsForPopulation(0, 1)
	if len(got) != len(want) {
		t.Fatalf("settings 0 len=%d, want %d (got %v)", len(got), len(want), got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("settings 0 key %d = %d, want %d", k, got[k], v)
		}
	}

	resp1 := s.call(ProtoUtility, 7, u32le(1))
	if resp1.IsError || string(resp1.Body) != "\x00\x00\x00\x00" {
		t.Fatalf("settings 1: err=%v body=%x", resp1.IsError, resp1.Body)
	}
}

func TestDynamicTimersKillSwitchAndOverride(t *testing.T) {
	t.Setenv("SMM2_INTEGER_SETTINGS", "")
	t.Setenv("SWITCH_NEX_DYNAMIC_TIMERS", "off")
	authAddr, secureAddr, _ := start(t, "super-mario-maker-2")
	s := secureSession(t, authAddr, secureAddr, titleAccessKey(t, "super-mario-maker-2"), "player")
	resp := s.call(ProtoUtility, 7, u32le(0))
	if resp.IsError {
		t.Fatalf("settings 0 error: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	r := rmc.NewReader(resp.Body)
	n, err := r.ListHeader()
	if err != nil {
		t.Fatalf("header: %v", err)
	}
	got := map[uint16]uint32{}
	for range n {
		k, _ := r.U16()
		v, _ := r.U32()
		got[k] = v
	}
	if got[9] != 60 {
		t.Fatalf("with SWITCH_NEX_DYNAMIC_TIMERS=off key 9 = %d, want 60", got[9])
	}
}

func smm2MatchmakeSessionStruct(w *rmc.Writer, gameMode uint32, open bool) {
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
		w.U32(gameMode)
		for range 5 {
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
		w.String("")
		w.U32(0)
		w.Bool(false)
		w.Bool(false)
		w.String("")
	})
}

func smm2CreateSessionBody(gameMode uint32) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		smm2MatchmakeSessionStruct(w, gameMode, true)
		w.EmptyList() // additional participants
		w.U32(0)      // check gid
		w.U32(0)      // option
		w.String("")  // join message
	})
	return w.Bytes()
}

func smm2AutoMatchmakeBody(gameMode uint32) []byte {
	modeStr := strconv.FormatUint(uint64(gameMode), 10)
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		smm2MatchmakeSessionStruct(w, gameMode, true)
		w.EmptyList() // additional participants
		w.U32(0)      // check gid
		w.U32(0)      // option
		w.String("")  // join message
		w.U16(1)      // count
		w.List(1)     // search criteria
		w.StructOf(0, func(w *rmc.Writer) {
			w.List(6)
			w.String(modeStr)
			for range 5 {
				w.String("")
			}
			w.String(modeStr) // game_mode
		})
	})
	return w.Bytes()
}

// TestSMM2PlayWithFriendsDiscovery verifies that a Play with Friends room
// (GameMode=3) created via CreateMatchmakeSessionWithParam (0x6D/0x26) is
// discovered by a friend via FindMatchmakeSessionByParticipant (0x6D/0x33) and
// joinable via JoinMatchmakeSessionWithParam (0x6D/0x27).
func TestSMM2PlayWithFriendsDiscovery(t *testing.T) {
	const name = "super-mario-maker-2"
	authAddr, secureAddr, _ := start(t, name)
	key := titleAccessKey(t, name)

	host := secureSessionFrom(t, authAddr, secureAddr, key, "smm2-host", "198.51.100.10")
	friend := secureSessionFrom(t, authAddr, secureAddr, key, "smm2-friend", "198.51.100.20")

	resp := host.call(ProtoMatchmakeExt, 0x26, smm2CreateSessionBody(3))
	if resp.IsError {
		t.Fatalf("CreateMatchmakeSessionWithParam: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	roomGID := readSessionGID(t, resp.Body)
	if resp := host.call(ProtoMatchmakeExt, 0x02, u32le(roomGID)); resp.IsError {
		t.Fatalf("OpenParticipation: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}

	fbp := rmc.NewWriter()
	fbp.StructOf(0, func(w *rmc.Writer) {
		w.List(1)
		w.U64(host.pid)
	})
	findResp := friend.call(ProtoMatchmakeExt, 0x33, fbp.Bytes())
	if findResp.IsError {
		t.Fatalf("FindMatchmakeSessionByParticipant: %#08x", findResp.ErrorCode|rmc.ErrorCodeBit)
	}
	fr := rmc.NewReader(findResp.Body)
	n, err := fr.ListHeader()
	if err != nil || n != 1 {
		t.Fatalf("FindMatchmakeSessionByParticipant count=%d err=%v, want 1", n, err)
	}
	_, entry, err := fr.Struct()
	if err != nil {
		t.Fatalf("FindMatchmakeSessionByParticipant entry: %v", err)
	}
	gotPID, _ := entry.U64()
	if gotPID != host.pid {
		t.Fatalf("found participant pid=%d, want host pid=%d", gotPID, host.pid)
	}
	_, gBase, err := entry.Struct()
	if err != nil {
		t.Fatalf("found session gathering: %v", err)
	}
	gotGID, _ := gBase.U32()
	gotOwner, _ := gBase.U64()
	gotHost, _ := gBase.U64()
	if gotGID != roomGID || gotOwner != host.pid || gotHost != host.pid {
		t.Fatalf("found session gid=%d owner=%d host=%d, want gid=%d pid=%d", gotGID, gotOwner, gotHost, roomGID, host.pid)
	}

	jp := rmc.NewWriter()
	jp.StructOf(0, func(w *rmc.Writer) { w.U32(roomGID) })
	if joinResp := friend.call(ProtoMatchmakeExt, 0x27, jp.Bytes()); joinResp.IsError {
		t.Fatalf("JoinMatchmakeSessionWithParam: %#08x", joinResp.ErrorCode|rmc.ErrorCodeBit)
	}
}

// TestSMM2VersusAndCoopIsolated verifies that Multiplayer Versus (GameMode=1)
// and Multiplayer Co-op (GameMode=11) stay strictly isolated in AutoMatchmake
// while players in the same mode join the same room.
func TestSMM2VersusAndCoopIsolated(t *testing.T) {
	const name = "super-mario-maker-2"
	authAddr, secureAddr, _ := start(t, name)
	key := titleAccessKey(t, name)

	vsHost := secureSessionFrom(t, authAddr, secureAddr, key, "smm2-vs1", "198.51.100.30")
	coopHost := secureSessionFrom(t, authAddr, secureAddr, key, "smm2-co1", "198.51.100.31")
	vsJoin := secureSessionFrom(t, authAddr, secureAddr, key, "smm2-vs2", "198.51.100.32")
	coopJoin := secureSessionFrom(t, authAddr, secureAddr, key, "smm2-co2", "198.51.100.33")

	r1 := vsHost.call(ProtoMatchmakeExt, 0x28, smm2AutoMatchmakeBody(1))
	if r1.IsError {
		t.Fatalf("vsHost automatch: %#08x", r1.ErrorCode|rmc.ErrorCodeBit)
	}
	vsGID := readSessionGID(t, r1.Body)
	if resp := vsHost.call(ProtoMatchmakeExt, 0x02, u32le(vsGID)); resp.IsError {
		t.Fatalf("vsHost open: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}

	r2 := coopHost.call(ProtoMatchmakeExt, 0x28, smm2AutoMatchmakeBody(11))
	if r2.IsError {
		t.Fatalf("coopHost automatch: %#08x", r2.ErrorCode|rmc.ErrorCodeBit)
	}
	coopGID := readSessionGID(t, r2.Body)
	if coopGID == vsGID {
		t.Fatalf("Co-op cross-matched into Versus room gid=%d", vsGID)
	}
	if resp := coopHost.call(ProtoMatchmakeExt, 0x02, u32le(coopGID)); resp.IsError {
		t.Fatalf("coopHost open: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}

	r3 := vsJoin.call(ProtoMatchmakeExt, 0x28, smm2AutoMatchmakeBody(1))
	if r3.IsError || readSessionGID(t, r3.Body) != vsGID {
		t.Fatalf("vsJoin gid=%d err=%v, want %d", readSessionGID(t, r3.Body), r3.IsError, vsGID)
	}
	r4 := coopJoin.call(ProtoMatchmakeExt, 0x28, smm2AutoMatchmakeBody(11))
	if r4.IsError || readSessionGID(t, r4.Body) != coopGID {
		t.Fatalf("coopJoin gid=%d err=%v, want %d", readSessionGID(t, r4.Body), r4.IsError, coopGID)
	}
}

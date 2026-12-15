package main

import (
	"encoding/binary"
	"strconv"
	"testing"
	"time"

	"github.com/openpak/switch-nex/rmc"
)

func mk8dRegisterAndReplace(t *testing.T, c *client, lan string, port, natm, natf int) {
	t.Helper()
	w := rmc.NewWriter()
	w.List(1)
	w.String("prudp:/address=" + lan + ";port=5;Pl=3;Tpt=2;natf=0;natm=0;pmp=0;sid=30;upnp=0")
	if resp := c.call(ProtoSecureConnection, 0x04, w.Bytes()); resp.IsError {
		t.Fatalf("registerEx: %#x", resp.ErrorCode)
	}
	w = rmc.NewWriter()
	w.String("prudp:/address=" + lan + ";port=5;Pl=3;Tpt=2;natf=0;natm=0;pmp=0;sid=30;upnp=0")
	w.String("prudp:/address=" + lan + ";port=" + strconv.Itoa(port) + ";CID=12345;Pl=3;Tpt=2;natf=" + strconv.Itoa(natf) + ";natm=" + strconv.Itoa(natm) + ";pmp=0;sid=30;upnp=0")
	if resp := c.call(ProtoSecureConnection, 0x07, w.Bytes()); resp.IsError {
		t.Fatalf("replaceURL: %#x", resp.ErrorCode)
	}
}

func autoMatchmakeBody(maxP uint16) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.StructOf(0, func(w *rmc.Writer) { // Gathering base
			w.U32(0)
			w.U64(0)
			w.U64(0)
			w.U16(1)
			w.U16(maxP)
			w.U32(3)
			w.U32(0)
			w.U32(0)
			w.U32(0)
			w.String("")
		})
		w.StructOf(0, func(w *rmc.Writer) { // MatchmakeSession sibling
			w.U32(1)
			w.List(6)
			for range 6 {
				w.U32(0)
			}
			w.Bool(true) // open participation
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
		w.EmptyList() // additional participants
		w.U32(0)      // check gid
		w.U32(0)      // option
		w.String("")  // join message
		w.U16(1)      // count
		w.EmptyList() // search criteria
	})
	return w.Bytes()
}

func readSessionGID(t *testing.T, body []byte) uint32 {
	t.Helper()
	if len(body) < 9 {
		t.Fatalf("session reply too short: %d bytes", len(body))
	}
	// Gathering struct header (5B) + u32 gid.
	return binary.LittleEndian.Uint32(body[5:9])
}

// TestMK8DLowNATJoinerDoesNotDisruptRoom verifies end-to-end over TLS on the
// mario-kart-8-deluxe profile that:
//   - StationURL natm/natf (including Switch Pia's natf=34 flag bit) classifies
//     MK8D peers without needing ReportNATProperties.
//   - Compatible NAT B peers auto-match into the same room.
//   - A strict/low-NAT (NAT D, natm=2;natf=34) player is kept out of the NAT B
//     room on both AutoMatchmake and explicit JoinMatchmakeSessionWithParam,
//     leaving the room undisturbed with zero Participate pushes about them.
//   - Two strict-NAT consoles on the same household LAN can still join each other.
func TestMK8DLowNATJoinerDoesNotDisruptRoom(t *testing.T) {
	authAddr, secureAddr, _ := start(t, "mario-kart-8-deluxe")
	key := titleAccessKey(t, "mario-kart-8-deluxe")

	host := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-host", "198.51.100.10")
	natBPeer := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-natb", "198.51.100.20")
	lowNAT := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-natd", "198.51.100.30")

	mk8dRegisterAndReplace(t, host, "192.168.1.10", 12001, 1, 34)     // NAT B
	mk8dRegisterAndReplace(t, natBPeer, "192.168.2.10", 12002, 1, 34) // NAT B
	mk8dRegisterAndReplace(t, lowNAT, "192.168.3.10", 12003, 2, 34)   // NAT D

	// Host creates room via AutoMatchmakeWithParamPostpone and opens it.
	resp := host.call(ProtoMatchmakeExt, 0x28, autoMatchmakeBody(12))
	if resp.IsError {
		t.Fatalf("host automatchmake: %#x", resp.ErrorCode)
	}
	roomGID := readSessionGID(t, resp.Body)
	if resp := host.call(ProtoMatchmakeExt, 0x02, u32le(roomGID)); resp.IsError {
		t.Fatalf("open participation: %#x", resp.ErrorCode)
	}

	// Second NAT B player joins the same room.
	resp = natBPeer.call(ProtoMatchmakeExt, 0x28, autoMatchmakeBody(12))
	if resp.IsError {
		t.Fatalf("natBPeer automatchmake: %#x", resp.ErrorCode)
	}
	if got := readSessionGID(t, resp.Body); got != roomGID {
		t.Fatalf("NAT B peer landed in gid=%d, want host's gid=%d", got, roomGID)
	}

	// Drain host notifications from the legitimate join.
	time.Sleep(50 * time.Millisecond)
	host.call(ProtoUtility, 0x01, nil)
	host.pushes = nil

	// Low-NAT player auto-matches: must open its own room instead of breaking roomGID.
	resp = lowNAT.call(ProtoMatchmakeExt, 0x28, autoMatchmakeBody(12))
	if resp.IsError {
		t.Fatalf("lowNAT automatchmake: %#x", resp.ErrorCode)
	}
	if got := readSessionGID(t, resp.Body); got == roomGID {
		t.Fatalf("low-NAT player was auto-matched into incompatible NAT B room gid=%d", roomGID)
	}

	// Low-NAT player explicitly tries to join the NAT B room (friend/code join 0x6D/0x27).
	param := rmc.NewWriter()
	param.StructOf(0, func(w *rmc.Writer) { w.U32(roomGID) })
	resp = lowNAT.call(ProtoMatchmakeExt, 0x27, param.Bytes())
	if !resp.IsError || resp.ErrorCode != rmc.ResultSessionVoid {
		t.Fatalf("low-NAT explicit join: isErr=%v code=%#x, want SessionVoid", resp.IsError, resp.ErrorCode)
	}

	// Host must not have received any Participate notification about lowNAT.
	time.Sleep(50 * time.Millisecond)
	host.call(ProtoUtility, 0x01, nil)
	for _, p := range host.pushes {
		if p.Protocol == ProtoNotification {
			typ, about := pushTypeAbout(t, p)
			if about == lowNAT.pid {
				t.Fatalf("host received notification type=%d about refused low-NAT player", typ)
			}
		}
	}

	// Same-household LAN exception: two strict-NAT consoles behind one CGNAT
	// uplink on the same /24 LAN can still join each other's room directly.
	lanA := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-lana", "203.0.113.55")
	lanB := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-lanb", "203.0.113.55")
	mk8dRegisterAndReplace(t, lanA, "192.168.50.10", 13001, 2, 34)
	mk8dRegisterAndReplace(t, lanB, "192.168.50.11", 13002, 2, 34)

	resp = lanA.call(ProtoMatchmakeExt, 0x06, sessionHolderBytes(12, 3, 1))
	if resp.IsError {
		t.Fatalf("lanA create: %#x", resp.ErrorCode)
	}
	lanGID := readSessionGID(t, resp.Body)
	param = rmc.NewWriter()
	param.StructOf(0, func(w *rmc.Writer) { w.U32(lanGID) })
	if resp := lanB.call(ProtoMatchmakeExt, 0x27, param.Bytes()); resp.IsError {
		t.Fatalf("same-LAN strict peer join refused: %#x", resp.ErrorCode)
	}
}

// TestMK8DReconnectClearsStaleStrictNAT verifies that a player who previously
// connected on strict NAT (NAT D) and later reconnects on a compatible network
// (NAT B) can auto-match into an active NAT B room even when AutoMatchmake
// arrives after RegisterEx(natm=0;natf=0) and before ReplaceURL.
func TestMK8DReconnectClearsStaleStrictNAT(t *testing.T) {
	authAddr, secureAddr, _ := start(t, "mario-kart-8-deluxe")
	key := titleAccessKey(t, "mario-kart-8-deluxe")

	host := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-host-reconn", "198.51.100.10")
	mk8dRegisterAndReplace(t, host, "192.168.1.10", 12001, 1, 34) // NAT B

	resp := host.call(ProtoMatchmakeExt, 0x28, autoMatchmakeBody(12))
	if resp.IsError {
		t.Fatalf("host automatchmake: %#x", resp.ErrorCode)
	}
	roomGID := readSessionGID(t, resp.Body)
	if resp := host.call(ProtoMatchmakeExt, 0x02, u32le(roomGID)); resp.IsError {
		t.Fatalf("open participation: %#x", resp.ErrorCode)
	}

	// Player initially connects on strict NAT (e.g. mobile hotspot) and disconnects.
	first := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-roamer", "198.51.100.40")
	mk8dRegisterAndReplace(t, first, "172.20.10.2", 12004, 2, 34) // NAT D
	first.conn.Close()
	time.Sleep(50 * time.Millisecond)

	// Player reconnects from home Wi-Fi: RegisterEx sends (0,0), then AutoMatchmake
	// runs before ReplaceURL arrives. Stale strict NAT must not strand them alone.
	second := secureSessionFrom(t, authAddr, secureAddr, key, "mk8-roamer", "198.51.100.41")
	w := rmc.NewWriter()
	w.List(1)
	w.String("prudp:/address=192.168.4.20;port=5;Pl=3;Tpt=2;natf=0;natm=0;pmp=0;sid=30;upnp=0")
	if resp := second.call(ProtoSecureConnection, 0x04, w.Bytes()); resp.IsError {
		t.Fatalf("reconnect registerEx: %#x", resp.ErrorCode)
	}
	resp = second.call(ProtoMatchmakeExt, 0x28, autoMatchmakeBody(12))
	if resp.IsError {
		t.Fatalf("reconnect automatchmake: %#x", resp.ErrorCode)
	}
	if got := readSessionGID(t, resp.Body); got != roomGID {
		t.Fatalf("reconnected player landed in gid=%d, want host's gid=%d", got, roomGID)
	}

	// ReplaceURL now reports NAT B and GetSessionURLs succeeds without eviction.
	w = rmc.NewWriter()
	w.String("prudp:/address=192.168.4.20;port=5;Pl=3;Tpt=2;natf=0;natm=0;pmp=0;sid=30;upnp=0")
	w.String("prudp:/address=192.168.4.20;port=12005;CID=12346;Pl=3;Tpt=2;natf=34;natm=1;pmp=0;sid=30;upnp=0")
	if resp := second.call(ProtoSecureConnection, 0x07, w.Bytes()); resp.IsError {
		t.Fatalf("reconnect replaceURL: %#x", resp.ErrorCode)
	}
	if resp := second.call(ProtoMatchMaking, 0x29, u32le(roomGID)); resp.IsError {
		t.Fatalf("reconnect GetSessionURLs: %#x", resp.ErrorCode)
	}
}

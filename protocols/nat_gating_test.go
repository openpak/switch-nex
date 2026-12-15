package protocols

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func registerBody(stations ...string) []byte {
	w := rmc.NewWriter()
	w.List(len(stations))
	for _, s := range stations {
		w.String(s)
	}
	return w.Bytes()
}

func replaceBody(oldURL, newURL string) []byte {
	w := rmc.NewWriter()
	w.String(oldURL)
	w.String(newURL)
	return w.Bytes()
}

func joinWithParamBody(gid uint32) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) { w.U32(gid) })
	return w.Bytes()
}

func natPropsBody(mapping, filtering, rtt uint32) []byte {
	w := rmc.NewWriter()
	w.U32(mapping)
	w.U32(filtering)
	w.U32(rtt)
	return w.Bytes()
}

func probeBody(target, self string) []byte {
	w := rmc.NewWriter()
	w.List(1)
	w.String(target)
	w.String(self)
	return w.Bytes()
}

func TestClassifyNATFlagEncodedAndUnreported(t *testing.T) {
	cases := []struct {
		m, f uint32
		want natClass
	}{
		{0, 0, natUnknown},
		{0, 1, natUnknown},
		{1, 0, natUnknown},
		{0, 2, natModerate},
		{0, 34, natModerate},
		{1, 1, natOpen},
		{1, 17, natOpen}, // 0x11
		{1, 33, natOpen}, // 0x21: Switch Pia flag + EIF (NAT A)
		{1, 2, natModerate},
		{1, 34, natModerate}, // 0x22: Switch Pia flag + PDF (NAT B)
		{2, 0, natStrict},
		{2, 1, natStrict},
		{2, 2, natStrict},
		{2, 33, natStrict},
		{2, 34, natStrict},
		{3, 2, natStrict},
	}
	for _, tc := range cases {
		if got := classifyNAT(tc.m, tc.f); got != tc.want {
			t.Errorf("classifyNAT(%d, %d) = %v, want %v", tc.m, tc.f, got, tc.want)
		}
	}
}

func TestNATLearnedFromStationURLsAndPreservedAcrossZeroReport(t *testing.T) {
	env := testEnv()
	c := conn(101)
	c.ID = 10

	// Initial RegisterEx has natm=0;natf=0 -> stays unknown.
	Dispatch(env, c, request(ProtoSecureConnection, 0x04, registerBody(
		"prudp:/address=10.0.0.10;port=1;natf=0;natm=0;sid=15",
	)))
	if got := env.nat.get(c.PID); got != natUnknown {
		t.Fatalf("after zero RegisterEx: got %v, want unknown", got)
	}

	// ReplaceURL carries Switch Pia NAT B (natm=1;natf=34).
	Dispatch(env, c, request(ProtoSecureConnection, 0x07, replaceBody(
		"prudp:/address=10.0.0.10;port=1;natf=0;natm=0;sid=15",
		"prudp:/address=10.0.0.10;port=12068;CID=1;natf=34;natm=1;sid=15",
	)))
	if got := env.nat.get(c.PID); got != natModerate {
		t.Fatalf("after ReplaceURL natm=1 natf=34: got %v, want moderate", got)
	}

	// An unclassified ReportNATProperties(0, 0) must not erase the known class.
	Dispatch(env, c, request(ProtoNatTraversal, 0x05, natPropsBody(0, 0, 25)))
	if got := env.nat.get(c.PID); got != natModerate {
		t.Fatalf("after ReportNATProperties(0,0): got %v, want moderate", got)
	}

	// A new ReplaceURL with NAT A (natm=1;natf=33) updates the class to open.
	Dispatch(env, c, request(ProtoSecureConnection, 0x07, replaceBody(
		"prudp:/address=10.0.0.10;port=12068;CID=1;natf=34;natm=1;sid=15",
		"prudp:/address=10.0.0.10;port=12068;CID=1;natf=33;natm=1;sid=15",
	)))
	if got := env.nat.get(c.PID); got != natOpen {
		t.Fatalf("after ReplaceURL natm=1 natf=33: got %v, want open", got)
	}

	// RequestProbeInitiationExt self URL also updates the class.
	Dispatch(env, c, request(ProtoNatTraversal, 0x03, probeBody(
		"prudp:/address=10.0.0.20;port=12069;PID=202",
		"prudp:/address=10.0.0.10;port=12068;PID=101;natm=2;natf=34",
	)))
	if got := env.nat.get(c.PID); got != natStrict {
		t.Fatalf("after probe natm=2 natf=34: got %v, want strict", got)
	}
}

func TestDirectJoinAndParticipateRefuseIncompatibleNATWithoutDisruptingRoom(t *testing.T) {
	env := testEnv()
	env.FinalizeCreateSession = true
	env.JoinEchoSession = true

	host := conn(101)
	openPeer := conn(102)
	strictPeer := conn(103)

	// Host has NAT B via ReplaceURL; openPeer has NAT A; strictPeer has NAT D.
	Dispatch(env, host, request(ProtoSecureConnection, 0x07, replaceBody(
		"prudp:/address=10.0.0.1;port=1;natf=0;natm=0",
		"prudp:/address=10.0.0.1;port=10001;CID=1;natf=34;natm=1",
	)))
	Dispatch(env, openPeer, request(ProtoSecureConnection, 0x07, replaceBody(
		"prudp:/address=10.0.0.2;port=1;natf=0;natm=0",
		"prudp:/address=10.0.0.2;port=10002;CID=2;natf=33;natm=1",
	)))
	Dispatch(env, strictPeer, request(ProtoSecureConnection, 0x07, replaceBody(
		"prudp:/address=10.0.0.3;port=1;natf=0;natm=0",
		"prudp:/address=10.0.0.3;port=10003;CID=3;natf=34;natm=2",
	)))

	// Host creates room and openPeer joins it.
	resp := Dispatch(env, host, request(ProtoMatchmakeExt, 0x06, sessionHolder(&Session{MaxParticipants: 12})))
	_, body, code := decodeResponse(resp)
	if code != 0 {
		t.Fatalf("host create: %#x", code)
	}
	created, err := readSession(rmc.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	gid := created.GID

	if _, _, code := decodeResponse(Dispatch(env, openPeer, request(ProtoMatchmakeExt, 0x27, joinWithParamBody(gid)))); code != 0 {
		t.Fatalf("openPeer join failed: %#x", code)
	}

	// Strict peer creates its own solo room first to verify a refused join does not evict it.
	resp = Dispatch(env, strictPeer, request(ProtoMatchmakeExt, 0x06, sessionHolder(&Session{MaxParticipants: 12})))
	_, body, code = decodeResponse(resp)
	if code != 0 {
		t.Fatalf("strictPeer solo create: %#x", code)
	}
	solo, _ := readSession(rmc.NewReader(body))

	var pushed []notificationEvent
	env.sent = func(pid uint64, ev notificationEvent) { pushed = append(pushed, ev) }

	for _, tc := range []struct {
		name   string
		proto  uint16
		method uint32
		body   []byte
	}{
		{"JoinMatchmakeSession", ProtoMatchmakeExt, 0x07, u32(gid)},
		{"JoinMatchmakeSessionEx", ProtoMatchmakeExt, 0x1E, u32(gid)},
		{"JoinMatchmakeSessionWithParam", ProtoMatchmakeExt, 0x27, joinWithParamBody(gid)},
		{"Participate", ProtoMatchMaking, 0x0B, u32(gid)},
	} {
		_, _, code := decodeResponse(Dispatch(env, strictPeer, request(tc.proto, tc.method, tc.body)))
		if code != rmc.ResultSessionVoid {
			t.Errorf("%s: got err %#x, want SessionVoid (%#x)", tc.name, code, rmc.ResultSessionVoid)
		}
	}

	if len(pushed) != 0 {
		t.Fatalf("refused strict joins pushed %d notification(s) to the room", len(pushed))
	}
	g, ok := env.Match.get(gid)
	if !ok || g.participants[strictPeer.PID] || g.sess.ParticipationCount != 2 {
		t.Fatalf("room mutated by refused strict join: ok=%v strict=%v count=%d", ok, g.participants[strictPeer.PID], g.sess.ParticipationCount)
	}
	if _, ok := env.Match.get(solo.GID); !ok {
		t.Fatal("refused strict join evicted caller from its own existing room")
	}

	// A room whose only members are open (NAT A) still admits the strict peer.
	resp = Dispatch(env, openPeer, request(ProtoMatchmakeExt, 0x06, sessionHolder(&Session{MaxParticipants: 12})))
	_, body, _ = decodeResponse(resp)
	openRoom, _ := readSession(rmc.NewReader(body))
	if _, _, code := decodeResponse(Dispatch(env, strictPeer, request(ProtoMatchmakeExt, 0x27, joinWithParamBody(openRoom.GID)))); code != 0 {
		t.Fatalf("strict peer refused from open-only room: %#x", code)
	}

	// Eagle titles relay gameplay via server and are never NAT-gated.
	eagle := testEnv()
	eagle.Eagle = true
	eagle.nat.put(101, natModerate)
	eagle.nat.put(103, natStrict)
	resp = Dispatch(eagle, host, request(ProtoMatchmakeExt, 0x06, sessionHolder(&Session{MaxParticipants: 35})))
	_, body, _ = decodeResponse(resp)
	eg, _ := readSession(rmc.NewReader(body))
	if _, _, code := decodeResponse(Dispatch(eagle, strictPeer, request(ProtoMatchmakeExt, 0x27, joinWithParamBody(eg.GID)))); code != 0 {
		t.Fatalf("eagle join refused for strict NAT: %#x", code)
	}
}

func TestPostJoinReplaceURLIncompatibleNATEvictedBeforeP2P(t *testing.T) {
	for _, tc := range []struct {
		name   string
		method uint32
	}{
		{"GetSessionURLs", 0x29},
		{"GetParticipantsURLs", 0x10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := testEnv()
			env.FinalizeCreateSession = true
			env.JoinEchoSession = true

			host := conn(101)
			joiner := conn(202)
			Dispatch(env, host, request(ProtoSecureConnection, 0x07, replaceBody(
				"prudp:/address=10.0.0.1;port=1;natf=0;natm=0",
				"prudp:/address=10.0.0.1;port=10001;CID=1;natf=34;natm=1",
			)))

			resp := Dispatch(env, host, request(ProtoMatchmakeExt, 0x06, sessionHolder(&Session{MaxParticipants: 12})))
			_, body, _ := decodeResponse(resp)
			created, _ := readSession(rmc.NewReader(body))
			gid := created.GID

			// Joiner connects fresh (natUnknown) and joins before its ReplaceURL arrives.
			if _, _, code := decodeResponse(Dispatch(env, joiner, request(ProtoMatchmakeExt, 0x27, joinWithParamBody(gid)))); code != 0 {
				t.Fatalf("initial unknown-NAT join failed: %#x", code)
			}

			// Joiner's ReplaceURL now reveals strict NAT (natm=2;natf=34).
			Dispatch(env, joiner, request(ProtoSecureConnection, 0x07, replaceBody(
				"prudp:/address=10.0.0.2;port=1;natf=0;natm=0",
				"prudp:/address=10.0.0.2;port=10002;CID=2;natf=34;natm=2",
			)))

			var hostEvents []uint32
			env.sent = func(pid uint64, ev notificationEvent) {
				if pid == host.PID {
					hostEvents = append(hostEvents, ev.Type)
				}
			}

			// Before P2P URLs are handed out, the incompatible joiner is evicted cleanly.
			_, _, code := decodeResponse(Dispatch(env, joiner, request(ProtoMatchMaking, tc.method, u32(gid))))
			if code != rmc.ResultSessionVoid {
				t.Fatalf("%s: got %#x, want SessionVoid", tc.name, code)
			}
			g, ok := env.Match.get(gid)
			if !ok {
				t.Fatal("host room disappeared after evicting incompatible joiner")
			}
			if g.participants[joiner.PID] || g.sess.ParticipationCount != 1 {
				t.Fatalf("joiner still seated after eviction: seated=%v count=%d", g.participants[joiner.PID], g.sess.ParticipationCount)
			}
			if len(hostEvents) != 1 || hostEvents[0] != NotifyEndParticipation {
				t.Fatalf("host notifications = %v, want [%d]", hostEvents, NotifyEndParticipation)
			}

			// Host itself calling the URL method is never evicted.
			if _, _, code := decodeResponse(Dispatch(env, host, request(ProtoMatchMaking, tc.method, u32(gid)))); code != 0 {
				t.Fatalf("host %s failed: %#x", tc.name, code)
			}
		})
	}
}

func TestUnregisterAndDeleteGatheringRequireOwnership(t *testing.T) {
	env := leaveEnv()
	gid := mustCreate(t, env, 100)
	mustJoin(t, env, 200, gid)

	var hostEvents []uint32
	env.sent = func(pid uint64, ev notificationEvent) {
		if pid == 100 {
			hostEvents = append(hostEvents, ev.Type)
		}
	}

	// Non-owner UnregisterGathering and DeleteGathering must be refused.
	for _, method := range []uint32{0x02, 0x21} {
		_, _, code := decodeResponse(Dispatch(env, conn(200), request(ProtoMatchMaking, method, u32(gid))))
		if code != rmc.ResultPermissionDenied {
			t.Fatalf("non-owner method %#x: got %#x, want PermissionDenied", method, code)
		}
	}

	// Non-owner UnregisterGatherings skips gatherings it does not own.
	list := rmc.NewWriter()
	list.List(1)
	list.U32(gid)
	Dispatch(env, conn(200), request(ProtoMatchMaking, 0x03, list.Bytes()))

	if _, ok := env.Match.get(gid); !ok {
		t.Fatal("non-owner tore down the gathering")
	}
	if len(hostEvents) != 0 {
		t.Fatalf("host received %v after non-owner unregister attempts", hostEvents)
	}

	// Owner can still unregister its own gathering.
	_, _, code := decodeResponse(Dispatch(env, conn(100), request(ProtoMatchMaking, 0x02, u32(gid))))
	if code != 0 {
		t.Fatalf("owner unregister failed: %#x", code)
	}
	if _, ok := env.Match.get(gid); ok {
		t.Fatal("gathering survived owner unregister")
	}
}

func TestNATResetOnDisconnectAndNewConnectionRegister(t *testing.T) {
	env := testEnv()
	c1 := conn(301)
	c1.ID = 10

	// Session 1 learns strict NAT (NAT D).
	Dispatch(env, c1, request(ProtoSecureConnection, 0x04, registerBody(
		"prudp:/address=10.0.0.10;port=1;natf=0;natm=0;sid=15",
	)))
	Dispatch(env, c1, request(ProtoSecureConnection, 0x07, replaceBody(
		"prudp:/address=10.0.0.10;port=1;natf=0;natm=0;sid=15",
		"prudp:/address=10.0.0.10;port=12068;CID=1;natf=34;natm=2;sid=15",
	)))
	if got := env.nat.get(c1.PID); got != natStrict {
		t.Fatalf("session 1 NAT = %v, want strict", got)
	}

	// Disconnect clears the NAT class so a later reconnect on another network starts fresh.
	env.Disconnected(c1.PID)
	if got := env.nat.get(c1.PID); got != natUnknown {
		t.Fatalf("after disconnect NAT = %v, want unknown", got)
	}

	// Simulate reconnect before the old socket's disconnect fires: stale strict NAT is still stored.
	env.nat.put(c1.PID, natStrict)
	c2 := conn(301)
	c2.ID = 11
	Dispatch(env, c2, request(ProtoSecureConnection, 0x04, registerBody(
		"prudp:/address=192.168.1.20;port=1;natf=0;natm=0;sid=15",
	)))
	if got := env.nat.get(c2.PID); got != natUnknown {
		t.Fatalf("after fresh connection RegisterEx NAT = %v, want unknown", got)
	}

	// ReplaceURL on c2 learns NAT B; a repeat RegisterEx on the same connection keeps it.
	Dispatch(env, c2, request(ProtoSecureConnection, 0x07, replaceBody(
		"prudp:/address=192.168.1.20;port=1;natf=0;natm=0;sid=15",
		"prudp:/address=192.168.1.20;port=12069;CID=2;natf=34;natm=1;sid=15",
	)))
	Dispatch(env, c2, request(ProtoSecureConnection, 0x04, registerBody(
		"prudp:/address=192.168.1.20;port=1;natf=0;natm=0;sid=15",
	)))
	if got := env.nat.get(c2.PID); got != natModerate {
		t.Fatalf("after same-connection repeat RegisterEx NAT = %v, want moderate", got)
	}
}

func TestAutoMatchmakeLogsIncompatibleNATSkip(t *testing.T) {
	env := testEnv()
	env.FinalizeCreateSession = true
	env.ForceOpenParticipation = true

	host := conn(401)
	strict := conn(402)
	env.nat.put(host.PID, natModerate)
	env.nat.put(strict.PID, natStrict)

	autoMatchmake(env, host, request(ProtoMatchmakeExt, 0x28, nil), &Session{MaxParticipants: 12, OpenParticipation: true}, nil)
	hostGID := env.Match.sessionsOf(host.PID)[0].GID

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prevOut) })

	autoMatchmake(env, strict, request(ProtoMatchmakeExt, 0x28, nil), &Session{MaxParticipants: 12, OpenParticipation: true}, nil)

	strictSessions := env.Match.sessionsOf(strict.PID)
	if len(strictSessions) != 1 || strictSessions[0].GID == hostGID {
		t.Fatalf("strict peer sessions = %+v, want separate room from gid=%d", strictSessions, hostGID)
	}
	logs := buf.String()
	want := "skipped for pid="
	if !strings.Contains(logs, want) || !strings.Contains(logs, "(incompatible NAT strict)") {
		t.Fatalf("expected incompatible NAT skip log, got:\n%s", logs)
	}
}

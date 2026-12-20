package protocols

import (
	"testing"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func createParamBody(s *Session) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		s.write(w)
	})
	return w.Bytes()
}

func joinWithParamFullBody(gid uint32, userPw, sysPw string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(gid)
		w.EmptyList() // AdditionalParticipants
		w.U32(0)      // GIDForParticipationCheck
		w.U32(0)      // JoinMatchmakeSessionOption
		w.U8(0)       // JoinMatchmakeSessionBehavior
		w.String(userPw)
		w.String(sysPw)
		w.String("") // JoinMessage
		w.U16(1)     // ParticipationCount
		w.U16(0)     // ExtraParticipants
		w.StructOf(0, func(w *rmc.Writer) {
			w.EmptyList() // BlockListParam
		})
	})
	return w.Bytes()
}

func updatePartPasswordBody(gid uint32, password string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(gid)
		w.U32(0x0100) // UserPassword flag
		w.EmptyList() // Attributes
		w.Bool(true)  // OpenParticipation
		w.Buffer(nil) // ApplicationBuffer
		w.U8(0)       // ProgressScore
		writeStringVariantMap(w, nil)
		w.U64(0)          // StartedTime
		w.String(password)
		w.U32(0)     // GameMode
		w.String("") // Description
		w.U16(0)     // MinParticipants
		w.U16(0)     // MaxParticipants
		w.U32(0)     // MatchmakeSystemType
		w.U32(0)     // ParticipationPolicy
		w.U32(0)     // PolicyArgument
		w.String("") // CodeWord
	})
	return w.Bytes()
}

func TestPrivateBattleUserPasswordAndCapacity(t *testing.T) {
	env := NewEnv("splatoon-2", "10.0.0.1", 22320)
	env.Match = NewMatchmakingStore()
	env.FinalizeCreateSession = true
	env.JoinEchoSession = true
	env.JoinRecapParticipate = true
	env.FindByParticipant = true
	env.SanitizeDetailFind = true

	host := conn(0x100000001)
	guest1 := conn(0x100000002)
	guest2 := conn(0x100000003)

	s := sampleSession()
	s.GID = 0
	s.MaxParticipants = 2
	s.OpenParticipation = true
	s.UserPassword = "1234"
	s.UserPasswordEnabled = false // client may omit bool; server must sync it

	resp := Dispatch(env, host, request(ProtoMatchmakeExt, 0x26, createParamBody(s)))
	ok, body, errCode := decodeResponse(resp)
	if !ok || errCode != 0 {
		t.Fatalf("create failed: ok=%v err=%#x", ok, errCode)
	}
	created, err := readSession(rmc.NewReader(body))
	if err != nil {
		t.Fatalf("read created session: %v", err)
	}
	if !created.UserPasswordEnabled {
		t.Fatal("UserPasswordEnabled should be true when UserPassword is set")
	}

	// Non-participant detail lookup scrubs UserPassword while advertising UserPasswordEnabled.
	resp = Dispatch(env, guest1, request(ProtoMatchmakeExt, 0x29, u32(created.GID)))
	ok, body, errCode = decodeResponse(resp)
	if !ok || errCode != 0 {
		t.Fatalf("detail find failed: ok=%v err=%#x", ok, errCode)
	}
	detail, err := readSession(rmc.NewReader(body))
	if err != nil {
		t.Fatalf("read detail session: %v", err)
	}
	if detail.UserPassword != "" || !detail.UserPasswordEnabled {
		t.Fatalf("detail password state: pw=%q enabled=%v", detail.UserPassword, detail.UserPasswordEnabled)
	}

	// Wrong passcode -> MatchmakeSessionUserPasswordUnmatch.
	resp = Dispatch(env, guest1, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(created.GID, "9999", "")))
	if _, _, code := decodeResponse(resp); code != rmc.ResultUserPasswordUnmatch {
		t.Fatalf("wrong passcode: got %#x, want %#x", code, rmc.ResultUserPasswordUnmatch)
	}

	// Correct passcode -> joins cleanly.
	resp = Dispatch(env, guest1, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(created.GID, "1234", "")))
	if ok, _, code := decodeResponse(resp); !ok || code != 0 {
		t.Fatalf("right passcode failed: ok=%v code=%#x", ok, code)
	}

	// Third player into a max=2 room -> SessionFull.
	resp = Dispatch(env, guest2, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(created.GID, "1234", "")))
	if _, _, code := decodeResponse(resp); code != rmc.ResultSessionFull {
		t.Fatalf("full session: got %#x, want %#x", code, rmc.ResultSessionFull)
	}

	// Clearing password via 0x2C updates UserPasswordEnabled to false.
	resp = Dispatch(env, host, request(ProtoMatchmakeExt, 0x2C, updatePartPasswordBody(created.GID, "")))
	if ok, _, code := decodeResponse(resp); !ok || code != 0 {
		t.Fatalf("update part failed: ok=%v code=%#x", ok, code)
	}
	g, _ := env.Match.get(created.GID)
	if g.sess.UserPassword != "" || g.sess.UserPasswordEnabled {
		t.Fatalf("after password clear: pw=%q enabled=%v", g.sess.UserPassword, g.sess.UserPasswordEnabled)
	}
}

func TestPrivateBattleSystemPassword(t *testing.T) {
	env := testEnv()
	env.JoinEchoSession = true
	host := conn(500)
	guest := conn(501)

	s := sampleSession()
	s.GID = 0
	s.MaxParticipants = 8
	s.UserPassword = ""
	resp := Dispatch(env, host, request(ProtoMatchmakeExt, 0x26, createParamBody(s)))
	_, body, errCode := decodeResponse(resp)
	if errCode != 0 {
		t.Fatalf("create failed: %#x", errCode)
	}
	created, err := readSession(rmc.NewReader(body))
	if err != nil {
		t.Fatalf("read created: %v", err)
	}

	// Non-owner cannot generate system password.
	resp = Dispatch(env, guest, request(ProtoMatchmakeExt, 0x24, u32(created.GID)))
	if _, _, code := decodeResponse(resp); code != rmc.ResultPermissionDenied {
		t.Fatalf("non-owner 0x24: got %#x, want PermissionDenied", code)
	}

	// Owner generates system password.
	resp = Dispatch(env, host, request(ProtoMatchmakeExt, 0x24, u32(created.GID)))
	ok, body, errCode := decodeResponse(resp)
	if !ok || errCode != 0 {
		t.Fatalf("owner 0x24 failed: ok=%v err=%#x", ok, errCode)
	}
	sysPw, err := rmc.NewReader(body).String()
	if err != nil || sysPw == "" {
		t.Fatalf("system password=%q err=%v", sysPw, err)
	}

	// Wrong system password -> MatchmakeSessionSystemPasswordUnmatch.
	resp = Dispatch(env, guest, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(created.GID, "", "wrong")))
	if _, _, code := decodeResponse(resp); code != rmc.ResultSystemPasswordUnmatch {
		t.Fatalf("wrong system pw: got %#x, want %#x", code, rmc.ResultSystemPasswordUnmatch)
	}

	// Correct system password -> joins.
	resp = Dispatch(env, guest, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(created.GID, "", sysPw)))
	if ok, _, code := decodeResponse(resp); !ok || code != 0 {
		t.Fatalf("right system pw failed: ok=%v code=%#x", ok, code)
	}

	// Clear system password via 0x25.
	resp = Dispatch(env, host, request(ProtoMatchmakeExt, 0x25, u32(created.GID)))
	if ok, _, code := decodeResponse(resp); !ok || code != 0 {
		t.Fatalf("0x25 failed: ok=%v code=%#x", ok, code)
	}
	g, _ := env.Match.get(created.GID)
	if g.sess.SystemPasswordEnabled || g.systemPassword != "" {
		t.Fatalf("system password still set after 0x25")
	}
}

func TestFindByOwnerU64AndParticipantPIDs(t *testing.T) {
	env := testEnv()
	env.FindByParticipant = true
	env.JoinEchoSession = true

	host := conn(0x1_0000_0001)
	friendA := conn(0x1_0000_0002)
	friendB := conn(0x1_0000_0003)
	querier := conn(0x1_0000_0004)

	s := sampleSession()
	s.GID = 0
	s.MaxParticipants = 10
	s.UserPassword = ""
	resp := Dispatch(env, host, request(ProtoMatchmakeExt, 0x26, createParamBody(s)))
	_, body, errCode := decodeResponse(resp)
	if errCode != 0 {
		t.Fatalf("create failed: %#x", errCode)
	}
	created, _ := readSession(rmc.NewReader(body))

	for _, f := range []*prudplite.Connection{friendA, friendB} {
		if ok, _, code := decodeResponse(Dispatch(env, f, request(ProtoMatchmakeExt, 0x27, joinWithParamFullBody(created.GID, "", "")))); !ok || code != 0 {
			t.Fatalf("friend %d join failed: ok=%v code=%#x", f.PID, ok, code)
		}
	}

	// 0x32 FindMatchmakeSessionByOwner takes u64 owner PID (high 32 bits non-zero).
	w := rmc.NewWriter()
	w.U64(host.PID)
	w.StructOf(1, func(w *rmc.Writer) {
		w.U32(0)
		w.U32(10)
	})
	resp = Dispatch(env, querier, request(ProtoMatchmakeExt, 0x32, w.Bytes()))
	ok, body, errCode := decodeResponse(resp)
	if !ok || errCode != 0 {
		t.Fatalf("0x32 failed: ok=%v err=%#x", ok, errCode)
	}
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil || n != 1 {
		t.Fatalf("0x32 count=%d err=%v, want 1", n, err)
	}
	ownedSess, err := readSession(r)
	if err != nil || ownedSess.GID != created.GID {
		t.Fatalf("0x32 sess=%+v err=%v", ownedSess, err)
	}
	if len(ownedSess.SessionKey) != 0 {
		t.Fatal("0x32 leaked SessionKey to non-participant")
	}

	// 0x33 FindMatchmakeSessionByParticipant returns one entry per queried friend with that friend's PID.
	resp = Dispatch(env, querier, request(ProtoMatchmakeExt, 0x33, participantParam(friendA.PID, friendB.PID)))
	ok, body, errCode = decodeResponse(resp)
	if !ok || errCode != 0 {
		t.Fatalf("0x33 failed: ok=%v err=%#x", ok, errCode)
	}
	r = rmc.NewReader(body)
	n, err = r.ListHeader()
	if err != nil || n != 2 {
		t.Fatalf("0x33 count=%d err=%v, want 2", n, err)
	}
	gotPIDs := map[uint64]bool{}
	for i := uint32(0); i < n; i++ {
		if _, _, err := r.StructHeader(); err != nil {
			t.Fatalf("pair %d header: %v", i, err)
		}
		pid, err := r.U64()
		if err != nil {
			t.Fatalf("pair %d pid: %v", i, err)
		}
		sess, err := readSession(r)
		if err != nil || sess.GID != created.GID {
			t.Fatalf("pair %d session: err=%v", i, err)
		}
		gotPIDs[pid] = true
	}
	if !gotPIDs[friendA.PID] || !gotPIDs[friendB.PID] {
		t.Fatalf("0x33 pids=%v, want %x and %x", gotPIDs, friendA.PID, friendB.PID)
	}
}

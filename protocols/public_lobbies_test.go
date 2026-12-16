package protocols

import "testing"

func TestPublicLobbies(t *testing.T) {
	e := NewEnv("new-game", "127.0.0.1", 22150)
	e.Match = NewMatchmakingStore()
	e.ForceOpenParticipation = true
	for _, pid := range []uint64{1, 2} {
		autoMatchmake(e, conn(pid), request(ProtoMatchmakeExt, 0x28, nil), &Session{MaxParticipants: 12}, nil)
	}
	rooms := e.PublicLobbies()
	if len(rooms) != 1 || len(rooms[0].Participants) != 2 || rooms[0].Capacity != 12 {
		t.Fatal(rooms)
	}
	g, _ := e.Match.get(rooms[0].GID)
	original := *g.sess
	for _, hide := range []func(*Session){
		func(s *Session) { s.UserPassword = "secret" }, func(s *Session) { s.SystemPasswordEnabled = true }, func(s *Session) { s.CodeWord = "code" }, func(s *Session) { s.ParticipationPolicy = 3 }, func(s *Session) { s.OpenParticipation = false }, func(s *Session) { s.ReferGID = 5 },
	} {
		*g.sess = original
		hide(g.sess)
		if len(e.PublicLobbies()) != 0 {
			t.Fatal("private session")
		}
	}
	*g.sess = original
	g.auto = false
	if len(e.PublicLobbies()) > 0 {
		t.Fatal("direct session")
	}
}

func TestDuckGameWorldMatch(t *testing.T) {
	e := NewEnv("duck-game", "127.0.0.1", 23100)
	e.Match = NewMatchmakingStore()
	autoMatchmake(e, conn(1), request(ProtoMatchmakeExt, 0x28, nil), &Session{MaxParticipants: 4, OpenParticipation: true, ParticipationPolicy: 95}, nil)
	v := e.PublicLobbies()
	if len(v) != 1 || v[0].Capacity != 4 || len(v[0].Participants) != 1 {
		t.Fatal(v)
	}
	g, _ := e.Match.get(v[0].GID)
	e.Name = "other"
	if len(e.PublicLobbies()) != 0 {
		t.Fatal("unverified title")
	}
	e.Name = "duck-game"
	g.sess.PolicyArgument = 1
	if len(e.PublicLobbies()) != 0 {
		t.Fatal("policy argument")
	}
	g.sess.PolicyArgument = 0
	g.auto = false
	if len(e.PublicLobbies()) != 0 {
		t.Fatal("manual session")
	}
}

func TestPicoPilotCounts(t *testing.T) {
	e := testEnv()
	e.Name = "pico-park"
	s := &Session{HostPID: 17, MaxParticipants: 2, OpenParticipation: true, CodeWord: "1234567"}
	gid := e.Match.create(s)
	g, _ := e.Match.get(gid)
	g.participants[17] = true
	if len(e.PublicLobbies()) != 0 {
		t.Fatal("code room leaked")
	}
	v := e.DirectoryLobbies(true)
	if len(v) != 1 || !v[0].Private || v[0].GID != 0 || len(v[0].Participants) != 1 || v[0].Participants[0] != 0 {
		t.Fatal(v)
	}
	views, proofs := e.FriendDirectory(func(pid uint64) string {
		if pid != 17 {
			t.Fatal("wrong member")
		}
		return "token"
	})
	if len(proofs) != 1 || proofs[0][0] != "token" || views[0].GID != 0 || views[0].Participants[0] != 0 {
		t.Fatal("unsafe match")
	}
	s.CodeWord = ""
	if len(e.PublicLobbies()) != 1 {
		t.Fatal("missing public browse room")
	}
}

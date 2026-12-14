package protocols

import "testing"

func TestPublicLobbies(t *testing.T) {
	e := NewEnv("mario-kart-8-deluxe", "127.0.0.1", 22150)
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

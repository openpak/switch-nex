package protocols

import (
	"reflect"
	"testing"
)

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
	g.sess.ParticipationPolicy = 98 // Friends Only must stay private
	if len(e.PublicLobbies()) != 0 {
		t.Fatal("friends-only policy leaked")
	}
	g.sess.ParticipationPolicy = 96 // Private must stay private
	if len(e.PublicLobbies()) != 0 {
		t.Fatal("private policy leaked")
	}
	g.sess.ParticipationPolicy = 95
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

func TestMK8DWorldwidePublicPolicy95(t *testing.T) {
	e := NewEnv("mario-kart-8-deluxe", "127.0.0.1", 22150)
	e.Match = NewMatchmakingStore()
	autoMatchmake(e, conn(1), request(ProtoMatchmakeExt, 0x28, nil), &Session{
		MaxParticipants: 12, OpenParticipation: true, ParticipationPolicy: 95, GameMode: 1,
	}, nil)
	v := e.PublicLobbies()
	if len(v) != 1 || v[0].Capacity != 12 || len(v[0].Participants) != 1 {
		t.Fatalf("expected MK8D Worldwide policy 95 lobby to be public, got %+v", v)
	}
	g, _ := e.Match.get(v[0].GID)
	g.sess.GameMode = 5 // Tournaments can be code-restricted and stay private
	if len(e.PublicLobbies()) != 0 {
		t.Fatal("MK8D tournament leaked into public lobbies")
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

func TestStaffDirectory(t *testing.T) {
	if rooms := (&Env{}).StaffDirectory(); len(rooms) != 0 {
		t.Fatal(rooms)
	}
	e := testEnv()
	e.Name = "duck-game"
	add := func(s *Session, pids ...uint64) uint32 {
		gid := e.Match.create(s)
		g, _ := e.Match.get(gid)
		g.auto = true
		for _, pid := range pids {
			g.participants[pid] = true
		}
		g.participants[99] = false
		return gid
	}
	add(&Session{MaxParticipants: 4})
	public := add(&Session{HostPID: 1, MaxParticipants: 4, OpenParticipation: true, ParticipationPolicy: 95}, 1)
	private := add(&Session{HostPID: 7, MaxParticipants: 2, CodeWord: "invite", UserPassword: "secret",
		GameMode: 5, ParticipationPolicy: 3, Description: "closed", SessionKey: []byte("excluded")}, 7, 2)
	single := add(&Session{HostPID: 9, MaxParticipants: 1, OpenParticipation: true, SystemPasswordEnabled: true}, 9)
	want := []StaffGatheringView{
		{GID: public, HostPID: 1, Participants: []uint64{1}, Capacity: 4, Open: true, Policy: 95},
		{GID: private, Private: true, HostPID: 7, Participants: []uint64{2, 7}, Capacity: 2,
			CodeWord: "invite", HasPassword: true, Password: "secret", GameMode: 5, Policy: 3, Description: "closed"},
		{GID: single, Private: true, HostPID: 9, Participants: []uint64{9}, Capacity: 1, Open: true, HasPassword: true},
	}
	if got := e.StaffDirectory(); !reflect.DeepEqual(got, want) {
		t.Fatalf("staff rooms = %+v, want %+v", got, want)
	}
	if got := e.PublicLobbies(); len(got) != 1 || got[0].GID != public {
		t.Fatal(got)
	}
	if got := e.DirectoryLobbies(true); len(got) != 2 || !reflect.DeepEqual(got[0], GatheringView{Private: true, Capacity: 2, Participants: []uint64{0, 0}}) {
		t.Fatal(got)
	}
}

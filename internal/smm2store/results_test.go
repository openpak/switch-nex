package smm2store

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/openpak/switch-nex/protocols"
)

func TestCourseResults(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	for _, pid := range []uint64{77, 88, 99} {
		if err := s.PutUser(ctx, pid, &protocols.SMM2UserRecord{Name: "Player"}); err != nil {
			t.Fatal(err)
		}
	}
	id, err := s.NewCourse(ctx, protocols.SMM2Course{Owner: 77, Name: "Race"})
	if err != nil {
		t.Fatal(err)
	}
	r := Result{Course: id, Player: 88, Attempts: 2, Key: [32]byte{1}}
	reject := func(r Result) {
		t.Helper()
		if applied, err := s.RecordResult(ctx, r); applied || !errors.Is(err, ErrInvalidResult) {
			t.Fatalf("expected refusal, got %v %v", applied, err)
		}
	}
	reject(r)
	if ok, err := s.CompleteCourse(ctx, 77, id, 100); !ok || err != nil {
		t.Fatal(err)
	}
	bad := r
	bad.Player = 77
	reject(bad)
	bad = r
	bad.Key = [32]byte{}
	reject(bad)
	bad = r
	bad.Attempts = 0
	reject(bad)
	if ok, err := s.Vote(ctx, id, 88, true); ok || !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("vote before play %v %v", ok, err)
	}
	// Concurrent delivery of the same failed session counts once.
	type outcome struct {
		applied bool
		err     error
	}
	done := make(chan outcome, 2)
	for range 2 {
		go func() { ok, err := s.RecordResult(ctx, r); done <- outcome{ok, err} }()
	}
	a, b := <-done, <-done
	if a.err != nil || b.err != nil || a.applied == b.applied {
		t.Fatalf("retry: %v %v", a, b)
	}
	bad = r
	bad.ClearMS = 456
	reject(bad)
	for i, run := range []struct {
		pid uint64
		ms  uint32
	}{{88, 7000}, {99, 6500}, {88, 6500}} {
		r.Key[0] = byte(i + 2)
		r.Player = run.pid
		r.ClearMS = run.ms
		r.Attempts = 1
		if ok, err := s.RecordResult(ctx, r); !ok || err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	for _, vote := range []struct {
		pid        uint64
		like, want bool
	}{{88, true, true}, {88, true, false}, {99, false, true}, {99, true, false}} {
		if ok, err := s.Vote(ctx, id, vote.pid, vote.like); ok != vote.want || err != nil {
			t.Fatalf("vote %+v: %v %v", vote, ok, err)
		}
	}
	got, err := s.GetCourses(ctx, []uint64{id})
	if err != nil {
		t.Fatal(err)
	}
	if c := got[id]; c.FirstClear != 88 || c.Fastest != 99 || c.RecordMS != 6500 || c.Plays != 4 || c.Attempts != 5 || c.Clears != 3 || c.Stars != 1 {
		t.Fatalf("totals %+v", c)
	}
	check := func(want Records) {
		t.Helper()
		if got, err := s.Records(ctx, id); err != nil || got != want {
			t.Fatalf("records %+v want %+v err %v", got, want, err)
		}
	}
	check(Records{88, 99, 6500})
	// Reopening re-applies startup migrations against populated tables.
	reopened, err := Open(ctx, os.Getenv("SMM2_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	history := func(kind protocols.SMM2History, player uint64, n int) {
		t.Helper()
		courses, err := reopened.History(ctx, kind, player, 0, 50)
		if err != nil || len(courses) != n || (n == 1 && courses[0].DataID != id) {
			t.Fatalf("history %d: %+v %v", kind, courses, err)
		}
	}
	history(protocols.SMM2Liked, 88, 1)
	history(protocols.SMM2Liked, 99, 0)
	history(protocols.SMM2Played, 88, 1)
	history(protocols.SMM2FirstClear, 88, 1)
	history(protocols.SMM2FirstClear, 99, 0)
	history(protocols.SMM2BestTime, 99, 1)
	history(protocols.SMM2BestTime, 88, 0)

	// PlayerCourseStates reflects play/clear/vote state per caller.
	states88, err := reopened.PlayerCourseStates(ctx, 88, []uint64{id})
	if err != nil || states88[id] != (protocols.SMM2PlayerCourseState{Played: true, Cleared: true, Voted: true, Liked: true}) {
		t.Fatalf("states 88: %+v err=%v", states88, err)
	}
	states99, err := reopened.PlayerCourseStates(ctx, 99, []uint64{id})
	if err != nil || states99[id] != (protocols.SMM2PlayerCourseState{Played: true, Cleared: true, Voted: true, Liked: false}) {
		t.Fatalf("states 99: %+v err=%v", states99, err)
	}

	// RecordFetch enables pause-menu voting before PostPlayResult without counting a play.
	id2, err := s.NewCourse(ctx, protocols.SMM2Course{Owner: 77, Name: "PauseRate"})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.CompleteCourse(ctx, 77, id2, 100); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Vote(ctx, id2, 88, true); ok || !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("vote before fetch/play: %v %v", ok, err)
	}
	if err := s.RecordFetch(ctx, id2, 88); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordFetch(ctx, id2, 88); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.Vote(ctx, id2, 88, true); !ok || err != nil {
		t.Fatalf("pause-menu vote after fetch: %v %v", ok, err)
	}
	got2, err := s.GetCourses(ctx, []uint64{id2})
	if err != nil {
		t.Fatal(err)
	}
	if c := got2[id2]; c.Plays != 0 || c.Stars != 1 {
		t.Fatalf("fetch+vote totals: %+v", c)
	}
	st2, err := s.PlayerCourseStates(ctx, 88, []uint64{id2})
	if err != nil || st2[id2] != (protocols.SMM2PlayerCourseState{Played: false, Cleared: false, Voted: true, Liked: true}) {
		t.Fatalf("fetch+vote state: %+v err=%v", st2, err)
	}

	if _, err := s.ErasePIDs(ctx, []uint64{99}, nil); err != nil {
		t.Fatal(err)
	}
	check(Records{88, 88, 6500})
	history(protocols.SMM2BestTime, 88, 1)
	if ok, err := s.DeleteCourse(ctx, 77, id); !ok || err != nil {
		t.Fatal(err)
	}
	check(Records{})
	history(protocols.SMM2Played, 88, 0)
	reject(r)
}

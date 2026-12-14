package smm2store

import (
	"context"
	"errors"
	"github.com/openpak/switch-nex/protocols"
	"testing"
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
	if c := got[id]; c.Plays != 4 || c.Attempts != 5 || c.Clears != 3 || c.Stars != 1 {
		t.Fatalf("totals %+v", c)
	}
	check := func(want Records) {
		t.Helper()
		if got, err := s.Records(ctx, id); err != nil || got != want {
			t.Fatalf("records %+v want %+v err %v", got, want, err)
		}
	}
	check(Records{88, 99, 6500})
	if _, err := s.ErasePIDs(ctx, []uint64{99}, nil); err != nil {
		t.Fatal(err)
	}
	check(Records{88, 88, 6500})
	if ok, err := s.DeleteCourse(ctx, 77, id); !ok || err != nil {
		t.Fatal(err)
	}
	check(Records{})
	reject(r)
}

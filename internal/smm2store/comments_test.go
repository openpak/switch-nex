package smm2store

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/openpak/switch-nex/protocols"
)

func TestCourseCommentsAndErasure(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	for _, pid := range []uint64{77, 88, 99} {
		if err := s.PutUser(ctx, pid, &protocols.SMM2UserRecord{Name: "Player"}); err != nil {
			t.Fatal(err)
		}
	}
	id, err := s.NewCourse(ctx, protocols.SMM2Course{Owner: 77, Name: "Stage"})
	if err != nil {
		t.Fatal(err)
	}
	// Comments on pending courses are rejected.
	if err := s.CreateComment(ctx, protocols.SMM2Comment{ID: "pend1", Course: id, Player: 88, Kind: protocols.SMM2CommentText, Text: "hi", Status: protocols.SMM2CommentComplete}); !errors.Is(err, ErrInvalidResult) {
		t.Fatalf("pending course comment: %v", err)
	}
	if ok, err := s.CompleteCourse(ctx, 77, id, 100); !ok || err != nil {
		t.Fatal(err)
	}

	// Create text, stamp, and pending->complete picture comments.
	if err := s.CreateComment(ctx, protocols.SMM2Comment{
		ID: "c_text", Course: id, Player: 88, Kind: protocols.SMM2CommentText,
		Context: 1, X: 10, Y: 20, HasBeaten: true, Text: "Nice!", Status: protocols.SMM2CommentComplete,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateComment(ctx, protocols.SMM2Comment{
		ID: "c_stamp", Course: id, Player: 77, Kind: protocols.SMM2CommentStamp,
		StampID: 4, Status: protocols.SMM2CommentComplete,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateComment(ctx, protocols.SMM2Comment{
		ID: "c_pic", Course: id, Player: 88, Kind: protocols.SMM2CommentPicture,
		PictureSize: 500, Status: protocols.SMM2CommentPending,
	}); err != nil {
		t.Fatal(err)
	}

	if owned, err := s.CommentOwnedBy(ctx, "c_pic", 88); !owned || err != nil {
		t.Fatalf("owned by 88: %v %v", owned, err)
	}
	if owned, err := s.CommentOwnedBy(ctx, "c_pic", 99); owned || err != nil {
		t.Fatalf("owned by 99: %v %v", owned, err)
	}

	// Pending comment is hidden from ListComments and course comment count.
	list, end, err := s.ListComments(ctx, id, 0, 10)
	if err != nil || len(list) != 2 || !end {
		t.Fatalf("before complete: %d end=%v err=%v", len(list), end, err)
	}
	if ok, err := s.CompleteComment(ctx, 99, "c_pic", 1234); ok || err != nil {
		t.Fatalf("stranger complete: %v %v", ok, err)
	}
	if ok, err := s.CompleteComment(ctx, 88, "c_pic", 1234); !ok || err != nil {
		t.Fatalf("owner complete: %v %v", ok, err)
	}
	// Repeating CompleteComment is idempotent.
	if ok, err := s.CompleteComment(ctx, 88, "c_pic", 0); !ok || err != nil {
		t.Fatalf("repeat complete: %v %v", ok, err)
	}

	// CourseInfo count reflects all 3 visible comments; pagination works newest-first.
	got, err := s.GetCourses(ctx, []uint64{id})
	if err != nil || got[id].Comments != 3 {
		t.Fatalf("course comments = %d err=%v", got[id].Comments, err)
	}
	p1, end1, err := s.ListComments(ctx, id, 0, 2)
	if err != nil || len(p1) != 2 || end1 || p1[0].ID != "c_pic" || p1[0].PictureSize != 1234 || p1[1].ID != "c_stamp" {
		t.Fatalf("page 1: %+v end=%v err=%v", p1, end1, err)
	}
	p2, end2, err := s.ListComments(ctx, id, 2, 2)
	if err != nil || len(p2) != 1 || !end2 || p2[0].ID != "c_text" {
		t.Fatalf("page 2: %+v end=%v err=%v", p2, end2, err)
	}

	// Delete authorization: stranger refused, course creator can delete another player's comment.
	if ok, err := s.DeleteComment(ctx, 99, "c_text"); ok || err != nil {
		t.Fatalf("stranger delete: %v %v", ok, err)
	}
	if ok, err := s.DeleteComment(ctx, 77, "c_text"); !ok || err != nil {
		t.Fatalf("course creator delete: %v %v", ok, err)
	}
	if got, _ := s.GetCourses(ctx, []uint64{id}); got[id].Comments != 2 {
		t.Fatalf("after delete count = %d", got[id].Comments)
	}

	// ErasePIDs removes player 88's comment picture blobs and cascades DB rows.
	var mu sync.Mutex
	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		deleted = append(deleted, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	blobs := NewBlobs(S3Config{Endpoint: srv.URL, Bucket: "b", Access: "a", Secret: "s"})
	if _, err := s.ErasePIDs(ctx, []uint64{88}, blobs); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetCourses(ctx, []uint64{id}); got[id].Comments != 1 {
		t.Fatalf("after erase count = %d want 1", got[id].Comments)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 2 {
		t.Fatalf("expected 2 deleted comment blobs, got %v", deleted)
	}
}

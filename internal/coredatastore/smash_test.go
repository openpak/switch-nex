package coredatastore

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"
)

func TestShareCodeRoundTrip(t *testing.T) {
	for _, id := range []uint64{0, 1, 42, 1001, 987654321, 1785793904895} {
		code := ShareCode(id)
		if len(code) != 8 {
			t.Fatalf("ShareCode(%d) = %q, want 8 chars", id, code)
		}
		got, ok := ParseShareCode(code)
		if !ok || got != id {
			t.Fatalf("ParseShareCode(%q) = (%d, %v), want (%d, true)", code, got, ok, id)
		}
		// Dashed lowercase input normalizes cleanly.
		got, ok = ParseShareCode(stringsLowerDash(code))
		if !ok || got != id {
			t.Fatalf("ParseShareCode(normalized %q) = (%d, %v), want (%d, true)", code, got, ok, id)
		}
	}
	for _, bad := range []string{"", "SHORT", "TOOLONG12", "ABCDI012", "ABCDO012", "ABCD-123!"} {
		if _, ok := ParseShareCode(bad); ok {
			t.Fatalf("ParseShareCode(%q) succeeded, want false", bad)
		}
	}
}

func stringsLowerDash(code string) string {
	return " " + string(bytes.ToLower([]byte(code[:4]))) + "-" + string(bytes.ToLower([]byte(code[4:]))) + " "
}

func postAndShareItem(t *testing.T, s *Store, pid uint64, dt uint16, name string, payload []byte, fighters []uint8, attrs map[string]any) SmashSharedItem {
	t.Helper()
	param := PreparePostParam{
		Size:            uint32(len(payload)),
		Name:            name,
		DataType:        dt,
		MetaBinary:      []byte{1, 2, 3, 4},
		Permission:      Permission{Permission: PermPublic},
		DelPermission:   Permission{Permission: PermPrivate},
		Period:          90,
		Tags:            []string{"lang:en"},
		PersistenceSlot: NoPersistenceSlot,
	}
	post, de := s.PreparePost(pid, param)
	if de != nil {
		t.Fatalf("PreparePost: %v", de)
	}
	uploadForm(t, post, payload)
	item, de := s.CompleteSmashShare(pid, param, post.DataID, true, SmashShareMeta{
		Kind:           3,
		B1:             1,
		B2:             255,
		PosterNickname: "Alice",
		Fighters:       fighters,
		Flag:           1,
		Attributes:     attrs,
	})
	if de != nil {
		t.Fatalf("CompleteSmashShare: %v", de)
	}
	return item
}

func TestSmashSharedLifecycleAndQueries(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())

	// Non-shared player record (data_type=16) must never appear in Shared Content listings.
	if _, de := h.store.PostMetaBinary(pidAlice, PreparePostParam{
		Name: "slot0", DataType: 16, Permission: Permission{Permission: PermPublic}, PersistenceSlot: 0,
	}); de != nil {
		t.Fatal(de)
	}

	replayPayload := []byte("replay-binary-stream")
	stagePayload := []byte("stage-binary-stream")
	replay := postAndShareItem(t, h.store, pidAlice, SmashDataTypeReplay, "FD 1v1", replayPayload, []uint8{6, 63}, map[string]any{"stage": int64(3)})
	stage := postAndShareItem(t, h.store, pidBob, SmashDataTypeStage, "Battlefield Custom", stagePayload, nil, map[string]any{"stage_type": int64(1)})

	if replay.ShareCode == "" || stage.ShareCode == "" || replay.OwnerAccount != acctAlice {
		t.Fatalf("unexpected share metadata: replay=%+v stage=%+v", replay, stage)
	}

	// Failed upload does not publish.
	if _, de := h.store.CompleteSmashShare(pidAlice, PreparePostParam{PersistenceSlot: NoPersistenceSlot}, replay.Meta.DataID, false, SmashShareMeta{}); de == nil {
		t.Fatal("expected error for isSuccess=false")
	}

	// Per-category listing returns only matching data type, excluding slot-0 record.
	replays, total, de := h.store.ListSmashShared(pidBob, SmashDataTypeReplay, false, 0, 50)
	if de != nil || total != 1 || len(replays) != 1 || replays[0].Meta.DataID != replay.Meta.DataID {
		t.Fatalf("replay tab = (%+v, total=%d, err=%v), want 1 item", replays, total, de)
	}

	// Like / duplicate like / unlike on slot 0.
	if de := h.store.SetSmashLike(pidBob, stage.Meta.DataID, true); de != nil {
		t.Fatalf("like stage: %v", de)
	}
	if de := h.store.SetSmashLike(pidBob, stage.Meta.DataID, true); de != nil {
		t.Fatalf("duplicate like stage: %v", de)
	}
	if de := h.store.SetSmashLike(pidCarol, stage.Meta.DataID, true); de != nil {
		t.Fatalf("carol like stage: %v", de)
	}
	if de := h.store.SetSmashLike(pidAlice, replay.Meta.DataID, true); de != nil {
		t.Fatalf("alice like replay: %v", de)
	}
	if de := h.store.SetSmashLike(pidAlice, replay.Meta.DataID, false); de != nil {
		t.Fatalf("alice unlike replay: %v", de)
	}

	// Hot tab ranks stage (2 likes) ahead of replay (0 likes).
	hot, total, de := h.store.ListSmashShared(pidUnlink, SmashHotDataType, true, 0, 50)
	if de != nil || total != 2 || len(hot) != 2 {
		t.Fatalf("hot tab = (%d items, total=%d, err=%v)", len(hot), total, de)
	}
	if hot[0].Meta.DataID != stage.Meta.DataID || hot[0].Likes != 2 || hot[1].Likes != 0 {
		t.Fatalf("hot order/likes wrong: [0]=%s(%d) [1]=%s(%d)", hot[0].ShareCode, hot[0].Likes, hot[1].ShareCode, hot[1].Likes)
	}

	// Public read helpers for smashapi.
	ctx := context.Background()
	pubItems, pubTotal, err := h.store.PublicSmashList(ctx, SmashPublicQuery{DataType: -1, Sort: "hot", Limit: 10})
	if err != nil || pubTotal != 2 || len(pubItems) != 2 || pubItems[0].ShareCode != stage.ShareCode {
		t.Fatalf("PublicSmashList = (%+v, total=%d, err=%v)", pubItems, pubTotal, err)
	}
	byCode, ok, err := h.store.PublicSmashByCode(ctx, stage.ShareCode)
	if err != nil || !ok || byCode.Meta.Name != "Battlefield Custom" || byCode.Likes != 2 {
		t.Fatalf("PublicSmashByCode = (%+v, ok=%v, err=%v)", byCode, ok, err)
	}
	gotItem, bodyRC, err := h.store.PublicSmashBody(ctx, replay.ShareCode)
	if err != nil {
		t.Fatalf("PublicSmashBody: %v", err)
	}
	bodyBytes, _ := io.ReadAll(bodyRC)
	_ = bodyRC.Close()
	if gotItem.ShareCode != replay.ShareCode || !bytes.Equal(bodyBytes, replayPayload) {
		t.Fatalf("PublicSmashBody mismatch: code=%s body=%q", gotItem.ShareCode, bodyBytes)
	}

	// OwnerPID filter & UpdatedSince.
	aliceItems, aliceTotal, err := h.store.PublicSmashList(ctx, SmashPublicQuery{DataType: -1, OwnerPID: pidAlice})
	if err != nil || aliceTotal != 1 || aliceItems[0].ShareCode != replay.ShareCode {
		t.Fatalf("OwnerPID query = (%+v, %d, %v)", aliceItems, aliceTotal, err)
	}
	unlinkedItems, unlinkedTotal, err := h.store.PublicSmashList(ctx, SmashPublicQuery{DataType: -1, OwnerPID: pidUnlink})
	if err != nil || unlinkedTotal != 0 || len(unlinkedItems) != 0 {
		t.Fatalf("unlinked owner should return 0 rows, got (%+v, %d, %v)", unlinkedItems, unlinkedTotal, err)
	}
	futureItems, futureTotal, err := h.store.PublicSmashList(ctx, SmashPublicQuery{DataType: -1, UpdatedSince: time.Now().Add(time.Hour)})
	if err != nil || futureTotal != 0 || len(futureItems) != 0 {
		t.Fatalf("future UpdatedSince should return 0 rows, got (%+v, %d, %v)", futureItems, futureTotal, err)
	}
}

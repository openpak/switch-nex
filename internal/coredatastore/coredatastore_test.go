package coredatastore

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
	"github.com/openpak/switch-nex/rmc"
)

const (
	pidAlice  uint64 = 0xAAAAAAAAAAAA0001
	pidBob    uint64 = 0xAAAAAAAAAAAA0002
	pidCarol  uint64 = 0xAAAAAAAAAAAA0003
	pidUnlink uint64 = 0xAAAAAAAAAAAA9999
	acctAlice        = "11111111-1111-1111-1111-111111111111"
	acctBob          = "22222222-2222-2222-2222-222222222222"
	acctCarol        = "33333333-3333-3333-3333-333333333333"
)

func defaultPIDs() map[uint64]string {
	return map[uint64]string{
		pidAlice: acctAlice,
		pidBob:   acctBob,
		pidCarol: acctCarol,
	}
}

func TestDialValidation(t *testing.T) {
	if _, _, err := DialTitleStorage("", "key"); err == nil {
		t.Fatal("expected error for empty address")
	}
	if _, _, err := DialTitleStorage("127.0.0.1:1", ""); err == nil {
		t.Fatal("expected error for empty key")
	}
	if _, err := Dial(Config{Title: "t"}, "127.0.0.1:1", "k", "", "ck"); err == nil {
		t.Fatal("expected error for empty core address")
	}
}

func TestRegisterAndBlobUploadDownloadLifecycle(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())
	if err := h.store.Register(context.Background()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if mapped := h.ts.mapped["switch:mario-kart-8-deluxe"]; mapped == nil || mapped.GetTitle() != "mario-kart-8-deluxe" {
		t.Fatalf("unexpected MapTitle: %+v", mapped)
	}
	if up := h.ts.titles["mario-kart-8-deluxe"]; up == nil || up.GetCrossNetwork() != tspb.Tristate_TRISTATE_FALSE || up.GetMaxObjectBytes() != 8<<20 {
		t.Fatalf("unexpected UpsertTitle: %+v", up)
	}

	payload := []byte("ghost-binary-payload-bytes")
	post, de := h.store.PreparePost(pidAlice, PreparePostParam{
		Size:            uint32(len(payload)),
		Name:            "ghost-track-12",
		DataType:        12,
		MetaBinary:      []byte{0xDE, 0xAD, 0xBE, 0xEF},
		Permission:      Permission{Permission: PermPublic},
		DelPermission:   Permission{Permission: PermPrivate},
		Period:          90,
		Tags:            []string{"150cc", "wr"},
		PersistenceSlot: 3,
	})
	if de != nil {
		t.Fatalf("PreparePost: %v", de)
	}
	if post.DataID == 0 || post.URL == "" || len(post.FormFields) == 0 {
		t.Fatalf("unexpected post info: %+v", post)
	}
	// Verify 64-bit Switch PID resolved on namespace "switch".
	if h.links.lastNS != "switch" {
		t.Fatalf("expected Links namespace switch, got %q", h.links.lastNS)
	}

	// Completing before uploading fails with OperationNotAllowed (FailedPrecondition).
	if de := h.store.CompletePost(pidAlice, post.DataID, true); de == nil || de.Code != rmc.ResultDataStoreOpNotAllowed {
		t.Fatalf("expected OperationNotAllowed before upload, got %v", de)
	}

	// Upload bytes to fake S3 bucket and complete.
	uploadForm(t, post, payload)
	if de := h.store.CompletePost(pidAlice, post.DataID, true); de != nil {
		t.Fatalf("CompletePost: %v", de)
	}

	// Bob downloads via PrepareGet (by ID and by persistence slot).
	getInfo, de := h.store.PrepareGet(pidBob, PrepareGetParam{DataID: post.DataID})
	if de != nil {
		t.Fatalf("PrepareGet by ID: %v", de)
	}
	if getInfo.DataID != post.DataID || getInfo.Size != uint32(len(payload)) {
		t.Fatalf("unexpected getInfo: %+v", getInfo)
	}
	resp, err := http.Get(getInfo.URL)
	if err != nil {
		t.Fatalf("GET body: %v", err)
	}
	gotBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(gotBody, payload) {
		t.Fatalf("body mismatch: got %q want %q", gotBody, payload)
	}

	// Lookup via persistence slot (DataID == 0).
	bySlot, de := h.store.PrepareGet(pidBob, PrepareGetParam{
		PersistenceTarget: PersistenceTarget{OwnerID: pidAlice, Slot: 3},
	})
	if de != nil || bySlot.DataID != post.DataID {
		t.Fatalf("PrepareGet by slot: info=%+v err=%v", bySlot, de)
	}

	// GetPersistenceInfo.
	pi, de := h.store.GetPersistenceInfo(pidBob, pidAlice, 3)
	if de != nil || pi.DataID != post.DataID || pi.OwnerID != pidAlice || pi.Slot != 3 {
		t.Fatalf("GetPersistenceInfo: %+v err=%v", pi, de)
	}

	// GetMeta with ResultOption filtering.
	mi, de := h.store.GetMeta(pidBob, GetMetaParam{DataID: post.DataID, ResultOption: ResultFlagTags | ResultFlagMetaBinary})
	if de != nil {
		t.Fatalf("GetMeta: %v", de)
	}
	if mi.OwnerID != pidAlice || mi.Name != "ghost-track-12" || mi.DataType != 12 || !bytes.Equal(mi.MetaBinary, []byte{0xDE, 0xAD, 0xBE, 0xEF}) {
		t.Fatalf("unexpected MetaInfo: %+v", mi)
	}
	if len(mi.Tags) != 2 {
		t.Fatalf("expected 2 tags, got %v", mi.Tags)
	}
	miNoMeta, de := h.store.GetMeta(pidBob, GetMetaParam{DataID: post.DataID, ResultOption: 0})
	if de != nil || len(miNoMeta.MetaBinary) != 0 || len(miNoMeta.Tags) != 0 {
		t.Fatalf("ResultOption=0 should filter meta and tags: %+v err=%v", miNoMeta, de)
	}

	// Failed upload is a clean no-op.
	if de := h.store.CompletePost(pidAlice, 999999, false); de != nil {
		t.Fatalf("CompletePost(false) should succeed, got %v", de)
	}
}

func TestPermissionsVisibilityAndDelPermission(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())
	h.ts.friends[acctAlice] = []string{acctBob}
	h.store.Friends = func(pid uint64) []uint64 {
		if pid == pidAlice {
			return []uint64{pidBob}
		}
		return nil
	}

	// Unlinked player cannot write.
	if _, de := h.store.PostMetaBinary(pidUnlink, PreparePostParam{
		DataType: 1, PersistenceSlot: NoPersistenceSlot,
	}); de == nil || de.Code != rmc.ResultDataStorePermDenied {
		t.Fatalf("unlinked write should fail PermissionDenied, got %v", de)
	}

	// Public object readable by unlinked viewer.
	pubID, de := h.store.PostMetaBinary(pidAlice, PreparePostParam{
		Name: "pub", DataType: 1, Permission: Permission{Permission: PermPublic},
		DelPermission: Permission{Permission: PermPrivate}, PersistenceSlot: NoPersistenceSlot,
	})
	if de != nil {
		t.Fatal(de)
	}
	if _, de := h.store.GetMeta(pidUnlink, GetMetaParam{DataID: pubID}); de != nil {
		t.Fatalf("unlinked viewer should read public object: %v", de)
	}

	// Friends-only object readable by Bob, hidden from Carol.
	friendID, de := h.store.PostMetaBinary(pidAlice, PreparePostParam{
		Name: "friends", DataType: 1, Permission: Permission{Permission: PermFriend},
		DelPermission: Permission{Permission: PermFriend}, PersistenceSlot: NoPersistenceSlot,
	})
	if de != nil {
		t.Fatal(de)
	}
	if _, de := h.store.GetMeta(pidBob, GetMetaParam{DataID: friendID}); de != nil {
		t.Fatalf("friend Bob should read: %v", de)
	}
	if _, de := h.store.GetMeta(pidCarol, GetMetaParam{DataID: friendID}); de == nil || de.Code != rmc.ResultDataStoreNotFound {
		t.Fatalf("non-friend Carol should get NotFound, got %v", de)
	}

	// Specified recipients (Carol only): Carol can read, Bob cannot.
	recID, de := h.store.PostMetaBinary(pidAlice, PreparePostParam{
		Name: "secret-for-carol", DataType: 2,
		Permission:      Permission{Permission: PermSpecified, RecipientIDs: []uint64{pidCarol, pidUnlink}},
		DelPermission:   Permission{Permission: PermSpecified, RecipientIDs: []uint64{pidCarol}},
		PersistenceSlot: NoPersistenceSlot,
	})
	if de != nil {
		t.Fatal(de)
	}
	mi, de := h.store.GetMeta(pidCarol, GetMetaParam{DataID: recID, ResultOption: ResultFlagPermittedIDs})
	if de != nil {
		t.Fatalf("recipient Carol should read: %v", de)
	}
	if len(mi.Permission.RecipientIDs) != 2 {
		t.Fatalf("expected raw RecipientIDs echoed, got %v", mi.Permission.RecipientIDs)
	}
	if _, de := h.store.GetMeta(pidBob, GetMetaParam{DataID: recID}); de == nil || de.Code != rmc.ResultDataStoreNotFound {
		t.Fatalf("non-recipient Bob should get NotFound, got %v", de)
	}

	// Bob cannot delete Alice's private-del public object; Carol can delete recID.
	if de := h.store.Delete(pidBob, pubID); de == nil || de.Code != rmc.ResultDataStorePermDenied {
		t.Fatalf("stranger delete should fail PermissionDenied, got %v", de)
	}
	if de := h.store.Delete(pidCarol, recID); de != nil {
		t.Fatalf("allowed DelRecipient should delete: %v", de)
	}
	if _, de := h.store.GetMeta(pidAlice, GetMetaParam{DataID: recID}); de == nil || de.Code != rmc.ResultDataStoreNotFound {
		t.Fatalf("deleted object should be NotFound, got %v", de)
	}
}

func TestChangeMetaPreservesBlobAndRatings(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())
	body := []byte("keep-my-blob-intact")
	post, de := h.store.PreparePost(pidAlice, PreparePostParam{
		Size:            uint32(len(body)),
		Name:            "v1",
		DataType:        5,
		MetaBinary:      []byte{1, 2},
		Permission:      Permission{Permission: PermPublic},
		Tags:            []string{"old"},
		RatingInit:      []RatingInit{{Slot: 0, InitialValue: 10}},
		PersistenceSlot: NoPersistenceSlot,
	})
	if de != nil {
		t.Fatal(de)
	}
	uploadForm(t, post, body)
	if de := h.store.CompletePost(pidAlice, post.DataID, true); de != nil {
		t.Fatal(de)
	}
	if _, de := h.store.Rate(pidBob, RatingTarget{DataID: post.DataID, Slot: 0}, 5); de != nil {
		t.Fatal(de)
	}

	// ChangeMeta updates name, tags, meta binary, data type, period, status via UpdateObjectMeta.
	if de := h.store.ChangeMeta(pidAlice, ChangeMetaParam{
		DataID:       post.DataID,
		ModifiesFlag: ModFlagName | ModFlagTags | ModFlagMetaBinary | ModFlagDataType | ModFlagPeriod | ModFlagStatus,
		Name:         "v2",
		Tags:         []string{"new1", "new2"},
		MetaBinary:   []byte{9, 8, 7},
		DataType:     9,
		Period:       30,
		Status:       DataStatusPending,
	}); de != nil {
		t.Fatalf("ChangeMeta: %v", de)
	}

	mi, de := h.store.GetMeta(pidBob, GetMetaParam{DataID: post.DataID, ResultOption: ResultFlagTags | ResultFlagRatings | ResultFlagMetaBinary})
	if de != nil {
		t.Fatal(de)
	}
	if mi.Name != "v2" || mi.DataType != 9 || mi.Period != 30 || mi.Status != DataStatusPending || !bytes.Equal(mi.MetaBinary, []byte{9, 8, 7}) {
		t.Fatalf("ChangeMeta did not apply: %+v", mi)
	}
	if len(mi.Tags) != 2 || mi.Tags[0] != "new1" {
		t.Fatalf("unexpected tags: %v", mi.Tags)
	}
	if len(mi.Ratings) != 1 || mi.Ratings[0].Rating.TotalValue != 15 || mi.Ratings[0].Rating.Count != 1 {
		t.Fatalf("ratings lost across ChangeMeta: %+v", mi.Ratings)
	}
	// Blob download still works after ChangeMeta!
	gi, de := h.store.PrepareGet(pidBob, PrepareGetParam{DataID: post.DataID})
	if de != nil || gi.Size != uint32(len(body)) {
		t.Fatalf("blob lost across ChangeMeta: %+v err=%v", gi, de)
	}
}

func TestRatingsLifecycleAndLocks(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())
	id, de := h.store.PostMetaBinary(pidAlice, PreparePostParam{
		Name:       "ratable",
		DataType:   3,
		Permission: Permission{Permission: PermPublic},
		RatingInit: []RatingInit{
			{
				Slot:         0,
				Flag:         RatingFlagDisableSelfRating | RatingFlagRoundMinus,
				InternalFlag: RatingInternalUseRangeMin | RatingInternalUseRangeMax,
				LockType:     RatingLockPermanent,
				InitialValue: 100,
				RangeMin:     0,
				RangeMax:     5,
			},
			{
				Slot:         1,
				Flag:         RatingFlagModifiable,
				LockType:     RatingLockNone,
				InitialValue: 0,
			},
		},
		PersistenceSlot: NoPersistenceSlot,
	})
	if de != nil {
		t.Fatal(de)
	}

	// Self-rating on slot 0 -> OperationNotAllowed.
	if _, de := h.store.Rate(pidAlice, RatingTarget{DataID: id, Slot: 0}, 3); de == nil || de.Code != rmc.ResultDataStoreOpNotAllowed {
		t.Fatalf("expected OperationNotAllowed on self-rate, got %v", de)
	}

	// Bob rates slot 0 with 4 -> total 104, count 1.
	ri, de := h.store.Rate(pidBob, RatingTarget{DataID: id, Slot: 0}, 4)
	if de != nil || ri.TotalValue != 104 || ri.Count != 1 || ri.InitialValue != 100 {
		t.Fatalf("Rate slot 0: %+v err=%v", ri, de)
	}

	// Bob's repeat on permanent lock -> OperationNotAllowed.
	if _, de := h.store.Rate(pidBob, RatingTarget{DataID: id, Slot: 0}, 2); de == nil || de.Code != rmc.ResultDataStoreOpNotAllowed {
		t.Fatalf("expected OperationNotAllowed on locked repeat, got %v", de)
	}

	// GetRatingWithLog shows Bob's rating and permanent lock expiration.
	gotRI, logEntry, de := h.store.GetRatingWithLog(pidBob, RatingTarget{DataID: id, Slot: 0})
	if de != nil || gotRI.TotalValue != 104 || !logEntry.IsRated || logEntry.PID != pidBob || logEntry.RatingValue != 4 || logEntry.LockExpirationTime.Year() != 9999 {
		t.Fatalf("GetRatingWithLog: ri=%+v log=%+v err=%v", gotRI, logEntry, de)
	}

	// Slot 1 is modifiable: Bob rates 2 then replaces with 5 (count stays 1).
	if _, de := h.store.Rate(pidBob, RatingTarget{DataID: id, Slot: 1}, 2); de != nil {
		t.Fatal(de)
	}
	ri1, de := h.store.Rate(pidBob, RatingTarget{DataID: id, Slot: 1}, 5)
	if de != nil || ri1.TotalValue != 5 || ri1.Count != 1 {
		t.Fatalf("modifiable slot 1: %+v err=%v", ri1, de)
	}

	// GetRatings returns both slots for id, and NotFound for missing id.
	allRatings, errs := h.store.GetRatings(pidCarol, []uint64{id, 99999})
	if errs[0] != nil || len(allRatings[0]) != 2 || errs[1] == nil || errs[1].Code != rmc.ResultDataStoreNotFound {
		t.Fatalf("GetRatings: ratings=%+v errs=%+v", allRatings, errs)
	}

	// ResetRating clears slot 0.
	if de := h.store.ResetRating(pidAlice, RatingTarget{DataID: id, Slot: 0}); de != nil {
		t.Fatalf("ResetRating: %v", de)
	}
	afterReset, de := h.store.GetRating(pidCarol, RatingTarget{DataID: id, Slot: 0})
	if de != nil || afterReset.TotalValue != 100 || afterReset.Count != 0 {
		t.Fatalf("after ResetRating: %+v err=%v", afterReset, de)
	}
}

func TestSearchPersistencePerpetuateAndReadAPI(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())
	h.ts.friends[acctAlice] = []string{acctBob}
	h.store.Friends = func(pid uint64) []uint64 {
		if pid == pidAlice {
			return []uint64{pidBob}
		}
		return nil
	}

	// Alice posts two public objects with bodies and one private object.
	b1 := []byte("ghost-one")
	p1, de := h.store.PreparePost(pidAlice, PreparePostParam{
		Size: uint32(len(b1)), Name: "g1", DataType: 10, Tags: []string{"tagA"},
		Permission: Permission{Permission: PermPublic}, PersistenceSlot: 1,
		RatingInit: []RatingInit{{Slot: 0, InitialValue: 0}},
	})
	if de != nil {
		t.Fatal(de)
	}
	uploadForm(t, p1, b1)
	if de := h.store.CompletePost(pidAlice, p1.DataID, true); de != nil {
		t.Fatal(de)
	}

	b2 := []byte("ghost-two-longer")
	p2, de := h.store.PreparePost(pidBob, PreparePostParam{
		Size: uint32(len(b2)), Name: "g2", DataType: 10, Tags: []string{"tagA", "tagB"},
		Permission: Permission{Permission: PermPublic}, PersistenceSlot: NoPersistenceSlot,
		RatingInit: []RatingInit{{Slot: 0, InitialValue: 0}},
	})
	if de != nil {
		t.Fatal(de)
	}
	uploadForm(t, p2, b2)
	if de := h.store.CompletePost(pidBob, p2.DataID, true); de != nil {
		t.Fatal(de)
	}
	if _, de := h.store.Rate(pidCarol, RatingTarget{DataID: p2.DataID, Slot: 0}, 10); de != nil {
		t.Fatal(de)
	}

	// Carol posts a public object so PublicExcludeOwnAndFriends returns only Carol for Alice.
	idCarol, de := h.store.PostMetaBinary(pidCarol, PreparePostParam{
		Name: "carol", DataType: 10, Permission: Permission{Permission: PermPublic}, PersistenceSlot: NoPersistenceSlot,
	})
	if de != nil {
		t.Fatal(de)
	}

	// Search Public sorted by rating:0 desc with min_rating_count=1 -> only Bob's p2.
	found, total, de := h.store.Search(pidAlice, SearchParam{
		SearchTarget:           SearchTypePublic,
		DataTypes:              []uint16{10},
		ResultOrderColumn:      SortColRating0,
		ResultOrder:            SortOrderDesc,
		MinimalRatingFrequency: 1,
		Limit:                  10,
	})
	if de != nil || total != 1 || len(found) != 1 || found[0].DataID != p2.DataID {
		t.Fatalf("rating search: found=%+v total=%d err=%v", found, total, de)
	}

	// Search PublicExcludeOwnAndFriends for Alice excludes Alice and friend Bob -> only Carol.
	foundEx, _, de := h.store.Search(pidAlice, SearchParam{
		SearchTarget: SearchTypePublicExcludeOwnAndFriends,
		DataType:     10,
		Limit:        10,
	})
	if de != nil || len(foundEx) != 1 || foundEx[0].DataID != idCarol {
		t.Fatalf("PublicExcludeOwnAndFriends: found=%+v err=%v", foundEx, de)
	}

	// Search with NEX DateTime::Future (9999-12-31 23:59:59) in all four bounds
	// treats them as unbounded rather than filtering out every object (ACNH 3.0).
	future := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	foundOwn, totalOwn, de := h.store.Search(pidCarol, SearchParam{
		SearchTarget:  SearchTypeOwn,
		DataTypes:     []uint16{10},
		CreatedAfter:  future,
		CreatedBefore: future,
		UpdatedAfter:  future,
		UpdatedBefore: future,
		Limit:         20,
	})
	if de != nil || totalOwn != 1 || len(foundOwn) != 1 || foundOwn[0].DataID != idCarol {
		t.Fatalf("future sentinel search: found=%+v total=%d err=%v", foundOwn, totalOwn, de)
	}

	// Perpetuate Bob's p2 into slot 7, then unperpetuate without deleting.
	if de := h.store.Perpetuate(pidBob, 7, p2.DataID, false); de != nil {
		t.Fatalf("Perpetuate: %v", de)
	}
	if pi, de := h.store.GetPersistenceInfo(pidAlice, pidBob, 7); de != nil || pi.DataID != p2.DataID {
		t.Fatalf("GetPersistenceInfo after Perpetuate: %+v err=%v", pi, de)
	}
	if de := h.store.Unperpetuate(pidBob, 7, false); de != nil {
		t.Fatalf("Unperpetuate: %v", de)
	}
	if _, de := h.store.GetPersistenceInfo(pidAlice, pidBob, 7); de == nil || de.Code != rmc.ResultDataStoreNotFound {
		t.Fatalf("expected NotFound after Unperpetuate, got %v", de)
	}
	// Object still exists since deleteLast=false.
	if de := h.store.Touch(pidAlice, p2.DataID); de != nil {
		t.Fatalf("Touch after non-deleting Unperpetuate: %v", de)
	}

	// Read API helpers (anonymous viewer).
	ctx := context.Background()
	counts, err := h.store.GhostCounts(ctx)
	if err != nil || counts[10] != 3 {
		t.Fatalf("GhostCounts: %+v err=%v", counts, err)
	}
	latestID, ok, err := h.store.LatestOwnerGhost(ctx, pidAlice, 10)
	if err != nil || !ok || latestID != p1.DataID {
		t.Fatalf("LatestOwnerGhost: id=%d ok=%v err=%v", latestID, ok, err)
	}
	rc, err := h.store.PublicBody(ctx, p1.DataID)
	if err != nil {
		t.Fatalf("PublicBody: %v", err)
	}
	gotB1, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(gotB1, b1) {
		t.Fatalf("PublicBody got %q want %q", gotB1, b1)
	}
	if _, err := h.store.PublicBody(ctx, idCarol); err != ErrNoBody {
		t.Fatalf("expected ErrNoBody for meta-only object, got %v", err)
	}
}

func TestCoreOutageMapsToSystemError(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())
	h.store.Timeout = time.Second
	h.ts.down = true
	if _, de := h.store.GetMeta(pidAlice, GetMetaParam{DataID: 1}); de == nil || de.Code != rmc.ResultSystemError {
		t.Fatalf("expected Core::SystemError when core is down, got %v", de)
	}
}

func TestReplaceOwnedBlob(t *testing.T) {
	h := newTestHarness(t, defaultPIDs())
	post, de := h.store.PreparePost(pidAlice, PreparePostParam{Size: 3, Name: "test", DataType: 12, MetaBinary: []byte("meta"), Permission: Permission{Permission: PermPublic}, PersistenceSlot: NoPersistenceSlot})
	if de != nil {
		t.Fatal(de)
	}
	uploadForm(t, post, []byte("old"))
	if de := h.store.CompletePost(pidAlice, post.DataID, true); de != nil {
		t.Fatal(de)
	}
	if _, _, de := h.store.PrepareUpdate(pidBob, post.DataID, 5); de == nil {
		t.Fatal("non-owner replacement")
	}
	if _, _, de := h.store.PrepareUpdate(pidAlice, post.DataID+1, 5); de == nil {
		t.Fatal("missing replacement")
	}
	_, old, de := h.store.PrepareUpdate(pidAlice, post.DataID, 5)
	if de != nil {
		t.Fatal(de)
	}
	grant, version, de := h.store.PrepareUpdate(pidAlice, post.DataID, 5)
	if de != nil || grant.DataID != post.DataID {
		t.Fatalf("%v %v", grant, de)
	}
	uploadForm(t, grant, []byte("newer"))
	if h.store.CompletePost(pidAlice, post.DataID, true) == nil {
		t.Fatal("unversioned completion")
	}
	if h.store.CompleteUpdate(pidAlice, post.DataID, old, true) == nil || h.store.CompleteUpdate(pidBob, post.DataID, version, true) == nil {
		t.Fatal("accepted wrong owner or stale version")
	}
	if de := h.store.CompleteUpdate(pidAlice, post.DataID, version, true); de != nil {
		t.Fatal(de)
	}
	if h.store.CompleteUpdate(pidAlice, post.DataID, version, true) == nil {
		t.Fatal("replayed completion")
	}
	obj, m, de := h.store.object(context.Background(), acctAlice, post.DataID)
	if de != nil || obj.Size != 5 || m.Size != 5 || string(obj.Info) != "meta" {
		t.Fatalf("metadata mismatch: %v %v", obj, de)
	}
}

package coredatastore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
)

// fakeBucket simulates the S3 blob tier: multipart POST form upload + GET download.
type fakeBucket struct {
	mu   sync.Mutex
	data map[string][]byte
	srv  *httptest.Server
}

func newFakeBucket() *fakeBucket {
	b := &fakeBucket{data: map[string][]byte{}}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch r.Method {
		case http.MethodPost:
			if err := r.ParseMultipartForm(16 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if r.FormValue("policy") == "" {
				http.Error(w, "missing policy", http.StatusForbidden)
				return
			}
			f, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer f.Close()
			body, _ := io.ReadAll(f)
			b.data[r.FormValue("key")] = body
			w.WriteHeader(http.StatusNoContent)
		case http.MethodGet:
			key := strings.TrimPrefix(r.URL.Path, "/title-storage/")
			body, ok := b.data[key]
			if !ok {
				http.Error(w, "NoSuchKey", http.StatusNotFound)
				return
			}
			_, _ = w.Write(body)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	return b
}

func uploadForm(t *testing.T, post ReqPostInfo, body []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, kv := range post.FormFields {
		if err := mw.WriteField(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	fw, err := mw.CreateFormFile("file", "object.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(post.URL, mw.FormDataContentType(), &buf)
	if err != nil {
		t.Fatalf("S3 POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("S3 POST status %d: %s", resp.StatusCode, b)
	}
}

type fakeRating struct {
	policy *tspb.RatingPolicy
	total  int64
	count  uint32
	raters map[string]int64
}

type fakeObj struct {
	o       *tspb.Object
	key     string
	ratings map[int32]*fakeRating
}

type fakePending struct {
	req *tspb.PrepareUploadRequest
	key string
}

// mockTSServer is an in-process title-storage v0.7.0 gRPC server for unit tests.
type mockTSServer struct {
	tspb.UnimplementedTitleStorageServer
	mu      sync.Mutex
	key     string
	objs    map[uint64]*fakeObj
	pending map[uint64]*fakePending
	next    uint64
	clock   int64
	friends map[string][]string
	bucket  *fakeBucket
	mapped  map[string]*tspb.MapTitleRequest
	titles  map[string]*tspb.UpsertTitleRequest
	down    bool
	calls   map[string]int
}

func newMockTSServer(key string) *mockTSServer {
	return &mockTSServer{
		key:     key,
		objs:    map[uint64]*fakeObj{},
		pending: map[uint64]*fakePending{},
		next:    1000,
		clock:   1_700_000_000_000,
		friends: map[string][]string{},
		bucket:  newFakeBucket(),
		mapped:  map[string]*tspb.MapTitleRequest{},
		titles:  map[string]*tspb.UpsertTitleRequest{},
		calls:   map[string]int{},
	}
}

func (m *mockTSServer) checkAuth(ctx context.Context, method string) error {
	m.calls[method]++
	if m.down {
		return status.Error(codes.Unavailable, "title-storage down")
	}
	if m.key != "" {
		md, _ := metadata.FromIncomingContext(ctx)
		vals := md.Get("x-internal-key")
		if len(vals) == 0 || vals[0] != m.key {
			return status.Error(codes.Unauthenticated, "bad x-internal-key")
		}
	}
	return nil
}

func (m *mockTSServer) now() int64 { m.clock += 10; return m.clock }

func (m *mockTSServer) isFriend(owner, viewer string) bool {
	for _, f := range m.friends[owner] {
		if f == viewer {
			return true
		}
	}
	return false
}

func (m *mockTSServer) canRead(o *tspb.Object, viewer string) bool {
	if viewer != "" && o.GetOwner() == viewer {
		return true
	}
	switch o.GetVisibility() {
	case tspb.Visibility_VISIBILITY_PUBLIC:
		return true
	case tspb.Visibility_VISIBILITY_FRIENDS:
		return viewer != "" && m.isFriend(o.GetOwner(), viewer)
	case tspb.Visibility_VISIBILITY_RECIPIENTS:
		if viewer == "" {
			return false
		}
		for _, r := range o.GetRecipients() {
			if r == viewer {
				return true
			}
		}
		return o.GetRecipientsIncludeFriends() && m.isFriend(o.GetOwner(), viewer)
	default:
		return false
	}
}

func (m *mockTSServer) snapshot(fo *fakeObj, includeRatings bool, rater string) *tspb.Object {
	cp := proto.Clone(fo.o).(*tspb.Object)
	if fo.o.GetBlob() && fo.key != "" {
		cp.GetUrl = m.bucket.srv.URL + "/title-storage/" + fo.key
	}
	if includeRatings {
		var slots []int
		for sl := range fo.ratings {
			slots = append(slots, int(sl))
		}
		sort.Ints(slots)
		for _, sl := range slots {
			cp.Ratings = append(cp.Ratings, m.ratingProto(fo.o.GetId(), int32(sl), fo.ratings[int32(sl)], rater))
		}
	}
	return cp
}

func (m *mockTSServer) ratingProto(id uint64, slot int32, fr *fakeRating, rater string) *tspb.Rating {
	rt := &tspb.Rating{
		Id:           id,
		Slot:         slot,
		Total:        fr.total,
		Count:        fr.count,
		InitialValue: fr.policy.GetInitialValue(),
		Policy:       fr.policy,
	}
	if rater != "" {
		if v, ok := fr.raters[rater]; ok {
			rt.Rated = true
			rt.RaterValue = v
			rt.RaterCount = 1
			if fr.policy.GetLock() == "permanent" {
				rt.LockExpiresUnixMs = -1
			} else if fr.policy.GetLock() == "interval" {
				rt.LockExpiresUnixMs = m.clock + int64(fr.policy.GetIntervalSeconds())*1000
			}
		}
	}
	return rt
}

func (m *mockTSServer) MapTitle(ctx context.Context, req *tspb.MapTitleRequest) (*tspb.MapTitleResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "MapTitle"); err != nil {
		return nil, err
	}
	m.mapped[req.GetNetwork()+":"+req.GetNativeId()] = proto.Clone(req).(*tspb.MapTitleRequest)
	return &tspb.MapTitleResponse{}, nil
}

func (m *mockTSServer) UpsertTitle(ctx context.Context, req *tspb.UpsertTitleRequest) (*tspb.TitleInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "UpsertTitle"); err != nil {
		return nil, err
	}
	m.titles[req.GetTitle()] = proto.Clone(req).(*tspb.UpsertTitleRequest)
	return &tspb.TitleInfo{Title: req.GetTitle(), Name: req.GetName()}, nil
}

func (m *mockTSServer) PrepareUpload(ctx context.Context, req *tspb.PrepareUploadRequest) (*tspb.PrepareUploadResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "PrepareUpload"); err != nil {
		return nil, err
	}
	if req.GetOwner() == "" || req.GetWriter() == "" {
		return nil, status.Error(codes.InvalidArgument, "owner/writer required")
	}
	m.next++
	id := m.next
	if req.GetName() != "" {
		for existing, obj := range m.objs {
			o := obj.o
			if o.Owner == req.Owner && o.Title == req.Ref.Title && o.Collection == req.Collection && o.Name == req.Name {
				id = existing
				break
			}
		}
	}
	key := fmt.Sprintf("%d/%d/blob.bin", id, m.next)
	m.pending[id] = &fakePending{req: proto.Clone(req).(*tspb.PrepareUploadRequest), key: key}
	return &tspb.PrepareUploadResponse{
		Id:     id,
		Method: "POST",
		PutUrl: m.bucket.srv.URL + "/upload",
		FormFields: map[string]string{
			"key":    key,
			"policy": "fake-policy",
		},
	}, nil
}

func (m *mockTSServer) CompleteUpload(ctx context.Context, req *tspb.CompleteUploadRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "CompleteUpload"); err != nil {
		return nil, err
	}
	pend, ok := m.pending[req.GetId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "no pending upload")
	}
	if pend.req.GetOwner() != req.GetWriter() {
		return nil, status.Error(codes.PermissionDenied, "writer != owner")
	}
	m.bucket.mu.Lock()
	body, hasBody := m.bucket.data[pend.key]
	m.bucket.mu.Unlock()
	if !hasBody || uint64(len(body)) != pend.req.GetSize() {
		return nil, status.Error(codes.FailedPrecondition, "uploaded body missing or size mismatch")
	}
	delete(m.pending, req.GetId())
	ts := m.now()
	name := pend.req.GetName()
	if name == "" {
		name = strconv.FormatUint(req.GetId(), 10)
	}
	fo := &fakeObj{
		key: pend.key,
		o: &tspb.Object{
			Id:                       req.GetId(),
			Title:                    pend.req.GetRef().GetTitle(),
			Owner:                    pend.req.GetOwner(),
			Collection:               pend.req.GetCollection(),
			Name:                     name,
			Info:                     append([]byte(nil), pend.req.GetInfo()...),
			MetaJson:                 pend.req.GetMetaJson(),
			Size:                     uint64(len(body)),
			Setter:                   pend.req.GetSetter(),
			Visibility:               pend.req.GetVisibility(),
			Network:                  pend.req.GetRef().GetNetwork(),
			CreatedUnixMs:            ts,
			UpdatedUnixMs:            ts,
			Blob:                     true,
			Recipients:               append([]string(nil), pend.req.GetRecipients()...),
			RecipientsIncludeFriends: pend.req.GetRecipientsIncludeFriends(),
		},
		ratings: map[int32]*fakeRating{},
	}
	m.objs[req.GetId()] = fo
	return &tspb.ObjectResponse{Found: true, Object: m.snapshot(fo, false, "")}, nil
}

func (m *mockTSServer) PutObject(ctx context.Context, req *tspb.PutObjectRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "PutObject"); err != nil {
		return nil, err
	}
	m.next++
	id := m.next
	ts := m.now()
	name := req.GetName()
	if name == "" {
		name = strconv.FormatUint(id, 10)
	}
	fo := &fakeObj{
		o: &tspb.Object{
			Id:                       id,
			Title:                    req.GetRef().GetTitle(),
			Owner:                    req.GetOwner(),
			Collection:               req.GetCollection(),
			Name:                     name,
			Info:                     append([]byte(nil), req.GetInfo()...),
			MetaJson:                 req.GetMetaJson(),
			Body:                     append([]byte(nil), req.GetBody()...),
			Size:                     uint64(len(req.GetBody())),
			Setter:                   req.GetSetter(),
			Visibility:               req.GetVisibility(),
			Network:                  req.GetRef().GetNetwork(),
			CreatedUnixMs:            ts,
			UpdatedUnixMs:            ts,
			Recipients:               append([]string(nil), req.GetRecipients()...),
			RecipientsIncludeFriends: req.GetRecipientsIncludeFriends(),
		},
		ratings: map[int32]*fakeRating{},
	}
	m.objs[id] = fo
	return &tspb.ObjectResponse{Found: true, Object: m.snapshot(fo, false, "")}, nil
}

func (m *mockTSServer) GetObjectByID(ctx context.Context, req *tspb.GetObjectByIDRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "GetObjectByID"); err != nil {
		return nil, err
	}
	fo, ok := m.objs[req.GetId()]
	if !ok || fo.o.GetNetwork() != req.GetNetwork() || !m.canRead(fo.o, req.GetViewer()) {
		return &tspb.ObjectResponse{Found: false}, nil
	}
	return &tspb.ObjectResponse{Found: true, Object: m.snapshot(fo, req.GetIncludeRatings(), req.GetViewer())}, nil
}

func (m *mockTSServer) UpdateObjectMeta(ctx context.Context, req *tspb.UpdateObjectMetaRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "UpdateObjectMeta"); err != nil {
		return nil, err
	}
	fo, ok := m.objs[req.GetId()]
	if !ok || fo.o.GetNetwork() != req.GetNetwork() {
		return &tspb.ObjectResponse{Found: false}, nil
	}
	if req.Info != nil {
		fo.o.Info = append([]byte(nil), req.Info...)
	}
	if req.Collection != nil {
		fo.o.Collection = *req.Collection
	}
	if req.Name != nil {
		fo.o.Name = *req.Name
	}
	if req.GetVisibility() != tspb.Visibility_VISIBILITY_UNSPECIFIED {
		fo.o.Visibility = req.GetVisibility()
		fo.o.Recipients = append([]string(nil), req.GetRecipients()...)
		fo.o.RecipientsIncludeFriends = req.GetRecipientsIncludeFriends()
	}
	if req.GetMetaMergeJson() != "" {
		cur := map[string]json.RawMessage{}
		_ = json.Unmarshal([]byte(fo.o.MetaJson), &cur)
		patch := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(req.GetMetaMergeJson()), &patch); err != nil {
			return nil, status.Error(codes.InvalidArgument, "bad meta_merge_json")
		}
		for k, v := range patch {
			cur[k] = v
		}
		b, _ := json.Marshal(cur)
		fo.o.MetaJson = string(b)
	}
	if req.GetSetter() != "" {
		fo.o.Setter = req.GetSetter()
	}
	fo.o.UpdatedUnixMs = m.now()
	return &tspb.ObjectResponse{Found: true, Object: m.snapshot(fo, true, "")}, nil
}

func (m *mockTSServer) DeleteObjects(ctx context.Context, req *tspb.DeleteObjectsRequest) (*tspb.DeleteResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "DeleteObjects"); err != nil {
		return nil, err
	}
	wantNames := map[string]bool{}
	for _, n := range req.GetNames() {
		wantNames[n] = true
	}
	var del uint32
	for id, fo := range m.objs {
		if fo.o.GetTitle() != req.GetRef().GetTitle() || fo.o.GetNetwork() != req.GetRef().GetNetwork() {
			continue
		}
		if fo.o.GetOwner() != req.GetOwner() || fo.o.GetCollection() != req.GetCollection() {
			continue
		}
		if len(wantNames) > 0 && !wantNames[fo.o.GetName()] {
			continue
		}
		if fo.key != "" {
			m.bucket.mu.Lock()
			delete(m.bucket.data, fo.key)
			m.bucket.mu.Unlock()
		}
		delete(m.objs, id)
		del++
	}
	return &tspb.DeleteResponse{Deleted: del}, nil
}

func (m *mockTSServer) ListObjects(ctx context.Context, req *tspb.ListObjectsRequest) (*tspb.ListObjectsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "ListObjects"); err != nil {
		return nil, err
	}
	var filter map[string]any
	if req.GetMetaFilterJson() != "" {
		_ = json.Unmarshal([]byte(req.GetMetaFilterJson()), &filter)
	}
	var ranges map[string]map[string]float64
	if req.GetMetaRangeJson() != "" {
		_ = json.Unmarshal([]byte(req.GetMetaRangeJson()), &ranges)
	}
	ownerSet := map[string]bool{}
	for _, o := range req.GetOwners() {
		ownerSet[o] = true
	}
	exSet := map[string]bool{}
	for _, o := range req.GetExcludeOwners() {
		exSet[o] = true
	}
	colSet := map[string]bool{}
	if req.GetCollection() != "" {
		colSet[req.GetCollection()] = true
	}
	for _, c := range req.GetCollections() {
		colSet[c] = true
	}
	viewer := req.GetViewer()

	var matched []*fakeObj
	for _, fo := range m.objs {
		o := fo.o
		if o.GetTitle() != req.GetRef().GetTitle() || o.GetNetwork() != req.GetRef().GetNetwork() {
			continue
		}
		if !m.canRead(o, viewer) {
			continue
		}
		if exSet[o.GetOwner()] {
			continue
		}
		if !req.GetAllOwners() {
			if req.GetFriendsOfViewer() {
				if !(m.isFriend(o.GetOwner(), viewer) || (req.GetIncludeSelf() && o.GetOwner() == viewer)) {
					continue
				}
			} else if len(ownerSet) > 0 && !ownerSet[o.GetOwner()] {
				continue
			}
		}
		if req.GetReceived() {
			inRec := false
			for _, r := range o.GetRecipients() {
				if r == viewer {
					inRec = true
					break
				}
			}
			if !inRec {
				continue
			}
		}
		if len(colSet) > 0 && !colSet[o.GetCollection()] {
			continue
		}
		if req.GetCreatedAfterMs() > 0 && o.GetCreatedUnixMs() < req.GetCreatedAfterMs() {
			continue
		}
		if req.GetCreatedBeforeMs() > 0 && o.GetCreatedUnixMs() > req.GetCreatedBeforeMs() {
			continue
		}
		if req.GetUpdatedAfterMs() > 0 && o.GetUpdatedUnixMs() < req.GetUpdatedAfterMs() {
			continue
		}
		if req.GetUpdatedBeforeMs() > 0 && o.GetUpdatedUnixMs() > req.GetUpdatedBeforeMs() {
			continue
		}
		metaMap := map[string]any{}
		_ = json.Unmarshal([]byte(o.GetMetaJson()), &metaMap)
		if !matchFilter(metaMap, filter) || !matchRanges(metaMap, ranges) {
			continue
		}
		if strings.HasPrefix(req.GetSort(), "rating") && req.GetMinRatingCount() > 0 {
			slot := parseRatingSortSlot(req.GetSort())
			fr := fo.ratings[slot]
			if fr == nil || fr.count < req.GetMinRatingCount() {
				continue
			}
		}
		matched = append(matched, fo)
	}

	sort.Slice(matched, func(i, j int) bool {
		a, b := matched[i], matched[j]
		less := false
		switch s := req.GetSort(); {
		case s == "size":
			less = a.o.GetSize() < b.o.GetSize()
		case s == "created":
			less = a.o.GetCreatedUnixMs() < b.o.GetCreatedUnixMs()
		case s == "updated" || s == "":
			less = a.o.GetUpdatedUnixMs() < b.o.GetUpdatedUnixMs()
		case strings.HasPrefix(s, "rating_avg:"):
			sl := parseRatingSortSlot(s)
			less = ratingAvg(a.ratings[sl]) < ratingAvg(b.ratings[sl])
		case strings.HasPrefix(s, "rating:"):
			sl := parseRatingSortSlot(s)
			less = ratingTotal(a.ratings[sl]) < ratingTotal(b.ratings[sl])
		default:
			less = a.o.GetId() < b.o.GetId()
		}
		if req.GetAscending() {
			return less
		}
		return !less
	})

	total := uint32(len(matched))
	off := int(req.GetOffset())
	lim := int(req.GetLimit())
	if lim == 0 {
		lim = 100
	}
	if off >= len(matched) {
		matched = nil
	} else {
		matched = matched[off:min(off+lim, len(matched))]
	}
	out := make([]*tspb.Object, 0, len(matched))
	for _, fo := range matched {
		out = append(out, m.snapshot(fo, req.GetIncludeRatings(), viewer))
	}
	return &tspb.ListObjectsResponse{Objects: out, Hits: total}, nil
}

func parseRatingSortSlot(s string) int32 {
	_, tail, _ := strings.Cut(s, ":")
	n, _ := strconv.Atoi(tail)
	return int32(n)
}

func ratingTotal(fr *fakeRating) int64 {
	if fr == nil {
		return 0
	}
	return fr.total
}

func ratingAvg(fr *fakeRating) float64 {
	if fr == nil || fr.count == 0 {
		return 0
	}
	return float64(fr.total) / float64(fr.count)
}

func matchFilter(doc, filter map[string]any) bool {
	for k, want := range filter {
		got, ok := doc[k]
		if !ok {
			return false
		}
		switch w := want.(type) {
		case []any:
			gs, ok := got.([]any)
			if !ok {
				return false
			}
			for _, elem := range w {
				found := false
				for _, ge := range gs {
					if fmt.Sprint(ge) == fmt.Sprint(elem) {
						found = true
						break
					}
				}
				if !found {
					return false
				}
			}
		default:
			if fmt.Sprint(got) != fmt.Sprint(want) {
				return false
			}
		}
	}
	return true
}

func matchRanges(doc map[string]any, ranges map[string]map[string]float64) bool {
	for k, bounds := range ranges {
		raw, ok := doc[k]
		if !ok {
			return false
		}
		num, ok := raw.(float64)
		if !ok {
			return false
		}
		if ge, ok := bounds["ge"]; ok && num < ge {
			return false
		}
		if le, ok := bounds["le"]; ok && num > le {
			return false
		}
	}
	return true
}

func (m *mockTSServer) InitRating(ctx context.Context, req *tspb.InitRatingRequest) (*tspb.RatingResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "InitRating"); err != nil {
		return nil, err
	}
	fo, ok := m.objs[req.GetId()]
	if !ok {
		return &tspb.RatingResponse{Found: false}, nil
	}
	if _, exists := fo.ratings[req.GetSlot()]; !exists {
		pol := proto.Clone(req.GetPolicy()).(*tspb.RatingPolicy)
		fo.ratings[req.GetSlot()] = &fakeRating{
			policy: pol,
			total:  pol.GetInitialValue(),
			raters: map[string]int64{},
		}
	}
	return &tspb.RatingResponse{Found: true, Rating: m.ratingProto(req.GetId(), req.GetSlot(), fo.ratings[req.GetSlot()], "")}, nil
}

func (m *mockTSServer) RateObject(ctx context.Context, req *tspb.RateObjectRequest) (*tspb.RatingResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "RateObject"); err != nil {
		return nil, err
	}
	fo, ok := m.objs[req.GetId()]
	if !ok || !m.canRead(fo.o, req.GetRater()) {
		return &tspb.RatingResponse{Found: false}, nil
	}
	fr, exists := fo.ratings[req.GetSlot()]
	if !exists {
		if req.GetPolicy() == nil {
			return nil, status.Error(codes.InvalidArgument, "missing slot policy")
		}
		pol := proto.Clone(req.GetPolicy()).(*tspb.RatingPolicy)
		fr = &fakeRating{policy: pol, total: pol.GetInitialValue(), raters: map[string]int64{}}
		fo.ratings[req.GetSlot()] = fr
	}
	if fr.policy.GetDisableSelfRating() && req.GetRater() == fo.o.GetOwner() {
		return nil, status.Error(codes.PermissionDenied, "self-rating disabled")
	}
	val := req.GetValue()
	if fr.policy.GetRoundMinus() && val < 0 {
		val = 0
	}
	if fr.policy.RangeMin != nil && val < *fr.policy.RangeMin {
		return nil, status.Error(codes.InvalidArgument, "below range_min")
	}
	if fr.policy.RangeMax != nil && val > *fr.policy.RangeMax {
		return nil, status.Error(codes.InvalidArgument, "above range_max")
	}
	prev, rated := fr.raters[req.GetRater()]
	if rated {
		if fr.policy.GetLock() == "permanent" {
			return &tspb.RatingResponse{Found: true, Locked: true, Rating: m.ratingProto(req.GetId(), req.GetSlot(), fr, req.GetRater())}, nil
		}
		if fr.policy.GetModifiable() {
			fr.total = fr.total - prev + val
			fr.raters[req.GetRater()] = val
			return &tspb.RatingResponse{Found: true, Rating: m.ratingProto(req.GetId(), req.GetSlot(), fr, req.GetRater())}, nil
		}
	}
	fr.total += val
	fr.count++
	fr.raters[req.GetRater()] = val
	return &tspb.RatingResponse{Found: true, Rating: m.ratingProto(req.GetId(), req.GetSlot(), fr, req.GetRater())}, nil
}

func (m *mockTSServer) GetRatings(ctx context.Context, req *tspb.GetRatingsRequest) (*tspb.GetRatingsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "GetRatings"); err != nil {
		return nil, err
	}
	slotSet := map[int32]bool{}
	for _, sl := range req.GetSlots() {
		slotSet[sl] = true
	}
	var out []*tspb.Rating
	for _, id := range req.GetIds() {
		fo, ok := m.objs[id]
		if !ok || fo.o.GetNetwork() != req.GetNetwork() || !m.canRead(fo.o, req.GetViewer()) {
			continue
		}
		var slots []int
		for sl := range fo.ratings {
			if len(slotSet) == 0 || slotSet[sl] {
				slots = append(slots, int(sl))
			}
		}
		sort.Ints(slots)
		for _, sl := range slots {
			out = append(out, m.ratingProto(id, int32(sl), fo.ratings[int32(sl)], req.GetRater()))
		}
	}
	return &tspb.GetRatingsResponse{Ratings: out}, nil
}

func (m *mockTSServer) ResetRatings(ctx context.Context, req *tspb.ResetRatingsRequest) (*tspb.DeleteResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.checkAuth(ctx, "ResetRatings"); err != nil {
		return nil, err
	}
	fo, ok := m.objs[req.GetId()]
	if !ok {
		return &tspb.DeleteResponse{}, nil
	}
	slotSet := map[int32]bool{}
	for _, sl := range req.GetSlots() {
		slotSet[sl] = true
	}
	var reset uint32
	for sl, fr := range fo.ratings {
		if len(slotSet) > 0 && !slotSet[sl] {
			continue
		}
		fr.total = fr.policy.GetInitialValue()
		fr.count = 0
		fr.raters = map[string]int64{}
		reset++
	}
	return &tspb.DeleteResponse{Deleted: reset}, nil
}

// mockLinksServer serves accountv1.LinksServer over gRPC for 64-bit Switch PID <-> account resolution.
type mockLinksServer struct {
	accountv1.UnimplementedLinksServer
	mu       sync.Mutex
	key      string
	bySub    map[string]string // "%016x" -> account uuid
	byAcct   map[string]string // account uuid -> "%016x"
	lastNS   string
	reqCount int
}

func newMockLinksServer(key string, pidToAcct map[uint64]string) *mockLinksServer {
	s := &mockLinksServer{
		key:    key,
		bySub:  map[string]string{},
		byAcct: map[string]string{},
	}
	for pid, acct := range pidToAcct {
		sub := fmt.Sprintf("%016x", pid)
		s.bySub[sub] = acct
		s.byAcct[acct] = sub
	}
	return s
}

func (s *mockLinksServer) checkAuth(ctx context.Context) error {
	s.reqCount++
	if s.key != "" {
		md, _ := metadata.FromIncomingContext(ctx)
		vals := md.Get("x-internal-key")
		if len(vals) == 0 || vals[0] != s.key {
			return status.Error(codes.Unauthenticated, "bad core key")
		}
	}
	return nil
}

func (s *mockLinksServer) GetLinkBySubject(ctx context.Context, req *accountv1.GetLinkBySubjectRequest) (*accountv1.GetLinkBySubjectResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkAuth(ctx); err != nil {
		return nil, err
	}
	s.lastNS = req.GetNamespace()
	if req.GetNamespace() != "switch" {
		return nil, status.Error(codes.NotFound, "wrong namespace")
	}
	acct, ok := s.bySub[req.GetSubjectId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "no link")
	}
	return &accountv1.GetLinkBySubjectResponse{
		AccountId: acct,
		SubjectId: req.GetSubjectId(),
		State:     accountv1.LinkState_LINK_STATE_ACTIVE,
	}, nil
}

func (s *mockLinksServer) GetActiveLinkByAccount(ctx context.Context, req *accountv1.GetActiveLinkByAccountRequest) (*accountv1.GetLinkBySubjectResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkAuth(ctx); err != nil {
		return nil, err
	}
	s.lastNS = req.GetNamespace()
	sub, ok := s.byAcct[req.GetAccountId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "no link")
	}
	return &accountv1.GetLinkBySubjectResponse{
		AccountId: req.GetAccountId(),
		SubjectId: sub,
		State:     accountv1.LinkState_LINK_STATE_ACTIVE,
	}, nil
}

// testHarness runs real gRPC servers for title-storage and account Links + fake S3 bucket.
type testHarness struct {
	ts    *mockTSServer
	links *mockLinksServer
	store *Store
}

func newTestHarness(t *testing.T, pids map[uint64]string) *testHarness {
	t.Helper()
	ts := newMockTSServer("ts-secret")
	links := newMockLinksServer("core-secret", pids)

	tsLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tsSrv := grpc.NewServer()
	tspb.RegisterTitleStorageServer(tsSrv, ts)
	go func() { _ = tsSrv.Serve(tsLn) }()

	coreLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	coreSrv := grpc.NewServer()
	accountv1.RegisterLinksServer(coreSrv, links)
	go func() { _ = coreSrv.Serve(coreLn) }()

	store, err := Dial(Config{Title: "mario-kart-8-deluxe", Name: "Mario Kart 8 Deluxe", MaxObjectBytes: 8 << 20},
		tsLn.Addr().String(), "ts-secret", coreLn.Addr().String(), "core-secret")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		tsSrv.Stop()
		coreSrv.Stop()
		ts.bucket.srv.Close()
	})

	return &testHarness{ts: ts, links: links, store: store}
}

package protocols

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/internal/lb"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
	"github.com/openpak/switch-nex/rmc"
)

// mapID implements lb.Identity over an in-memory map for protocol wire tests.
type mapID map[uint64]string

func (m mapID) Account(_ context.Context, pid uint64) (string, error) {
	if a, ok := m[pid]; ok {
		return a, nil
	}
	return "", lb.ErrNoLink
}

func (m mapID) PID(_ context.Context, account string) (uint64, error) {
	for p, a := range m {
		if a == account {
			return p, nil
		}
	}
	return 0, lb.ErrNoLink
}

// wireMockTS is a lightweight mock title-storage gRPC server for protocols RMC round-trip tests.
type wireMockTS struct {
	tspb.UnimplementedTitleStorageServer
	mu      sync.Mutex
	next    uint64
	objs    map[uint64]*tspb.Object
	pending map[uint64]*tspb.PrepareUploadRequest
	ratings map[uint64]map[int32]*tspb.Rating
}

func newWireCoreDS(t *testing.T, title string, ids mapID) (*coredatastore.Store, *wireMockTS) {
	t.Helper()
	srv := &wireMockTS{
		next:    500,
		objs:    map[uint64]*tspb.Object{},
		pending: map[uint64]*tspb.PrepareUploadRequest{},
		ratings: map[uint64]map[int32]*tspb.Rating{},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	tspb.RegisterTitleStorageServer(gs, srv)
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)

	client, cc, err := coredatastore.DialTitleStorage(ln.Addr().String(), "k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cc.Close() })

	return &coredatastore.Store{
		Cfg: coredatastore.Config{Title: title, Name: title, Network: "switch"},
		TS:  client,
		IDs: ids,
	}, srv
}

func (m *wireMockTS) PrepareUpload(_ context.Context, req *tspb.PrepareUploadRequest) (*tspb.PrepareUploadResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	id := m.next
	m.pending[id] = proto.Clone(req).(*tspb.PrepareUploadRequest)
	return &tspb.PrepareUploadResponse{
		Id:         id,
		Method:     "POST",
		PutUrl:     "http://title-storage.openpak.org/title-storage",
		FormFields: map[string]string{"key": strconv.FormatUint(id, 10), "policy": "p"},
	}, nil
}

func (m *wireMockTS) CompleteUpload(_ context.Context, req *tspb.CompleteUploadRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.pending[req.GetId()]
	if !ok {
		return nil, status.Error(codes.NotFound, "no pending")
	}
	delete(m.pending, req.GetId())
	o := &tspb.Object{
		Id:            req.GetId(),
		Title:         p.GetRef().GetTitle(),
		Owner:         p.GetOwner(),
		Collection:    p.GetCollection(),
		Name:          strconv.FormatUint(req.GetId(), 10),
		Info:          append([]byte(nil), p.GetInfo()...),
		MetaJson:      p.GetMetaJson(),
		Size:          p.GetSize(),
		Visibility:    p.GetVisibility(),
		Network:       p.GetRef().GetNetwork(),
		CreatedUnixMs: 1_700_000_000_000,
		UpdatedUnixMs: 1_700_000_000_000,
		Blob:          true,
		GetUrl:        "http://title-storage.openpak.org/title-storage/" + strconv.FormatUint(req.GetId(), 10),
		Recipients:    append([]string(nil), p.GetRecipients()...),
	}
	m.objs[o.Id] = o
	return &tspb.ObjectResponse{Found: true, Object: proto.Clone(o).(*tspb.Object)}, nil
}

func (m *wireMockTS) PutObject(_ context.Context, req *tspb.PutObjectRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	id := m.next
	o := &tspb.Object{
		Id:            id,
		Title:         req.GetRef().GetTitle(),
		Owner:         req.GetOwner(),
		Collection:    req.GetCollection(),
		Name:          strconv.FormatUint(id, 10),
		Info:          append([]byte(nil), req.GetInfo()...),
		MetaJson:      req.GetMetaJson(),
		Visibility:    req.GetVisibility(),
		Network:       req.GetRef().GetNetwork(),
		CreatedUnixMs: 1_700_000_000_000,
		UpdatedUnixMs: 1_700_000_000_000,
		Recipients:    append([]string(nil), req.GetRecipients()...),
	}
	m.objs[id] = o
	return &tspb.ObjectResponse{Found: true, Object: proto.Clone(o).(*tspb.Object)}, nil
}

func (m *wireMockTS) GetObjectByID(_ context.Context, req *tspb.GetObjectByIDRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[req.GetId()]
	if !ok {
		return &tspb.ObjectResponse{Found: false}, nil
	}
	cp := proto.Clone(o).(*tspb.Object)
	if req.GetIncludeRatings() {
		for _, r := range m.ratings[o.Id] {
			cp.Ratings = append(cp.Ratings, proto.Clone(r).(*tspb.Rating))
		}
	}
	return &tspb.ObjectResponse{Found: true, Object: cp}, nil
}

func (m *wireMockTS) ListObjects(_ context.Context, req *tspb.ListObjectsRequest) (*tspb.ListObjectsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var filter map[string]any
	if req.GetMetaFilterJson() != "" {
		_ = json.Unmarshal([]byte(req.GetMetaFilterJson()), &filter)
	}
	var out []*tspb.Object
	for _, o := range m.objs {
		if req.GetCollection() != "" && o.GetCollection() != req.GetCollection() {
			continue
		}
		if len(req.GetOwners()) > 0 {
			hit := false
			for _, ow := range req.GetOwners() {
				if o.GetOwner() == ow {
					hit = true
				}
			}
			if !hit {
				continue
			}
		}
		if len(filter) > 0 {
			doc := map[string]any{}
			_ = json.Unmarshal([]byte(o.GetMetaJson()), &doc)
			ok := true
			for k, want := range filter {
				got, has := doc[k]
				if !has || fmt.Sprint(got) != fmt.Sprint(want) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		cp := proto.Clone(o).(*tspb.Object)
		if req.GetIncludeRatings() {
			for _, r := range m.ratings[o.Id] {
				cp.Ratings = append(cp.Ratings, proto.Clone(r).(*tspb.Rating))
			}
		}
		out = append(out, cp)
	}
	ratingTotal := func(o *tspb.Object, slot int32) int64 {
		for _, rt := range m.ratings[o.Id] {
			if rt.GetSlot() == slot {
				return rt.GetTotal()
			}
		}
		return 0
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		var less bool
		switch s := req.GetSort(); {
		case s == "created":
			less = a.GetCreatedUnixMs() < b.GetCreatedUnixMs()
		case strings.HasPrefix(s, "rating:"):
			sl, _ := strconv.Atoi(strings.TrimPrefix(s, "rating:"))
			less = ratingTotal(a, int32(sl)) < ratingTotal(b, int32(sl))
		default:
			less = a.GetId() < b.GetId()
		}
		if req.GetAscending() {
			return less
		}
		return !less
	})
	hits := uint32(len(out))
	off := int(req.GetOffset())
	lim := int(req.GetLimit())
	if off >= len(out) {
		out = nil
	} else if lim > 0 && off+lim < len(out) {
		out = out[off : off+lim]
	} else if off > 0 {
		out = out[off:]
	}
	return &tspb.ListObjectsResponse{Objects: out, Hits: hits}, nil
}

func (m *wireMockTS) UpdateObjectMeta(_ context.Context, req *tspb.UpdateObjectMetaRequest) (*tspb.ObjectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[req.GetId()]
	if !ok {
		return &tspb.ObjectResponse{Found: false}, nil
	}
	if req.Info != nil {
		o.Info = append([]byte(nil), req.Info...)
	}
	if req.Collection != nil {
		o.Collection = *req.Collection
	}
	if req.GetMetaMergeJson() != "" {
		cur := map[string]json.RawMessage{}
		_ = json.Unmarshal([]byte(o.MetaJson), &cur)
		patch := map[string]json.RawMessage{}
		_ = json.Unmarshal([]byte(req.GetMetaMergeJson()), &patch)
		for k, v := range patch {
			cur[k] = v
		}
		b, _ := json.Marshal(cur)
		o.MetaJson = string(b)
	}
	return &tspb.ObjectResponse{Found: true, Object: proto.Clone(o).(*tspb.Object)}, nil
}

func (m *wireMockTS) DeleteObjects(_ context.Context, req *tspb.DeleteObjectsRequest) (*tspb.DeleteResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var del uint32
	for id, o := range m.objs {
		if o.GetOwner() == req.GetOwner() && o.GetCollection() == req.GetCollection() {
			for _, n := range req.GetNames() {
				if o.GetName() == n {
					delete(m.objs, id)
					delete(m.ratings, id)
					del++
				}
			}
		}
	}
	return &tspb.DeleteResponse{Deleted: del}, nil
}

func (m *wireMockTS) InitRating(_ context.Context, req *tspb.InitRatingRequest) (*tspb.RatingResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ratings[req.GetId()] == nil {
		m.ratings[req.GetId()] = map[int32]*tspb.Rating{}
	}
	rt := &tspb.Rating{
		Id:           req.GetId(),
		Slot:         req.GetSlot(),
		Total:        req.GetPolicy().GetInitialValue(),
		InitialValue: req.GetPolicy().GetInitialValue(),
		Policy:       req.GetPolicy(),
	}
	m.ratings[req.GetId()][req.GetSlot()] = rt
	return &tspb.RatingResponse{Found: true, Rating: proto.Clone(rt).(*tspb.Rating)}, nil
}

func (m *wireMockTS) RateObject(_ context.Context, req *tspb.RateObjectRequest) (*tspb.RatingResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ratings[req.GetId()] == nil {
		m.ratings[req.GetId()] = map[int32]*tspb.Rating{}
	}
	rt := m.ratings[req.GetId()][req.GetSlot()]
	if rt == nil {
		rt = &tspb.Rating{Id: req.GetId(), Slot: req.GetSlot(), Policy: proto.Clone(req.GetPolicy()).(*tspb.RatingPolicy)}
		m.ratings[req.GetId()][req.GetSlot()] = rt
	}
	if rt.Rated && rt.GetPolicy().GetModifiable() {
		rt.Total = rt.Total - rt.RaterValue + req.GetValue()
	} else {
		rt.Total += req.GetValue()
		rt.Count++
	}
	rt.Rated = true
	rt.RaterValue = req.GetValue()
	return &tspb.RatingResponse{Found: true, Rating: proto.Clone(rt).(*tspb.Rating)}, nil
}

func (m *wireMockTS) GetRatings(_ context.Context, req *tspb.GetRatingsRequest) (*tspb.GetRatingsResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*tspb.Rating
	for _, id := range req.GetIds() {
		for _, rt := range m.ratings[id] {
			out = append(out, proto.Clone(rt).(*tspb.Rating))
		}
	}
	return &tspb.GetRatingsResponse{Ratings: out}, nil
}

func (m *wireMockTS) ResetRatings(_ context.Context, req *tspb.ResetRatingsRequest) (*tspb.DeleteResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rt := range m.ratings[req.GetId()] {
		rt.Total = rt.InitialValue
		rt.Count = 0
		rt.Rated = false
	}
	return &tspb.DeleteResponse{Deleted: 1}, nil
}

func buildPreparePost(name string, dataType uint16, size uint32, slot uint16, metaBin []byte) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(size)
		w.String(name)
		w.U16(dataType)
		w.QBuffer(metaBin)
		w.StructOf(0, func(w *rmc.Writer) { w.U8(0); w.EmptyList() }) // public
		w.StructOf(0, func(w *rmc.Writer) { w.U8(3); w.EmptyList() }) // private delete
		w.U32(0)                                                      // flag
		w.U16(90)                                                     // period
		w.U32(0)                                                      // referDataId
		w.List(1)
		w.String("ghost")
		// 1 rating init param (slot 0, initial 10)
		w.List(1)
		w.StructOf(0, func(w *rmc.Writer) {
			w.U8(0) // slot 0
			w.StructOf(0, func(w *rmc.Writer) {
				w.U8(0)   // flag
				w.U8(0)   // internalFlag
				w.U8(0)   // lockType
				w.U64(10) // initialValue
				w.U32(0)  // rangeMin
				w.U32(0)  // rangeMax
				w.U8(0)   // periodHour
				w.U16(0)  // periodDuration
			})
		})
		w.StructOf(0, func(w *rmc.Writer) {
			w.U16(slot)
			w.Bool(true)
		})
	})
	return w.Bytes()
}

func TestCoreDataStoreRMCRoundTrip(t *testing.T) {
	const (
		pid1 uint64 = 0xAAAAAAAAAAAA0001
		pid2 uint64 = 0xAAAAAAAAAAAA0002
	)
	ids := mapID{pid1: "acct-1", pid2: "acct-2"}
	store, _ := newWireCoreDS(t, "mario-kart-8-deluxe", ids)

	e := testEnv()
	e.DataStore = DSOff // even with DSOff, CoreDataStore enables ProtoDataStore (MK8D without local S3)
	e.CoreDataStore = store
	e.DataStoreTrace = true

	// 1. PreparePostObject (0x18)
	postBody := dsCall(t, e, pid1, 0x18, buildPreparePost("mk8d-ghost", 12, 2048, 4, []byte{0xCA, 0xFE}))
	pr := rmc.NewReader(postBody)
	_, pi, err := pr.Struct()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := pi.U64()
	putURL, _ := pi.String()
	if id == 0 || putURL == "" {
		t.Fatalf("PreparePostObject returned id=%d url=%q", id, putURL)
	}

	// 2. CompletePostObject (0x1A)
	cw := rmc.NewWriter()
	cw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.Bool(true) })
	dsCall(t, e, pid1, 0x1A, cw.Bytes())

	// 3. PrepareGetObject (0x19) by ID
	getResp := dsCall(t, e, pid2, 0x19, getBody(id))
	gr := rmc.NewReader(getResp)
	_, gi, _ := gr.Struct()
	getURL, _ := gi.String()
	_, _ = gi.ListHeader() // headers
	sz, _ := gi.U32()
	_, _ = gi.Buffer()
	gotID, _ := gi.U64()
	if getURL == "" || sz != 2048 || gotID != id {
		t.Fatalf("PrepareGetObject: url=%q sz=%d id=%d", getURL, sz, gotID)
	}

	// 4. GetMeta (0x08) with ResultOption = Tags|Ratings|MetaBinary (0x7)
	mw := rmc.NewWriter()
	mw.StructOf(0, func(w *rmc.Writer) {
		w.U64(id)
		w.StructOf(0, func(w *rmc.Writer) { w.U64(0); w.U16(0) })
		w.U8(0x07)
	})
	metaResp := dsCall(t, e, pid2, 0x08, mw.Bytes())
	mr := rmc.NewReader(metaResp)
	_, mi, _ := mr.Struct()
	mid, _ := mi.U64()
	owner, _ := mi.U64()
	msz, _ := mi.U32()
	name, _ := mi.String()
	dt, _ := mi.U16()
	metaBin, _ := mi.QBuffer()
	if mid != id || owner != pid1 || msz != 2048 || name != "mk8d-ghost" || dt != 12 || !bytes.Equal(metaBin, []byte{0xCA, 0xFE}) {
		t.Fatalf("GetMeta: id=%d owner=%d sz=%d name=%q dt=%d meta=%x", mid, owner, msz, name, dt, metaBin)
	}

	// 5. GetPersistenceInfo (0x1D) & GetPersistenceInfos (0x1E)
	pw := rmc.NewWriter()
	pw.U64(pid1)
	pw.U16(4)
	pResp := dsCall(t, e, pid2, 0x1D, pw.Bytes())
	_, pStruct, _ := rmc.NewReader(pResp).Struct()
	po, _ := pStruct.U64()
	ps, _ := pStruct.U16()
	pd, _ := pStruct.U64()
	if po != pid1 || ps != 4 || pd != id {
		t.Fatalf("GetPersistenceInfo: owner=%d slot=%d id=%d", po, ps, pd)
	}

	// 6. ChangeMeta (0x26) — rename and update meta binary
	cmw := rmc.NewWriter()
	cmw.StructOf(0, func(w *rmc.Writer) {
		w.U64(id)
		w.U32(coredatastore.ModFlagName | coredatastore.ModFlagMetaBinary)
		w.String("renamed-ghost")
		w.StructOf(0, func(w *rmc.Writer) { w.U8(0); w.EmptyList() })
		w.StructOf(0, func(w *rmc.Writer) { w.U8(3); w.EmptyList() })
		w.U16(0)
		w.QBuffer([]byte{0xAA, 0xBB})
		w.EmptyList()
		w.U64(0)
		w.U32(0)
		w.U16(0)
		w.U8(0)
	})
	dsCall(t, e, pid1, 0x26, cmw.Bytes())

	// 7. RateObject (0x0F) + GetRating (0x10) + GetRatingWithLog (0x17) + ResetRating (0x12)
	rw := rmc.NewWriter()
	rw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U8(0) })
	rw.StructOf(0, func(w *rmc.Writer) { w.U32(7); w.U64(0) })
	rw.Bool(true)
	rateResp := dsCall(t, e, pid2, 0x0F, rw.Bytes())
	_, ri, _ := rmc.NewReader(rateResp).Struct()
	totalVal, _ := ri.I64()
	cnt, _ := ri.U32()
	if totalVal != 17 || cnt != 1 {
		t.Fatalf("RateObject: total=%d count=%d", totalVal, cnt)
	}

	grw := rmc.NewWriter()
	grw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U8(0) })
	grw.U64(0)
	logResp := dsCall(t, e, pid2, 0x17, grw.Bytes())
	lr := rmc.NewReader(logResp)
	_, _, _ = lr.Struct() // rating info
	_, rl, _ := lr.Struct()
	isRated, _ := rl.Bool()
	rpid, _ := rl.U64()
	if !isRated || rpid != pid2 {
		t.Fatalf("GetRatingWithLog: rated=%v pid=%d", isRated, rpid)
	}

	dsCall(t, e, pid1, 0x12, grw.Bytes())

	// 8. SearchObject (0x0C)
	sw := rmc.NewWriter()
	sw.StructOf(0, func(w *rmc.Writer) {
		w.U8(coredatastore.SearchTypePublic)
		w.EmptyList()
		w.U8(0)
		w.EmptyList()
		w.U16(12)
		for range 4 {
			w.U64(0)
		}
		w.U32(0)
		w.EmptyList()
		w.U8(0)
		w.U8(0)
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(10) })
		w.U8(0x07)
		w.U32(0)
	})
	sr := rmc.NewReader(dsCall(t, e, pid2, 0x0C, sw.Bytes()))
	_, sStruct, _ := sr.Struct()
	sTotal, _ := sStruct.U32()
	sCount, _ := sStruct.ListHeader()
	if sTotal != 1 || sCount != 1 {
		t.Fatalf("SearchObject: total=%d count=%d", sTotal, sCount)
	}

	// 9. PostMetaBinary (0x15) + TouchObject (0x16) + DeleteObject (0x04)
	pmResp := dsCall(t, e, pid1, 0x15, buildPreparePost("meta-only", 20, 0, coredatastore.NoPersistenceSlot, []byte{1}))
	pmID, _ := rmc.NewReader(pmResp).U64()
	if pmID == 0 {
		t.Fatal("PostMetaBinary returned 0")
	}
	tw := rmc.NewWriter()
	tw.StructOf(0, func(w *rmc.Writer) { w.U64(pmID); w.U32(0); w.U64(0) })
	dsCall(t, e, pid2, 0x16, tw.Bytes())

	dw := rmc.NewWriter()
	dw.StructOf(0, func(w *rmc.Writer) { w.U64(pmID); w.U64(0) })
	dsCall(t, e, pid1, 0x04, dw.Bytes())
	if _, _, code := decodeResponse(Dispatch(e, conn(pid2), request(ProtoDataStore, 0x16, tw.Bytes()))); code != rmc.ResultDataStoreNotFound {
		t.Fatalf("expected NotFound after DeleteObject, got 0x%X", code)
	}
}

func TestSmashOnlineDataStore(t *testing.T) {
	const title = "super-smash-bros-ultimate"
	store, _ := newWireCoreDS(t, title, mapID{7: "acct-7"})
	e := testEnv()
	e.Name, e.DataStore = title, DSEmptyList

	want42 := rmc.NewWriter()
	want42.StructOf(0, func(w *rmc.Writer) { w.EmptyList() })
	want42.StructOf(0, func(w *rmc.Writer) { w.U16(0) })

	want54 := rmc.NewWriter()
	want54.EmptyList()
	want54.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(0); w.U32(0); w.U64(0) })

	want5F := rmc.NewWriter()
	want5F.StructOf(0, func(w *rmc.Writer) { w.Bool(false) })

	req42 := rmc.NewWriter()
	req42.StructOf(0, func(w *rmc.Writer) {
		w.String("en")
		w.U16(0xFFFF)
		w.U8(4)
		w.U8(3)
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(100) })
		w.EmptyList()
	})

	for _, backend := range []*coredatastore.Store{nil, store} {
		e.CoreDataStore = backend
		for _, tc := range []struct {
			method uint32
			req    []byte
			want   []byte
		}{
			{0x3C, nil, []byte{0, 0, 0, 0}},
			{0x3D, nil, []byte{0, 0, 0, 0}},
			{0x42, req42.Bytes(), want42.Bytes()},
			{0x50, nil, []byte{0, 0, 0, 0}},
			{0x52, make([]byte, 30), nil},
			{0x53, make([]byte, 36), nil},
			{0x53, make([]byte, 60), nil},
			{0x5E, make([]byte, 7), nil},
			{0x61, make([]byte, 2723), nil},
			{0x54, nil, want54.Bytes()},
			{0x5F, nil, want5F.Bytes()},
		} {
			body := dsCall(t, e, 7, tc.method, tc.req)
			if !bytes.Equal(body, tc.want) {
				t.Fatalf("backend=%v method %#x: got %x want %x", backend != nil, tc.method, body, tc.want)
			}
		}
	}
	if _, _, code := decodeResponse(Dispatch(e, conn(7), request(ProtoDataStore, 0x18, nil))); code != rmc.ResultDataStoreInvalidArg {
		t.Fatalf("standard method bypassed core: %#x", code)
	}
	for _, tc := range []struct {
		title  string
		method uint32
	}{
		{title, 0x32},
		{title, 0x62},
		{"monopoly", 0x61}, {"monopoly", 0x5F}, {"monopoly", 0x5E},
		{"monopoly", 0x54}, {"monopoly", 0x53}, {"monopoly", 0x52},
		{"monopoly", 0x50}, {"monopoly", 0x42}, {"monopoly", 0x3C}, {"monopoly", 0x3D},
	} {
		e.Name = tc.title
		if _, _, code := decodeResponse(Dispatch(e, conn(7), request(ProtoDataStore, tc.method, nil))); code != rmc.ResultNotImplemented {
			t.Fatalf("%s method %#x: unexpected fallback %#x", tc.title, tc.method, code)
		}
	}
}

func TestSmashQuickplayDiagnosticLogs(t *testing.T) {
	const title = "super-smash-bros-ultimate"
	store, _ := newWireCoreDS(t, title, mapID{7: "acct-7"})
	e := testEnv()
	e.Name, e.DataStore, e.CoreDataStore = title, DSEmptyList, store

	var buf bytes.Buffer
	prevOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prevOut)

	// 0x73/0x52: valid 30B Struct{u8, u32, u32, u32, u64, u32} -> empty success + numeric fields logged.
	w52 := rmc.NewWriter()
	w52.StructOf(0, func(w *rmc.Writer) {
		w.U8(1)
		w.U32(1460)
		w.U32(123)
		w.U32(1460)
		w.U64(0)
		w.U32(1)
	})
	if len(w52.Bytes()) != 30 {
		t.Fatalf("0x52 test payload len=%d, want 30", len(w52.Bytes()))
	}
	if body := dsCall(t, e, 7, 0x52, w52.Bytes()); len(body) != 0 {
		t.Fatalf("0x52 returned %x, want empty", body)
	}
	if got := buf.String(); !strings.Contains(got, "smash: 0x73/0x52") ||
		!strings.Contains(got, "f0=1 f1=1460 f2=123 f3=1460 f4_nz=false f5=1 rem=0") {
		t.Fatalf("unexpected 0x52 log: %q", got)
	}

	// 0x73/0x32: outer NEX struct framing logged, still returns NotImplemented.
	buf.Reset()
	w32 := rmc.NewWriter()
	w32.StructOf(1, func(w *rmc.Writer) {
		w.Raw(make([]byte, 1285))
	})
	if _, _, code := decodeResponse(Dispatch(e, conn(7), request(ProtoDataStore, 0x32, w32.Bytes()))); code != rmc.ResultNotImplemented {
		t.Fatalf("0x32 code=%#x, want NotImplemented", code)
	}
	if got := buf.String(); !strings.Contains(got, "smash: 0x73/0x32") ||
		!strings.Contains(got, "len=1290 struct_v=1 struct_len=1285 trailing=0") {
		t.Fatalf("unexpected 0x32 log: %q", got)
	}
}

func TestCoreDataStorePreservesTitleExtensions(t *testing.T) {
	ids := mapID{7: "acct-7"}
	store, _ := newWireCoreDS(t, "test-title", ids)

	splat := testEnv()
	splat.DataStore = DSEmptySuccess
	splat.CoreDataStore = store
	for _, method := range []uint32{0x31, 0x3D, 0x42, 0x45} {
		if body := dsCall(t, splat, 7, method, nil); len(body) != 0 {
			t.Fatalf("method %#x: expected empty success, got %x", method, body)
		}
	}
	if _, _, code := decodeResponse(Dispatch(splat, conn(7), request(ProtoDataStore, 0x18, nil))); code != rmc.ResultDataStoreInvalidArg {
		t.Fatalf("malformed standard method bypassed core: %#x", code)
	}

	// SMO (DSBalloonErrors): balloon methods 0x2F..0x35 route to smoDataStore (malformed 0x30 -> InvalidArg).
	smo := testEnv()
	smo.DataStore = DSBalloonErrors
	smo.CoreDataStore = store
	if _, _, code := decodeResponse(Dispatch(smo, conn(7), request(ProtoDataStore, 0x30, nil))); code != rmc.ResultDataStoreInvalidArg {
		t.Fatalf("SMO balloon method 0x30: got 0x%X, want DataStore::InvalidArgument", code)
	}

	// SMM2 (DSSMM2): custom SMM2 methods (0x3C CanPostCourse) still hit smm2DataStore,
	// while generic PostMetaBinary (0x15) hits CoreDataStore.
	smm2 := testEnv()
	smm2.DataStore = DSSMM2
	smm2.CoreDataStore = store
	canPost := dsCall(t, smm2, 7, 0x3C, nil)
	r := rmc.NewReader(canPost)
	ok, err := r.Bool()
	if err != nil || !ok {
		t.Fatalf("SMM2 CanPostCourse: ok=%v err=%v", ok, err)
	}
	pmResp := dsCall(t, smm2, 7, 0x15, buildPreparePost("generic-obj", 1, 0, coredatastore.NoPersistenceSlot, nil))
	if id, _ := rmc.NewReader(pmResp).U64(); id == 0 {
		t.Fatal("SMM2 generic PostMetaBinary did not route to CoreDataStore")
	}

	// StrikersInit: when CoreDataStore is attached, ProtoDataStore routes to CoreDataStore
	// instead of strikersHandler.
	strikers := testEnv()
	strikers.DataStore = DSEmptyList
	strikers.StrikersInit = true
	strikers.CoreDataStore = store
	pmStrikers := dsCall(t, strikers, 7, 0x15, buildPreparePost("strikers-obj", 1, 0, coredatastore.NoPersistenceSlot, nil))
	if id, _ := rmc.NewReader(pmStrikers).U64(); id == 0 {
		t.Fatal("Strikers with CoreDataStore did not route PostMetaBinary to CoreDataStore")
	}
}

func TestCoreDataStoreRMCBatchAndPersistenceMethods(t *testing.T) {
	const (
		pid1 uint64 = 0xBBBBBBBBBBBB0001
		pid2 uint64 = 0xBBBBBBBBBBBB0002
	)
	store, _ := newWireCoreDS(t, "test-batch", mapID{pid1: "acct-1", pid2: "acct-2"})
	e := testEnv()
	e.DataStore = DSStub
	e.CoreDataStore = store

	// Prepare two blob objects and complete both via CompletePostObjects (0x25).
	post1 := dsCall(t, e, pid1, 0x18, buildPreparePost("b1", 1, 100, coredatastore.NoPersistenceSlot, []byte{1}))
	_, s1, _ := rmc.NewReader(post1).Struct()
	id1, _ := s1.U64()
	post2 := dsCall(t, e, pid1, 0x18, buildPreparePost("b2", 1, 200, coredatastore.NoPersistenceSlot, []byte{2}))
	_, s2, _ := rmc.NewReader(post2).Struct()
	id2, _ := s2.U64()

	cpw := rmc.NewWriter()
	cpw.List(2)
	cpw.U64(id1)
	cpw.U64(id2)
	dsCall(t, e, pid1, 0x25, cpw.Bytes())

	// GetObjectInfos (0x2D) for [id1, 99999, id2] -> 2 infos, 3 results.
	oiw := rmc.NewWriter()
	oiw.List(3)
	oiw.U64(id1)
	oiw.U64(99999)
	oiw.U64(id2)
	oir := rmc.NewReader(dsCall(t, e, pid2, 0x2D, oiw.Bytes()))
	nInfos, _ := oir.ListHeader()
	if nInfos != 2 {
		t.Fatalf("GetObjectInfos count=%d, want 2", nInfos)
	}
	for range nInfos {
		_, _, _ = oir.Struct()
	}
	nRes, _ := oir.ListHeader()
	if nRes != 3 {
		t.Fatalf("GetObjectInfos results=%d, want 3", nRes)
	}
	r0, _ := oir.U32()
	r1, _ := oir.U32()
	r2, _ := oir.U32()
	if r0 != resultSuccess || r1 != resultNotFoundInList || r2 != resultSuccess {
		t.Fatalf("GetObjectInfos results: %x %x %x", r0, r1, r2)
	}

	// GetMetas (0x09) & GetSpecificMeta (0x1C).
	gmw := rmc.NewWriter()
	gmw.List(2)
	gmw.U64(id1)
	gmw.U64(99999)
	gmw.StructOf(0, func(w *rmc.Writer) {
		w.U64(0)
		w.StructOf(0, func(w *rmc.Writer) { w.U64(0); w.U16(0) })
		w.U8(0x04)
	})
	gmr := rmc.NewReader(dsCall(t, e, pid2, 0x09, gmw.Bytes()))
	if n, _ := gmr.ListHeader(); n != 1 {
		t.Fatalf("GetMetas found=%d, want 1", n)
	}

	smw := rmc.NewWriter()
	smw.StructOf(0, func(w *rmc.Writer) {
		w.List(2)
		w.U64(id1)
		w.U64(id2)
	})
	smr := rmc.NewReader(dsCall(t, e, pid2, 0x1C, smw.Bytes()))
	if n, _ := smr.ListHeader(); n != 2 {
		t.Fatalf("GetSpecificMeta count=%d, want 2", n)
	}

	// PerpetuateObject (0x1F) + GetPersistenceInfos (0x1E) + UnperpetuateObject (0x20).
	perpw := rmc.NewWriter()
	perpw.U16(2)
	perpw.U64(id1)
	perpw.Bool(false)
	dsCall(t, e, pid1, 0x1F, perpw.Bytes())

	pisw := rmc.NewWriter()
	pisw.U64(pid1)
	pisw.List(2)
	pisw.U16(2)
	pisw.U16(9)
	pisr := rmc.NewReader(dsCall(t, e, pid2, 0x1E, pisw.Bytes()))
	if n, _ := pisr.ListHeader(); n != 1 {
		t.Fatalf("GetPersistenceInfos found=%d, want 1", n)
	}

	unpw := rmc.NewWriter()
	unpw.U16(2)
	unpw.Bool(false)
	dsCall(t, e, pid1, 0x20, unpw.Bytes())

	// RateObjects (0x28) + GetRatings (0x11) + ResetRatings (0x13).
	row := rmc.NewWriter()
	row.List(2)
	row.StructOf(0, func(w *rmc.Writer) { w.U64(id1); w.U8(0) })
	row.StructOf(0, func(w *rmc.Writer) { w.U64(id2); w.U8(0) })
	row.List(2)
	row.StructOf(0, func(w *rmc.Writer) { w.U32(3); w.U64(0) })
	row.StructOf(0, func(w *rmc.Writer) { w.U32(4); w.U64(0) })
	row.Bool(false)
	row.Bool(true)
	ror := rmc.NewReader(dsCall(t, e, pid2, 0x28, row.Bytes()))
	if n, _ := ror.ListHeader(); n != 2 {
		t.Fatalf("RateObjects count=%d, want 2", n)
	}

	grsw := rmc.NewWriter()
	grsw.List(2)
	grsw.U64(id1)
	grsw.U64(id2)
	grsw.U64(0)
	grsr := rmc.NewReader(dsCall(t, e, pid2, 0x11, grsw.Bytes()))
	if n, _ := grsr.ListHeader(); n != 2 {
		t.Fatalf("GetRatings count=%d, want 2", n)
	}

	rrsw := rmc.NewWriter()
	rrsw.List(2)
	rrsw.U64(id1)
	rrsw.U64(id2)
	rrsw.Bool(false)
	rrsr := rmc.NewReader(dsCall(t, e, pid1, 0x13, rrsw.Bytes()))
	if n, _ := rrsr.ListHeader(); n != 2 {
		t.Fatalf("ResetRatings count=%d, want 2", n)
	}

	// ChangeMetas (0x27) + DeleteObjects (0x05).
	cmsw := rmc.NewWriter()
	cmsw.List(1)
	cmsw.U64(id1)
	cmsw.List(1)
	cmsw.StructOf(0, func(w *rmc.Writer) {
		w.U64(0) // filled from ids[0]
		w.U32(coredatastore.ModFlagName)
		w.String("batch-renamed")
		w.StructOf(0, func(w *rmc.Writer) { w.U8(0); w.EmptyList() })
		w.StructOf(0, func(w *rmc.Writer) { w.U8(3); w.EmptyList() })
		w.U16(0)
		w.QBuffer(nil)
		w.EmptyList()
		w.U64(0)
		w.U32(0)
		w.U16(0)
		w.U8(0)
	})
	cmsw.Bool(false)
	cmsr := rmc.NewReader(dsCall(t, e, pid1, 0x27, cmsw.Bytes()))
	if n, _ := cmsr.ListHeader(); n != 1 {
		t.Fatalf("ChangeMetas results=%d, want 1", n)
	}
	if res, _ := cmsr.U32(); res != resultSuccess {
		t.Fatalf("ChangeMetas[0]=0x%X, want success", res)
	}

	dosw := rmc.NewWriter()
	dosw.List(2)
	dosw.StructOf(0, func(w *rmc.Writer) { w.U64(id1); w.U64(0) })
	dosw.StructOf(0, func(w *rmc.Writer) { w.U64(id2); w.U64(0) })
	dosw.Bool(false)
	dosr := rmc.NewReader(dsCall(t, e, pid1, 0x05, dosw.Bytes()))
	if n, _ := dosr.ListHeader(); n != 2 {
		t.Fatalf("DeleteObjects results=%d, want 2", n)
	}
	for range 2 {
		if res, _ := dosr.U32(); res != resultSuccess {
			t.Fatalf("DeleteObjects result=0x%X, want success", res)
		}
	}
}

func TestSmashOnlineUtility(t *testing.T) {
	e := testEnv()
	e.Name = "super-smash-bros-ultimate"
	for _, size := range []int{14, 17, 18} {
		ok, body, _ := decodeResponse(Dispatch(e, conn(7), request(ProtoUtility, 11, make([]byte, size))))
		if !ok || !bytes.Equal(body, make([]byte, 4)) {
			t.Errorf("events size %d: ok=%v body=%x", size, ok, body)
		}
	}
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) { w.U32(1); w.U32(2); w.String("en") })
	ok, body, _ := decodeResponse(Dispatch(e, conn(7), request(ProtoUtility, 9, w.Bytes())))
	if !ok || len(body) != 17 || body[1] != 12 || !bytes.Equal(body[5:], make([]byte, 12)) {
		t.Errorf("utility 9: ok=%v body=%x", ok, body)
	}
	req10 := rmc.NewWriter()
	req10.StructOf(0, func(w *rmc.Writer) {
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(0); w.U32(0) })
		w.U32(0xFFFFFFFF)
	})
	ok, body, _ = decodeResponse(Dispatch(e, conn(7), request(ProtoUtility, 10, req10.Bytes())))
	if !ok {
		t.Fatalf("utility 10 failed")
	}
	ver, s, err := rmc.NewReader(body).Struct()
	if err != nil || ver != 0 {
		t.Fatalf("utility 10 struct header: ver=%d err=%v body=%x", ver, err, body)
	}
	blocked, err := s.Bool()
	codeVal, err2 := s.U32()
	if err != nil || err2 != nil || blocked || codeVal != 0 || s.Remaining() != 0 {
		t.Fatalf("utility 10 fields: blocked=%v code=%d rem=%d err=%v/%v", blocked, codeVal, s.Remaining(), err, err2)
	}
	e.Name = "monopoly"
	if _, _, code := decodeResponse(Dispatch(e, conn(7), request(ProtoUtility, 11, nil))); code != rmc.ResultNotImplemented {
		t.Errorf("non-Smash events code=%x", code)
	}
	if _, body, _ := decodeResponse(Dispatch(e, conn(7), request(ProtoUtility, 9, nil))); len(body) != 8 {
		t.Errorf("non-Smash tag=%x", body)
	}
	if ok, body, _ := decodeResponse(Dispatch(e, conn(7), request(ProtoUtility, 10, nil))); !ok || len(body) != 0 {
		t.Errorf("non-Smash UpdateCurrentUser: ok=%v body=%x", ok, body)
	}
}

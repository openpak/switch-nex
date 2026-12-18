package mk8dstore

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/internal/lb"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
	"github.com/openpak/switch-nex/protocols"
	"google.golang.org/grpc"
)

type fakeNameResolver struct {
	mu    sync.Mutex
	calls map[uint64]int
	fn    func(ctx context.Context, pid uint64) (string, error)
}

func (f *fakeNameResolver) DisplayName(context.Context, string) (string, error) { return "", nil }

func (f *fakeNameResolver) DisplayNameByPID(ctx context.Context, pid uint64) (string, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[uint64]int{}
	}
	f.calls[pid]++
	f.mu.Unlock()
	return f.fn(ctx, pid)
}

func (f *fakeNameResolver) count(pid uint64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[pid]
}

func TestPopulateTournamentDisplayNames(t *testing.T) {
	ctx := context.Background()
	scores, _ := newFakeScores()
	for _, s := range []struct {
		pid   uint64
		score uint32
	}{{10, 100}, {20, 80}, {30, 60}} {
		if err := scores.CompetitionUpload(ctx, s.pid, protocols.CompetitionUpload{ID: 5, Season: 1, Score: s.score}); err != nil {
			t.Fatal(err)
		}
	}

	resolver := &fakeNameResolver{
		fn: func(_ context.Context, pid uint64) (string, error) {
			switch pid {
			case 99:
				return "HostYoshi", nil
			case 10:
				return "Mario", nil
			case 20:
				return "", nil // unlinked / empty
			case 30:
				return "", errors.New("rpc failure")
			default:
				return "", nil
			}
		},
	}

	api := &API{Store: &Store{Core: scores}, Names: resolver}

	// Non-official tournament populates owner_name and scoreItem.name; empty/error omitted.
	community := tournament{ID: 5, Owner: "99", Name: "Friday Cup", Official: false, Season: 1}
	if err := api.populateTournament(ctx, &community, 1, 0, maxLimit); err != nil {
		t.Fatal(err)
	}
	if community.OwnerName != "HostYoshi" {
		t.Fatalf("community.OwnerName=%q, want HostYoshi", community.OwnerName)
	}
	if len(community.Scores) != 3 {
		t.Fatalf("len(scores)=%d, want 3", len(community.Scores))
	}
	if community.Scores[0].Name != "Mario" || community.Scores[1].Name != "" || community.Scores[2].Name != "" {
		t.Fatalf("unexpected score names: %+v", community.Scores)
	}
	raw, err := json.Marshal(community)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"owner_name":"HostYoshi"`) || !strings.Contains(string(raw), `"name":"Mario"`) {
		t.Fatalf("expected names in JSON: %s", raw)
	}
	if strings.Contains(string(raw), `"name":""`) {
		t.Fatalf("empty name should be omitted: %s", raw)
	}

	// Official tournament must NOT populate owner_name or look up owner PID.
	officialResolver := &fakeNameResolver{
		fn: func(_ context.Context, pid uint64) (string, error) {
			if pid == 99 {
				return "ShouldNotAppear", nil
			}
			if pid == 10 {
				return "Mario", nil
			}
			return "", nil
		},
	}
	api.Names = officialResolver
	official := tournament{ID: 5, Owner: "99", Official: true, Season: 1}
	if err := api.populateTournament(ctx, &official, 1, 0, maxLimit); err != nil {
		t.Fatal(err)
	}
	if official.OwnerName != "" {
		t.Fatalf("official.OwnerName=%q, want empty", official.OwnerName)
	}
	if officialResolver.count(99) != 0 {
		t.Fatalf("official owner PID 99 was queried %d times, want 0", officialResolver.count(99))
	}
	if official.Scores[0].Name != "Mario" {
		t.Fatalf("official score[0].Name=%q, want Mario", official.Scores[0].Name)
	}
	rawOfficial, err := json.Marshal(official)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawOfficial), `"owner_name"`) {
		t.Fatalf("official tournament must omit owner_name: %s", rawOfficial)
	}
}

func TestFillTournamentOwnerNamesDeduplicatesAndSkipsOfficial(t *testing.T) {
	resolver := &fakeNameResolver{
		fn: func(_ context.Context, pid uint64) (string, error) {
			return fmt.Sprintf("player-%d", pid), nil
		},
	}
	api := &API{Names: resolver}
	list := []tournament{
		{ID: 1, Owner: "1", Official: true},
		{ID: 2, Owner: "2", Official: false},
		{ID: 3, Owner: "2", Official: false},
		{ID: 4, Owner: "0", Official: false},
	}
	api.fillTournamentOwnerNames(context.Background(), list)
	if list[0].OwnerName != "" || list[1].OwnerName != "player-2" || list[2].OwnerName != "player-2" || list[3].OwnerName != "" {
		t.Fatalf("unexpected owner names: %+v", list)
	}
	if resolver.count(1) != 0 || resolver.count(2) != 1 || resolver.count(0) != 0 {
		t.Fatalf("unexpected call counts: 1=%d 2=%d 0=%d", resolver.count(1), resolver.count(2), resolver.count(0))
	}
}

type stubIdentityClient struct {
	accountv1.IdentityClient
	names map[string]string
}

func (s stubIdentityClient) GetAccount(_ context.Context, r *accountv1.GetAccountRequest, _ ...grpc.CallOption) (*accountv1.GetAccountResponse, error) {
	return &accountv1.GetAccountResponse{AccountId: r.GetAccountId(), DisplayName: s.names[r.GetAccountId()]}, nil
}

func TestAPIFallsBackToStoreCoreNames(t *testing.T) {
	ctx := context.Background()
	scores, _ := newFakeScores()
	acct, err := scores.C.ID.Account(ctx, 77)
	if err != nil {
		t.Fatal(err)
	}
	ident := stubIdentityClient{names: map[string]string{acct: "Rosalina"}}
	scores.C.Identity = ident
	scores.C.Names = lb.NewNameCache(scores.C.ID, ident)

	api := &API{Store: &Store{Core: scores}}
	got := api.resolvePIDs(ctx, []uint64{77})
	if got[77] != "Rosalina" {
		t.Fatalf("got %v, want Rosalina", got)
	}
}

func TestResolvePIDsTimeoutAndBoundedConcurrency(t *testing.T) {
	// Timeout leaves slow PID empty while preserving fast PID.
	api := &API{
		nameTimeout: 40 * time.Millisecond,
		Names: &fakeNameResolver{
			fn: func(ctx context.Context, pid uint64) (string, error) {
				if pid == 1 {
					return "Fast", nil
				}
				<-ctx.Done()
				return "", ctx.Err()
			},
		},
	}
	got := api.resolvePIDs(context.Background(), []uint64{1, 2})
	if got[1] != "Fast" || got[2] != "" {
		t.Fatalf("timeout result = %v, want fast=Fast slow=''", got)
	}

	// Concurrency stays <= nameResolveConcurrency and duplicate PIDs are queried once.
	var cur, peak atomic.Int32
	resolver := &fakeNameResolver{
		fn: func(_ context.Context, pid uint64) (string, error) {
			n := cur.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(5 * time.Millisecond)
			cur.Add(-1)
			return fmt.Sprintf("p%d", pid), nil
		},
	}
	api = &API{nameTimeout: 2 * time.Second, Names: resolver}
	var pids []uint64
	for i := uint64(1); i <= 24; i++ {
		pids = append(pids, i, i)
	}
	got = api.resolvePIDs(context.Background(), pids)
	if len(got) != 24 {
		t.Fatalf("len=%d, want 24", len(got))
	}
	if peak.Load() > nameResolveConcurrency {
		t.Fatalf("peak concurrency=%d, want <= %d", peak.Load(), nameResolveConcurrency)
	}
	for i := uint64(1); i <= 24; i++ {
		if resolver.count(i) != 1 {
			t.Fatalf("pid %d called %d times, want 1", i, resolver.count(i))
		}
	}
}

type stubTitleStorageList struct {
	tspb.TitleStorageClient
	objs []*tspb.Object
}

func (s stubTitleStorageList) GetObjectByID(_ context.Context, req *tspb.GetObjectByIDRequest, _ ...grpc.CallOption) (*tspb.ObjectResponse, error) {
	for _, o := range s.objs {
		if o.GetId() == req.GetId() {
			return &tspb.ObjectResponse{Found: true, Object: o}, nil
		}
	}
	return &tspb.ObjectResponse{Found: false}, nil
}

func (s stubTitleStorageList) ListObjects(_ context.Context, _ *tspb.ListObjectsRequest, _ ...grpc.CallOption) (*tspb.ListObjectsResponse, error) {
	return &tspb.ListObjectsResponse{Objects: s.objs, Hits: uint32(len(s.objs))}, nil
}

func makeReplayHeader(cc, track uint32, m, s byte, ms uint16) []byte {
	b := make([]byte, headerSize)
	binary.LittleEndian.PutUint32(b[0x3c:], cc)
	binary.LittleEndian.PutUint32(b[0x1cc:], track)
	b[0x384] = m
	b[0x385] = s
	binary.LittleEndian.PutUint16(b[0x386:], ms)
	return b
}

func TestGhostResponsesPopulateOwnerNameAndKeepObjectName(t *testing.T) {
	// cc=2 (150cc), track=16 -> board 0, time 1:23.456.
	header := makeReplayHeader(2, 16, 1, 23, 456)
	blobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(header)
	}))
	defer blobSrv.Close()

	objs := []*tspb.Object{
		{Id: 101, MetaJson: `{"data_type":0,"permission":0,"owner_pid":50,"name":"PB Ghost"}`, GetUrl: blobSrv.URL},
		{Id: 102, MetaJson: `{"data_type":0,"permission":0,"owner_pid":51,"name":"Other Ghost"}`, GetUrl: blobSrv.URL},
	}
	resolver := &fakeNameResolver{
		fn: func(_ context.Context, pid uint64) (string, error) {
			if pid == 50 {
				return "Daisy", nil
			}
			return "", errors.New("boom")
		},
	}
	api := &API{
		CoreDS: &coredatastore.Store{TS: stubTitleStorageList{objs: objs}},
		Names:  resolver,
	}
	h := api.Handler()

	// Single object endpoint.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/objects/101", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /objects/101 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got Object
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Owner != "50" || got.OwnerName != "Daisy" || got.Name != "PB Ghost" {
		t.Fatalf("unexpected object: owner=%q owner_name=%q name=%q", got.Owner, got.OwnerName, got.Name)
	}

	// Course ghosts list endpoint.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/courses/0/ghosts", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /courses/0/ghosts status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Total int      `json:"total"`
		Items []Object `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Total != 2 || len(listResp.Items) != 2 {
		t.Fatalf("unexpected list: %+v", listResp)
	}
	if listResp.Items[0].OwnerName != "Daisy" || listResp.Items[0].Name != "PB Ghost" {
		t.Fatalf("item[0]=%+v", listResp.Items[0])
	}
	if listResp.Items[1].OwnerName != "" || listResp.Items[1].Name != "Other Ghost" {
		t.Fatalf("item[1]=%+v", listResp.Items[1])
	}
	if strings.Contains(rec.Body.String(), `"owner_name":""`) {
		t.Fatalf("empty owner_name should be omitted: %s", rec.Body.String())
	}
}

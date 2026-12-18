package mk8dstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/internal/lb"
	"github.com/openpak/switch-nex/internal/lb/lbtest"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
	"github.com/openpak/switch-nex/protocols"
	"google.golang.org/grpc"
)

func TestTournamentIsTeam(t *testing.T) {
	solo := defaultMK8DAttributes()
	team := append([]int64(nil), solo...)
	team[3] = 2

	vehiclesOnly := append([]int64(nil), solo...)
	vehiclesOnly[4] = 2

	cases := []struct {
		name string
		in   tournament
		want bool
	}{
		{"empty", tournament{}, false},
		{"default solo", tournament{Attributes: solo}, false},
		{"attr4 vehicles not team", tournament{Attributes: vehiclesOnly}, false},
		{"attr3 team", tournament{Attributes: team}, true},
		{"red team label", tournament{Attributes: solo, RedTeam: "Fire"}, true},
		{"blue team label", tournament{Attributes: solo, BlueTeam: "Snow"}, true},
	}
	for _, tc := range cases {
		if got := tc.in.isTeam(); got != tc.want {
			t.Errorf("%s: isTeam() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

type fakeRow struct{ vals []any }

func (r fakeRow) Scan(dest ...any) error {
	if len(dest) != len(r.vals) {
		return fmt.Errorf("got %d dests, want %d", len(dest), len(r.vals))
	}
	for i, d := range dest {
		dv := reflect.ValueOf(d)
		if r.vals[i] == nil {
			dv.Elem().SetZero()
			continue
		}
		dv.Elem().Set(reflect.ValueOf(r.vals[i]))
	}
	return nil
}

func TestScanTournamentSetsCurrentSeason(t *testing.T) {
	now := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	row := fakeRow{vals: []any{
		int64(7), int64(42), "Weekend Cup", "desc", "901000000007", []int64{1, 3}, true,
		3, 5, 1, 4, "Fire", "Snow",
		int64(0), int64(0), int64(0), int64(0),
		(*time.Time)(nil), (*time.Time)(nil), int64(4), now, int64(0),
	}}
	got, err := scanTournament(row)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != 7 || got.Owner != "42" || got.Season != 4 || got.CurrentSeason != 4 {
		t.Fatalf("unexpected scanned tournament: id=%d owner=%q season=%d current_season=%d", got.ID, got.Owner, got.Season, got.CurrentSeason)
	}
}

func newFakeScores() (*Scores, *lbtest.Fake) {
	fake := lbtest.New()
	ids := lbtest.NewIDs()
	ids.Auto = true
	return &Scores{C: &lb.Client{LB: fake, ID: ids}, T: MK8DTitle}, fake
}

func TestPopulateTournamentSeasonAndTotalScores(t *testing.T) {
	ctx := context.Background()
	scores, fake := newFakeScores()
	for pid := uint64(1); pid <= 105; pid++ {
		if err := scores.CompetitionUpload(ctx, pid, protocols.CompetitionUpload{ID: 3, Season: 1, Score: uint32(pid * 10), TeamID: uint8(pid % 2)}); err != nil {
			t.Fatal(err)
		}
	}
	// Season 2: PID 1 overlaps with season 1, PID 200 is new.
	for _, p := range []struct {
		pid   uint64
		score uint32
	}{{1, 50}, {200, 90}} {
		if err := scores.CompetitionUpload(ctx, p.pid, protocols.CompetitionUpload{ID: 3, Season: 2, Score: p.score}); err != nil {
			t.Fatal(err)
		}
	}

	api := &API{Store: &Store{Core: scores}}

	// Default (current season 2).
	cur := tournament{ID: 3, Season: 2}
	if err := api.populateTournament(ctx, &cur, 0, 0, maxLimit); err != nil {
		t.Fatal(err)
	}
	if cur.Season != 2 || cur.CurrentSeason != 2 || cur.TotalScores != 2 || len(cur.Scores) != 2 || cur.Participants != 106 {
		t.Fatalf("current season: season=%d current=%d total=%d len=%d participants=%d", cur.Season, cur.CurrentSeason, cur.TotalScores, len(cur.Scores), cur.Participants)
	}

	// Historical season 1 preserves current_season=2 and reports total_scores=105 while returning default 100.
	s1 := tournament{ID: 3, Season: 2}
	if err := api.populateTournament(ctx, &s1, 1, 0, maxLimit); err != nil {
		t.Fatal(err)
	}
	if s1.Season != 1 || s1.CurrentSeason != 2 || s1.TotalScores != 105 || len(s1.Scores) != 100 || s1.Scores[0].Rank != 1 || s1.Scores[0].Score != 1050 {
		t.Fatalf("season 1 page 1: season=%d current=%d total=%d len=%d first=%+v", s1.Season, s1.CurrentSeason, s1.TotalScores, len(s1.Scores), s1.Scores[0])
	}

	// Second page of season 1 via offset/limit keeps 1-based global positions.
	s1p2 := tournament{ID: 3, Season: 2}
	if err := api.populateTournament(ctx, &s1p2, 1, 100, 10); err != nil {
		t.Fatal(err)
	}
	if s1p2.Season != 1 || s1p2.CurrentSeason != 2 || s1p2.TotalScores != 105 || len(s1p2.Scores) != 5 || s1p2.Scores[0].Rank != 101 || s1p2.Scores[4].Rank != 105 {
		t.Fatalf("season 1 page 2: total=%d len=%d first=%+v last=%+v", s1p2.TotalScores, len(s1p2.Scores), s1p2.Scores[0], s1p2.Scores[len(s1p2.Scores)-1])
	}

	// Far-future empty season clamps participant scan to current_season and omits total_scores.
	callsBefore := fake.Calls
	future := tournament{ID: 3, Season: 2}
	if err := api.populateTournament(ctx, &future, 500, 0, maxLimit); err != nil {
		t.Fatal(err)
	}
	if fake.Calls-callsBefore > 5 {
		t.Fatalf("future season triggered %d RPCs, expected bounded call count", fake.Calls-callsBefore)
	}
	if future.Season != 500 || future.CurrentSeason != 2 || future.TotalScores != 0 || len(future.Scores) != 0 {
		t.Fatalf("future season: season=%d current=%d total=%d len=%d", future.Season, future.CurrentSeason, future.TotalScores, len(future.Scores))
	}
	raw, err := json.Marshal(future)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"total_scores"`) || !strings.Contains(string(raw), `"current_season":2`) {
		t.Fatalf("unexpected future JSON: %s", raw)
	}
}

func TestParticipantsSingleSeasonUsesTotal(t *testing.T) {
	ctx := context.Background()
	scores, fake := newFakeScores()

	if n, err := scores.Participants(ctx, 10, 0); err != nil || n != 0 || fake.Calls != 0 {
		t.Fatalf("season 0: n=%d err=%v calls=%d", n, err, fake.Calls)
	}

	for pid := uint64(1); pid <= 150; pid++ {
		if err := scores.CompetitionUpload(ctx, pid, protocols.CompetitionUpload{ID: 10, Season: 1, Score: uint32(pid)}); err != nil {
			t.Fatal(err)
		}
	}
	before := fake.Calls
	n, err := scores.Participants(ctx, 10, 1)
	if err != nil || n != 150 || fake.Calls-before != 1 {
		t.Fatalf("season 1: n=%d err=%v rpc_delta=%d, want n=150 rpc_delta=1", n, err, fake.Calls-before)
	}

	// Second call hits 30s cache.
	if n, err := scores.Participants(ctx, 10, 1); err != nil || n != 150 || fake.Calls-before != 1 {
		t.Fatalf("cached season 1: n=%d err=%v rpc_delta=%d", n, err, fake.Calls-before)
	}

	// Season 2 still computes distinct union across 1..2.
	if err := scores.CompetitionUpload(ctx, 1, protocols.CompetitionUpload{ID: 10, Season: 2, Score: 10}); err != nil {
		t.Fatal(err)
	}
	if err := scores.CompetitionUpload(ctx, 999, protocols.CompetitionUpload{ID: 10, Season: 2, Score: 20}); err != nil {
		t.Fatal(err)
	}
	if n, err := scores.Participants(ctx, 10, 2); err != nil || n != 151 {
		t.Fatalf("season 2 union: n=%d err=%v, want 151", n, err)
	}
}

func TestPagingDefault(t *testing.T) {
	cases := []struct {
		query      string
		wantLimit  int
		wantOffset int
		wantOK     bool
	}{
		{"", maxLimit, 0, true},
		{"?limit=0", maxLimit, 0, true},
		{"?limit=25&offset=50", 25, 50, true},
		{"?limit=500", maxLimit, 0, true},
		{"?limit=-1", 0, 0, false},
		{"?offset=abc", 0, 0, false},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tournaments/1"+tc.query, nil)
		lim, off, ok := pagingDefault(rec, req, maxLimit)
		if ok != tc.wantOK || lim != tc.wantLimit || off != tc.wantOffset {
			t.Errorf("%q: got (%d, %d, %v), want (%d, %d, %v)", tc.query, lim, off, ok, tc.wantLimit, tc.wantOffset, tc.wantOK)
		}
		if !ok && rec.Code != http.StatusBadRequest {
			t.Errorf("%q: status=%d, want 400", tc.query, rec.Code)
		}
	}
}

type stubTitleStorage struct {
	tspb.TitleStorageClient
	obj *tspb.Object
}

func (s stubTitleStorage) GetObjectByID(_ context.Context, req *tspb.GetObjectByIDRequest, _ ...grpc.CallOption) (*tspb.ObjectResponse, error) {
	if s.obj != nil && req.GetId() == s.obj.GetId() {
		return &tspb.ObjectResponse{Found: true, Object: s.obj}, nil
	}
	return &tspb.ObjectResponse{Found: false}, nil
}

func TestGhostBodyCacheControl(t *testing.T) {
	payload := []byte("MK8D-GHOST-PAYLOAD")
	blobSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer blobSrv.Close()

	api := &API{
		CoreDS: &coredatastore.Store{
			TS: stubTitleStorage{obj: &tspb.Object{
				Id:       42,
				MetaJson: `{"data_type":9,"permission":0}`,
				GetUrl:   blobSrv.URL,
			}},
		},
	}
	h := api.Handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/objects/42/body", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=3600" {
		t.Fatalf("Cache-Control=%q, want %q", got, "public, max-age=3600")
	}
	if got := rec.Header().Get("Content-Disposition"); got != `attachment; filename="ghost-42.bin"` {
		t.Fatalf("Content-Disposition=%q", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("body=%q, want %q", rec.Body.Bytes(), payload)
	}

	// Missing ghost returns 404 without the 1-hour cache header.
	miss := httptest.NewRecorder()
	h.ServeHTTP(miss, httptest.NewRequest(http.MethodGet, "/api/v1/objects/999/body", nil))
	if miss.Code != http.StatusNotFound || miss.Header().Get("Cache-Control") != "public, max-age=15" {
		t.Fatalf("missing ghost: status=%d cc=%q", miss.Code, miss.Header().Get("Cache-Control"))
	}
}

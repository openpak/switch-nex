package mk8dstore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/lb"
	"github.com/openpak/switch-nex/internal/lb/lbtest"
	pb "github.com/openpak/switch-nex/internal/leaderboardspb"
	"github.com/openpak/switch-nex/protocols"
	"google.golang.org/grpc"
)

type hookLB struct {
	pb.LeaderboardsClient
	byAccounts func(ctx context.Context, req *pb.ByAccountsRequest) (*pb.RangeResponse, error)
}

func (h hookLB) ByAccounts(ctx context.Context, req *pb.ByAccountsRequest, _ ...grpc.CallOption) (*pb.RangeResponse, error) {
	return h.byAccounts(ctx, req)
}

func TestPlayerSeasonEntry(t *testing.T) {
	ctx := context.Background()
	fake := lbtest.New()
	ids := lbtest.NewIDs()
	ids.Link(1)
	ids.Link(2)
	ids.Link(3)
	scores := &Scores{C: &lb.Client{LB: fake, ID: ids}, T: MK8DTitle}

	if err := scores.CompetitionUpload(ctx, 1, protocols.CompetitionUpload{ID: 7, Season: 2, Score: 100, TeamID: 1}); err != nil {
		t.Fatal(err)
	}
	if err := scores.CompetitionUpload(ctx, 2, protocols.CompetitionUpload{ID: 7, Season: 2, Score: 250, TeamID: 0}); err != nil {
		t.Fatal(err)
	}

	got, ok, err := scores.PlayerSeasonEntry(ctx, 7, 2, 1)
	if err != nil || !ok {
		t.Fatalf("pid 1: got ok=%v err=%v", ok, err)
	}
	if got.Rank != 2 || got.PID != 1 || got.Score != 100 || got.TeamID != 1 {
		t.Fatalf("pid 1: unexpected entry %+v", got)
	}

	// Linked PID with no score on this board.
	_, ok, err = scores.PlayerSeasonEntry(ctx, 7, 2, 3)
	if err != nil || ok {
		t.Fatalf("pid 3 missing: ok=%v err=%v", ok, err)
	}

	// Unlinked PID returns (zero, false, nil) without calling leaderboards.
	before := fake.Calls
	_, ok, err = scores.PlayerSeasonEntry(ctx, 7, 2, 999)
	if err != nil || ok || fake.Calls != before {
		t.Fatalf("unlinked pid: ok=%v err=%v rpc_delta=%d", ok, err, fake.Calls-before)
	}

	// Transient leaderboard error propagates.
	fake.Down = true
	_, ok, err = scores.PlayerSeasonEntry(ctx, 7, 2, 1)
	if err == nil || ok {
		t.Fatalf("down: ok=%v err=%v, want error", ok, err)
	}

	// Nil receiver / client returns (zero, false, nil).
	var nilScores *Scores
	if _, ok, err := nilScores.PlayerSeasonEntry(ctx, 7, 2, 1); err != nil || ok {
		t.Fatalf("nil scores: ok=%v err=%v", ok, err)
	}
}

func TestFillTournamentMyScore(t *testing.T) {
	ctx := context.Background()
	fake := lbtest.New()
	ids := lbtest.NewIDs()
	for pid := uint64(1); pid <= 5; pid++ {
		ids.Link(pid)
	}
	scores := &Scores{C: &lb.Client{LB: fake, ID: ids}, T: MK8DTitle}
	for _, s := range []struct {
		pid   uint64
		score uint32
		team  uint8
	}{
		{1, 500, 1},
		{2, 400, 0},
		{3, 300, 1},
		{4, 200, 0},
	} {
		if err := scores.CompetitionUpload(ctx, s.pid, protocols.CompetitionUpload{ID: 12, Season: 1, Score: s.score, TeamID: s.team}); err != nil {
			t.Fatal(err)
		}
	}

	resolver := &fakeNameResolver{
		fn: func(_ context.Context, pid uint64) (string, error) {
			switch pid {
			case 1:
				return "Mario", nil
			case 4:
				return "Luigi", nil
			default:
				return "", nil
			}
		},
	}
	api := &API{Store: &Store{Core: scores}, Names: resolver}

	// Case 1: player is already on the returned page (no extra leaderboard RPC or name lookup).
	onPage := tournament{ID: 12, Season: 1}
	if err := api.populateTournament(ctx, &onPage, 1, 0, 2); err != nil {
		t.Fatal(err)
	}
	callsBefore := fake.Calls
	nameCallsBefore := resolver.count(1)
	api.fillTournamentMyScore(ctx, &onPage, 1)
	if fake.Calls != callsBefore || resolver.count(1) != nameCallsBefore {
		t.Fatalf("on-page lookup issued extra calls: lb=%d name=%d", fake.Calls-callsBefore, resolver.count(1)-nameCallsBefore)
	}
	if onPage.MyScore == nil || onPage.MyScore.Rank != 1 || onPage.MyScore.Player != "1" || onPage.MyScore.Name != "Mario" || onPage.MyScore.Score != 500 {
		t.Fatalf("on-page my_score=%+v", onPage.MyScore)
	}
	onPage.MyScore.Name = "Mutated"
	if onPage.Scores[0].Name != "Mario" {
		t.Fatalf("my_score aliased scores slice element")
	}

	// Case 2: player is off-page; fetched via ByAccounts and display name resolved.
	offPage := tournament{ID: 12, Season: 1}
	if err := api.populateTournament(ctx, &offPage, 1, 0, 2); err != nil {
		t.Fatal(err)
	}
	callsBefore = fake.Calls
	api.fillTournamentMyScore(ctx, &offPage, 4)
	if fake.Calls-callsBefore != 1 {
		t.Fatalf("off-page expected 1 lb RPC, got %d", fake.Calls-callsBefore)
	}
	if offPage.MyScore == nil || offPage.MyScore.Rank != 4 || offPage.MyScore.Player != "4" || offPage.MyScore.Name != "Luigi" || offPage.MyScore.Score != 200 {
		t.Fatalf("off-page my_score=%+v", offPage.MyScore)
	}

	// Case 3: linked player with no score on this board -> nil and omitted from JSON.
	missing := tournament{ID: 12, Season: 1, Scores: []scoreItem{}}
	api.fillTournamentMyScore(ctx, &missing, 5)
	if missing.MyScore != nil {
		t.Fatalf("missing player my_score=%+v, want nil", missing.MyScore)
	}
	raw, err := json.Marshal(missing)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"my_score"`) {
		t.Fatalf("expected my_score omitted: %s", raw)
	}

	// Case 4: unlinked player -> nil without RPC.
	callsBefore = fake.Calls
	unlinked := tournament{ID: 12, Season: 1, Scores: []scoreItem{}}
	api.fillTournamentMyScore(ctx, &unlinked, 9999)
	if unlinked.MyScore != nil || fake.Calls != callsBefore {
		t.Fatalf("unlinked my_score=%+v rpc_delta=%d", unlinked.MyScore, fake.Calls-callsBefore)
	}

	// Case 5: transient error is ignored (tournament page never fails).
	fake.Down = true
	errored := tournament{ID: 12, Season: 1, Scores: []scoreItem{}}
	api.fillTournamentMyScore(ctx, &errored, 4)
	if errored.MyScore != nil {
		t.Fatalf("down my_score=%+v, want nil", errored.MyScore)
	}
	fake.Down = false

	// Case 6: timeout is ignored.
	slowAPI := &API{
		myScoreTimeout: 30 * time.Millisecond,
		Store: &Store{Core: &Scores{
			C: &lb.Client{
				ID: ids,
				LB: hookLB{byAccounts: func(ctx context.Context, _ *pb.ByAccountsRequest) (*pb.RangeResponse, error) {
					<-ctx.Done()
					return nil, ctx.Err()
				}},
			},
			T: MK8DTitle,
		}},
	}
	timedOut := tournament{ID: 12, Season: 1, Scores: []scoreItem{}}
	slowAPI.fillTournamentMyScore(ctx, &timedOut, 4)
	if timedOut.MyScore != nil {
		t.Fatalf("timeout my_score=%+v, want nil", timedOut.MyScore)
	}
}

func TestTournamentInvalidPlayerParam(t *testing.T) {
	api := &API{}
	h := api.Handler()
	for _, q := range []string{"abc", "-1", "999999999999999999999", "+5"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tournaments/1?player="+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("player=%q: status=%d, want 400", q, rec.Code)
		}
	}
}

func TestPlayerTournamentsHandlerValidationAndEmpty(t *testing.T) {
	ids := lbtest.NewIDs()
	api := &API{Store: &Store{Core: &Scores{C: &lb.Client{LB: lbtest.New(), ID: ids}, T: MK8DTitle}}}
	h := api.Handler()

	// Invalid PIDs.
	for _, pid := range []string{"abc", "-1", "999999999999999999999"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/players/"+pid+"/tournaments", nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("pid=%q: status=%d, want 400", pid, rec.Code)
		}
	}

	// Invalid paging.
	for _, q := range []string{"?limit=-1", "?offset=abc"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/players/1/tournaments"+q, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("query=%q: status=%d, want 400", q, rec.Code)
		}
	}

	// Unlinked PID returns 200 empty page with default limit 50.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/players/4242/tournaments", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("unlinked: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got struct {
		Total  int                `json:"total"`
		Offset int                `json:"offset"`
		Limit  int                `json:"limit"`
		Items  []playerTournament `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 0 || got.Offset != 0 || got.Limit != 50 || got.Items == nil || len(got.Items) != 0 {
		t.Fatalf("unlinked: got %+v", got)
	}

	// Nil Store.Core returns 200 empty page.
	noCore := (&API{Store: &Store{}}).Handler()
	rec = httptest.NewRecorder()
	noCore.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/players/4242/tournaments?limit=10&offset=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("nil core: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 0 || got.Offset != 5 || got.Limit != 10 || got.Items == nil || len(got.Items) != 0 {
		t.Fatalf("nil core: got %+v", got)
	}
}

func TestMatchPlayerTournamentsOrderPaginationAndSeason(t *testing.T) {
	ctx := context.Background()
	ids := lbtest.NewIDs()
	acct := ids.Link(77)

	entries := map[string]*pb.Entry{
		"t1s1": {Account: acct, Position: 3, Score: 120, Columns: map[string]int64{"team": 1}, UpdatedUnixMs: 1000},
		"t2s2": {Account: acct, Position: 1, Score: 300, Columns: map[string]int64{"team": 0}, UpdatedUnixMs: 3000},
		"t3s1": {Account: acct, Position: 2, Score: 200, Columns: map[string]int64{"team": 2}, UpdatedUnixMs: 2000},
		"t4s1": {Account: acct, Position: 5, Score: 50, Columns: map[string]int64{"team": 0}, UpdatedUnixMs: 2000}, // tie with t3, higher ID wins
		// Old season of t5 should not be queried because ref.Season == 2.
		"t5s1": {Account: acct, Position: 1, Score: 999, UpdatedUnixMs: 9000},
	}

	api := &API{
		Store: &Store{Core: &Scores{
			C: &lb.Client{
				ID: ids,
				LB: hookLB{byAccounts: func(_ context.Context, req *pb.ByAccountsRequest) (*pb.RangeResponse, error) {
					if len(req.Accounts) != 1 || req.Accounts[0] != acct {
						t.Errorf("unexpected accounts: %v", req.Accounts)
					}
					if e, ok := entries[req.Ref.GetBoard()]; ok {
						return &pb.RangeResponse{Entries: []*pb.Entry{e}, Total: 10}, nil
					}
					return &pb.RangeResponse{}, nil
				}},
			},
			T: MK8DTitle,
		}},
	}

	refs := []tournamentRef{
		{ID: 1, Name: "Cup 1", Official: true, Season: 1},
		{ID: 2, Name: "Cup 2", Official: false, Season: 2},
		{ID: 3, Name: "Cup 3", Official: false, Season: 1},
		{ID: 4, Name: "Cup 4", Official: false, Season: 1},
		{ID: 5, Name: "Cup 5", Official: false, Season: 2}, // current season empty
		{ID: 6, Name: "Cup 6", Official: false, Season: 0}, // invalid season skipped
	}

	matches := api.matchPlayerTournaments(ctx, acct, refs)
	if len(matches) != 4 {
		t.Fatalf("len=%d, want 4 (%+v)", len(matches), matches)
	}
	wantOrder := []uint32{2, 4, 3, 1}
	for i, wantID := range wantOrder {
		if matches[i].ID != wantID {
			t.Fatalf("matches[%d].ID=%d, want %d (full=%+v)", i, matches[i].ID, wantID, matches)
		}
	}
	if matches[0].Rank != 1 || matches[0].Score != 300 || matches[0].Season != 2 || matches[0].Name != "Cup 2" {
		t.Fatalf("matches[0]=%+v", matches[0])
	}
	if !matches[3].Official || matches[3].Team != 1 {
		t.Fatalf("matches[3]=%+v", matches[3])
	}

	// Pagination: middle slice.
	p1 := paginatePlayerTournaments(matches, 1, 2)
	sl1 := p1.Items.([]playerTournament)
	if p1.Total != 4 || p1.Offset != 1 || p1.Limit != 2 || len(sl1) != 2 || sl1[0].ID != 4 || sl1[1].ID != 3 {
		t.Fatalf("page 1: %+v", p1)
	}

	// Pagination: offset past end returns non-nil empty slice.
	p2 := paginatePlayerTournaments(matches, 10, 2)
	sl2 := p2.Items.([]playerTournament)
	if p2.Total != 4 || p2.Offset != 10 || p2.Limit != 2 || sl2 == nil || len(sl2) != 0 {
		t.Fatalf("page 2: %+v", p2)
	}
}

func TestMatchPlayerTournamentsTimeoutAndConcurrency(t *testing.T) {
	ctx := context.Background()
	ids := lbtest.NewIDs()
	acct := ids.Link(88)

	// Timeout returns fast entry and skips slow entry.
	slowAPI := &API{
		playerTournamentsTimeout: 40 * time.Millisecond,
		Store: &Store{Core: &Scores{
			C: &lb.Client{
				ID: ids,
				LB: hookLB{byAccounts: func(ctx context.Context, req *pb.ByAccountsRequest) (*pb.RangeResponse, error) {
					if req.Ref.GetBoard() == "t1s1" {
						return &pb.RangeResponse{Entries: []*pb.Entry{{Account: acct, Position: 1, Score: 10, UpdatedUnixMs: 100}}}, nil
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}},
			},
			T: MK8DTitle,
		}},
	}
	got := slowAPI.matchPlayerTournaments(ctx, acct, []tournamentRef{
		{ID: 1, Name: "Fast", Season: 1},
		{ID: 2, Name: "Slow", Season: 1},
	})
	if len(got) != 1 || got[0].ID != 1 {
		t.Fatalf("timeout got=%+v, want only ID 1", got)
	}

	// Concurrency is bounded to playerTournamentsConcurrency.
	var cur, peak atomic.Int32
	var seenMu sync.Mutex
	seen := 0
	boundedAPI := &API{
		playerTournamentsTimeout: 2 * time.Second,
		Store: &Store{Core: &Scores{
			C: &lb.Client{
				ID: ids,
				LB: hookLB{byAccounts: func(_ context.Context, _ *pb.ByAccountsRequest) (*pb.RangeResponse, error) {
					n := cur.Add(1)
					for {
						p := peak.Load()
						if n <= p || peak.CompareAndSwap(p, n) {
							break
						}
					}
					time.Sleep(5 * time.Millisecond)
					cur.Add(-1)
					seenMu.Lock()
					seen++
					seenMu.Unlock()
					return &pb.RangeResponse{}, nil
				}},
			},
			T: MK8DTitle,
		}},
	}
	refs := make([]tournamentRef, 24)
	for i := range refs {
		refs[i] = tournamentRef{ID: uint32(i + 1), Season: 1}
	}
	boundedAPI.matchPlayerTournaments(ctx, acct, refs)
	if seen != 24 {
		t.Fatalf("seen=%d, want 24", seen)
	}
	if peak.Load() > playerTournamentsConcurrency {
		t.Fatalf("peak concurrency=%d, want <= %d", peak.Load(), playerTournamentsConcurrency)
	}
}

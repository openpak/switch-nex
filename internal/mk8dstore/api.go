package mk8dstore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/internal/lb"
	pb "github.com/openpak/switch-nex/internal/leaderboardspb"
	"github.com/openpak/switch-nex/internal/smm2store"
	"github.com/openpak/switch-nex/protocols"
)

// Blobs is the S3 presigner shared with the SMM2 store.
type Blobs = smm2store.Blobs

// S3Config configures Blobs.
type S3Config = smm2store.S3Config

// NewBlobs builds the presigner.
func NewBlobs(cfg S3Config) *Blobs { return smm2store.NewBlobs(cfg) }

const (
	defaultLimit                 = 20
	maxLimit                     = 100
	maxBody                      = 8 << 20
	myScoreTimeout               = 1500 * time.Millisecond
	playerTournamentsConcurrency = 8
	playerTournamentsTimeout     = 2 * time.Second
)

// API is the internal read API the OpenKart site consumes: the same shape as
// the Mario Kart 8 (Wii U) title's (lists are {total, offset, limit, items},
// PIDs are strings, errors {"error": "..."}). Container network only, never
// published.
type API struct {
	cache                    replayCache
	nameTimeout              time.Duration // optional override for display-name batch timeout (defaults to 1.5s)
	myScoreTimeout           time.Duration // optional override for ?player= lookup timeout (defaults to 1.5s)
	playerTournamentsTimeout time.Duration // optional override for player tournaments scan timeout (defaults to 2s)
	Store                    *Store
	Blobs                    *Blobs               // ghost bodies; nil (and no CoreDS): /body answers 501
	CoreDS                   *coredatastore.Store // when set (SWITCH_NEX_CORE_STORAGE=datastore), ghost reads come from title-storage
	AdminKey                 string               // MK8D_TOURNAMENT_ADMIN_KEY; empty leaves /internal/v1/tournaments/* returning 404
	Names                    lb.NameResolver      // optional OpenPak display-name resolver; defaults to Store.Core.C.Names when set
}

type page struct {
	Total  int `json:"total"`
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
	Items  any `json:"items"`
}

// Object is a ghost as the API shows it (the MK8 object shape plus the ghost
// fields course, time_ms, time, name).
type Object struct {
	ID        uint64    `json:"id"`
	Owner     string    `json:"owner"`
	OwnerName string    `json:"owner_name,omitempty"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	DataType  int       `json:"data_type"`
	Slot      *int      `json:"slot,omitempty"`
	Tags      []string  `json:"tags"`
	MetaSize  int       `json:"meta_size"`
	MetaHex   string    `json:"meta_hex,omitempty"`
	Thumbnail *uint64   `json:"thumbnail,omitempty"`
	Rating    *struct{} `json:"rating,omitempty"`
	YouTubeID string    `json:"youtube_id,omitempty"`
	Created   time.Time `json:"created"`
	Updated   time.Time `json:"updated"`
	Course    *int      `json:"course,omitempty"`
	TimeMS    *int64    `json:"time_ms,omitempty"`
	Time      string    `json:"time,omitempty"`
	Player    string    `json:"player,omitempty"`
}

type rankItem struct {
	Rank    int       `json:"rank"`
	Player  string    `json:"player"`
	TimeMS  int64     `json:"time_ms"`
	Time    string    `json:"time"`
	Updated time.Time `json:"updated"`
	Ghost   *uint64   `json:"ghost,omitempty"`
}

type playerRank struct {
	Course int    `json:"course"`
	Rank   int    `json:"rank"`
	Of     int    `json:"of"`
	TimeMS int64  `json:"time_ms"`
	Time   string `json:"time"`
}

type playerTournament struct {
	ID       uint32    `json:"id"`
	Name     string    `json:"name"`
	Official bool      `json:"official,omitempty"`
	Season   int64     `json:"season"`
	Rank     int       `json:"rank"`
	Score    int64     `json:"score"`
	Team     int       `json:"team"`
	Updated  time.Time `json:"updated"`
}

type course struct {
	Course int `json:"course"`
	Ranked int `json:"ranked"`
	Ghosts int `json:"ghosts"`
}

type scoreItem struct {
	Rank    int       `json:"rank"`
	Player  string    `json:"player"`
	Name    string    `json:"name,omitempty"`
	Score   int64     `json:"score"`
	Team    int       `json:"team"`
	Updated time.Time `json:"updated"`
}

type tournament struct {
	ID            uint32      `json:"id"`
	Owner         string      `json:"owner"`
	OwnerName     string      `json:"owner_name,omitempty"`
	Name          string      `json:"name"`
	Description   string      `json:"description"`
	Code          string      `json:"community_code"`
	Attributes    []int64     `json:"attributes"`
	Official      bool        `json:"official,omitempty"`
	RepeatType    uint32      `json:"repeat_type,omitempty"`
	GamesetNum    uint32      `json:"gameset_num,omitempty"`
	IconType      uint8       `json:"icon_type,omitempty"`
	BattleTime    uint32      `json:"battle_time,omitempty"`
	RedTeam       string      `json:"red_team,omitempty"`
	BlueTeam      string      `json:"blue_team,omitempty"`
	StartDaytime  uint32      `json:"start_daytime,omitempty"`
	StartTime     uint32      `json:"start_time,omitempty"`
	EndDaytime    uint32      `json:"end_daytime,omitempty"`
	EndTime       uint32      `json:"end_time,omitempty"`
	TeamScores    []uint32    `json:"team_scores,omitempty"`
	Start         *time.Time  `json:"start,omitempty"`
	End           *time.Time  `json:"end,omitempty"`
	Participants  int64       `json:"participants"`
	Season        int64       `json:"season"`
	CurrentSeason int64       `json:"current_season,omitempty"`
	TotalScores   int         `json:"total_scores,omitempty"`
	Created       time.Time   `json:"created"`
	Scores        []scoreItem `json:"scores,omitempty"`
	MyScore       *scoreItem  `json:"my_score,omitempty"`
}

var errNotFound = errors.New("not found")

// FormatTime renders a time-trial score (milliseconds) as m:ss.mmm.
func FormatTime(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	return fmt.Sprintf("%d:%02d.%03d", ms/60000, ms/1000%60, ms%1000)
}

// Handler serves the API.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/courses", a.courses)
	mux.HandleFunc("GET /api/v1/courses/{course}/rankings", a.rankings)
	mux.HandleFunc("GET /api/v1/courses/{course}/ghosts", a.ghosts)
	mux.HandleFunc("GET /api/v1/objects/{id}", a.object)
	mux.HandleFunc("GET /api/v1/objects/{id}/body", a.body)
	mux.HandleFunc("GET /api/v1/players/{pid}/rankings", a.playerRankings)
	mux.HandleFunc("GET /api/v1/players/{pid}/tournaments", a.playerTournaments)
	mux.HandleFunc("GET /api/v1/tournaments", a.tournaments)
	mux.HandleFunc("GET /api/v1/tournaments/{id}", a.tournament)
	a.registerAdminRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=15")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotFound) || errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	log.Printf("[mario-kart-8-deluxe] api: %v", err)
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store unavailable"})
}

func badRequest(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
}

func paging(w http.ResponseWriter, r *http.Request) (limit, offset int, ok bool) {
	return pagingDefault(w, r, defaultLimit)
}

func pagingDefault(w http.ResponseWriter, r *http.Request, fallback int) (limit, offset int, ok bool) {
	limit = fallback
	for name, dst := range map[string]*int{"limit": &limit, "offset": &offset} {
		if v := r.URL.Query().Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				badRequest(w, name+" must be a non-negative integer")
				return 0, 0, false
			}
			*dst = n
		}
	}
	if limit == 0 {
		limit = fallback
	}
	return min(limit, maxLimit), offset, true
}

func pathUint(w http.ResponseWriter, r *http.Request, name string, bits int) (uint64, bool) {
	n, err := strconv.ParseUint(r.PathValue(name), 10, bits)
	if err != nil {
		badRequest(w, name+" must be a number")
		return 0, false
	}
	return n, true
}

func isDigits(s string) bool { return s != "" && len(s) <= 20 && strings.Trim(s, "0123456789") == "" }

func items[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func (a *API) courses(w http.ResponseWriter, r *http.Request) {
	ranked := map[int64]int{}
	if a.Store.Core != nil {
		cs, err := a.Store.Core.Courses(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		for _, c := range cs {
			ranked[c.Course] = c.Ranked
		}
	}
	ghosts := map[int64]int{}
	if err := a.walkPublic(r.Context(), func(_ protocols.MK8DObject, v replay) { ghosts[int64(v.board)]++ }); err != nil {
		fail(w, err)
		return
	}
	ids := map[int64]bool{}
	for c := range ranked {
		ids[c] = true
	}
	for c := range ghosts {
		ids[c] = true
	}
	var out []course
	for c := range ids {
		out = append(out, course{Course: int(c), Ranked: ranked[c], Ghosts: ghosts[c]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Course < out[j].Course })
	writeJSON(w, http.StatusOK, map[string]any{"items": items(out)})
}

func (a *API) rankings(w http.ResponseWriter, r *http.Request) {
	courseID, ok := pathUint(w, r, "course", 31)
	if !ok {
		return
	}
	limit, offset, ok := paging(w, r)
	if !ok {
		return
	}
	if a.Store.Core == nil {
		fail(w, errNoCore)
		return
	}
	pg, total, err := a.Store.Core.CoursePage(r.Context(), int64(courseID), offset, limit)
	if err != nil {
		fail(w, err)
		return
	}
	var out []rankItem
	for _, p := range pg {
		out = append(out, rankItem{Rank: p.Rank, Player: strconv.FormatUint(p.PID, 10), TimeMS: p.Score, Time: FormatTime(p.Score), Updated: p.Updated})
	}
	if len(pg) > 0 && courseID < 192 {
		err = a.walkPublic(r.Context(), func(o protocols.MK8DObject, v replay) {
			if v.board != int(courseID) {
				return
			}
			for i, p := range pg {
				if out[i].Ghost == nil && p.PID == o.Owner && (v.ms == p.Score || v.ms == 0) {
					id := o.DataID
					out[i].Ghost = &id
				}
			}
		})
		if err != nil {
			fail(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, page{total, offset, limit, items(out)})
}

func (a *API) playerRankings(w http.ResponseWriter, r *http.Request) {
	pid := r.PathValue("pid")
	if !isDigits(pid) {
		badRequest(w, "pid must be a number")
		return
	}
	n, _ := strconv.ParseUint(pid, 10, 64)
	if a.Store.Core == nil {
		fail(w, errNoCore)
		return
	}
	ps, err := a.Store.Core.Player(r.Context(), n)
	if err != nil {
		fail(w, err)
		return
	}
	var out []playerRank
	for _, p := range ps {
		out = append(out, playerRank{Course: int(p.Course), Rank: int(p.Rank), Of: int(p.Of), TimeMS: p.Score, Time: FormatTime(p.Score)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items(out)})
}

type tournamentRef struct {
	ID       uint32
	Name     string
	Official bool
	Season   int64
}

func (a *API) playerTournaments(w http.ResponseWriter, r *http.Request) {
	pid, ok := pathUint(w, r, "pid", 64)
	if !ok {
		return
	}
	limit, offset, ok := pagingDefault(w, r, 50)
	if !ok {
		return
	}
	if a.Store == nil || a.Store.Core == nil || a.Store.Core.C == nil || a.Store.Core.C.ID == nil || a.Store.Core.C.LB == nil {
		writeJSON(w, http.StatusOK, page{0, offset, limit, []playerTournament{}})
		return
	}
	acct, err := a.Store.Core.C.ID.Account(r.Context(), pid)
	if errors.Is(err, lb.ErrNoLink) || acct == "" && err == nil {
		writeJSON(w, http.StatusOK, page{0, offset, limit, []playerTournament{}})
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	rows, err := a.Store.pool.Query(r.Context(), `SELECT id, name, official, season FROM mk8d.tournaments WHERE NOT deleted ORDER BY official DESC, updated DESC, id DESC LIMIT 100`)
	if err != nil {
		fail(w, err)
		return
	}
	defer rows.Close()
	var refs []tournamentRef
	for rows.Next() {
		var id int64
		var ref tournamentRef
		if err := rows.Scan(&id, &ref.Name, &ref.Official, &ref.Season); err != nil {
			fail(w, err)
			return
		}
		ref.ID = uint32(id)
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		fail(w, err)
		return
	}
	rows.Close()
	matches := a.matchPlayerTournaments(r.Context(), acct, refs)
	writeJSON(w, http.StatusOK, paginatePlayerTournaments(matches, offset, limit))
}

func (a *API) matchPlayerTournaments(ctx context.Context, acct string, refs []tournamentRef) []playerTournament {
	if a.Store == nil || a.Store.Core == nil || a.Store.Core.C == nil || a.Store.Core.C.LB == nil || len(refs) == 0 {
		return nil
	}
	timeout := a.playerTournamentsTimeout
	if timeout <= 0 {
		timeout = playerTournamentsTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	jobs := make(chan tournamentRef, len(refs))
	queued := 0
	for _, ref := range refs {
		if ref.Season <= 0 {
			continue
		}
		jobs <- ref
		queued++
	}
	close(jobs)
	if queued == 0 {
		return nil
	}

	workers := min(playerTournamentsConcurrency, queued)
	var mu sync.Mutex
	var matches []playerTournament
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for ref := range jobs {
				if rctx.Err() != nil {
					return
				}
				resp, err := a.Store.Core.C.LB.ByAccounts(rctx, &pb.ByAccountsRequest{
					Ref:      a.Store.Core.T.Ref(tournamentID(ref.ID, uint32(ref.Season))),
					Accounts: []string{acct},
				})
				if err != nil || len(resp.GetEntries()) == 0 {
					continue
				}
				e := resp.GetEntries()[0]
				mu.Lock()
				matches = append(matches, playerTournament{
					ID:       ref.ID,
					Name:     ref.Name,
					Official: ref.Official,
					Season:   ref.Season,
					Rank:     int(e.Position),
					Score:    displayCompetitionScore(e.Score),
					Team:     int(e.Columns["team"]),
					Updated:  time.UnixMilli(e.UpdatedUnixMs),
				})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	sort.Slice(matches, func(i, j int) bool {
		if !matches[i].Updated.Equal(matches[j].Updated) {
			return matches[i].Updated.After(matches[j].Updated)
		}
		return matches[i].ID > matches[j].ID
	})
	return matches
}

func paginatePlayerTournaments(matches []playerTournament, offset, limit int) page {
	total := len(matches)
	if offset >= total {
		return page{total, offset, limit, []playerTournament{}}
	}
	end := min(offset+limit, total)
	return page{total, offset, limit, items(matches[offset:end])}
}

func (a *API) object(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUint(w, r, "id", 63)
	if !ok {
		return
	}
	o, err := a.visible(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	j := a.objectJSON(r.Context(), o)
	if names := a.resolvePIDs(r.Context(), []uint64{o.Owner}); names != nil {
		j.OwnerName = names[o.Owner]
	}
	writeJSON(w, http.StatusOK, j)
}

// visible is a finished, public object.
func (a *API) visible(ctx context.Context, id uint64) (protocols.MK8DObject, error) {
	if a.CoreDS != nil {
		it, ok, err := a.CoreDS.PublicObject(ctx, id)
		if err != nil {
			return protocols.MK8DObject{}, err
		}
		if !ok {
			return protocols.MK8DObject{}, errNotFound
		}
		return coreItemToObject(it), nil
	}
	got, err := a.Store.Objects(ctx, []uint64{id})
	if err != nil {
		return protocols.MK8DObject{}, err
	}
	o, ok := got[id]
	if !ok || o.Status != protocols.MK8DComplete || o.Permission != 0 {
		return o, errNotFound
	}
	return o, nil
}

func coreItemToObject(it coredatastore.Item) protocols.MK8DObject {
	slot := -1
	if it.Slot != nil {
		slot = *it.Slot
	}
	return protocols.MK8DObject{
		DataID:      it.ID,
		Owner:       it.OwnerPID,
		Name:        it.Name,
		Size:        uint32(it.Size),
		DataType:    it.DataType,
		Meta:        it.Info,
		Tags:        it.Tags,
		Slot:        slot,
		ReferDataID: it.ReferID,
		Status:      protocols.MK8DComplete,
		Created:     it.Created,
		Updated:     it.Updated,
	}
}

func (a *API) objectJSON(ctx context.Context, o protocols.MK8DObject) Object {
	j := Object{ID: o.DataID, Owner: strconv.FormatUint(o.Owner, 10), Name: o.Name, Size: int64(o.Size), DataType: int(o.DataType),
		Tags: items(o.Tags), MetaSize: len(o.Meta), Created: o.Created, Updated: o.Updated, Player: strconv.FormatUint(o.Owner, 10)}
	if len(o.Meta) > 0 && len(o.Meta) <= 256 {
		j.MetaHex = hex.EncodeToString(o.Meta)
	}
	if o.Slot >= 0 {
		s := o.Slot
		j.Slot = &s
	}
	v := a.classify(ctx, o)
	j.Course = &v.board
	if v.ms > 0 {
		j.TimeMS = &v.ms
		j.Time = FormatTime(v.ms)
	} else if v.board != unassigned && a.Store != nil && a.Store.Core != nil {
		if score, ok := a.Store.Core.PlayerScore(ctx, int64(v.board), o.Owner); ok {
			j.TimeMS, j.Time = &score, FormatTime(score)
		}
	}
	return j
}

func (a *API) ghosts(w http.ResponseWriter, r *http.Request) {
	courseID, ok := pathUint(w, r, "course", 16)
	if !ok {
		return
	}
	limit, offset, ok := paging(w, r)
	if !ok {
		return
	}
	var ownerPID uint64
	if o := r.URL.Query().Get("owner"); o != "" {
		if !isDigits(o) {
			badRequest(w, "owner must be a PID")
			return
		}
		ownerPID, _ = strconv.ParseUint(o, 10, 64)
	}
	var found []protocols.MK8DObject
	total := 0
	err := a.walkPublic(r.Context(), func(o protocols.MK8DObject, v replay) {
		if v.board != int(courseID) || (ownerPID != 0 && ownerPID != o.Owner) {
			return
		}
		if total >= offset && len(found) < limit {
			found = append(found, o)
		}
		total++
	})
	if err != nil {
		fail(w, err)
		return
	}
	pids := make([]uint64, 0, len(found))
	for _, o := range found {
		pids = append(pids, o.Owner)
	}
	names := a.resolvePIDs(r.Context(), pids)
	out := make([]Object, 0, len(found))
	for _, o := range found {
		j := a.objectJSON(r.Context(), o)
		j.OwnerName = names[o.Owner]
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, page{total, offset, limit, out})
}

func (a *API) body(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUint(w, r, "id", 63)
	if !ok {
		return
	}
	if a.CoreDS != nil {
		rc, err := a.CoreDS.PublicBody(r.Context(), id)
		if errors.Is(err, coredatastore.ErrNoBody) {
			fail(w, errNotFound)
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxBody+1))
		if err != nil || len(data) > maxBody {
			fail(w, errNotFound)
			return
		}
		writeGhostBody(w, id, data)
		return
	}
	if a.Blobs == nil {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "this server stores no object bodies"})
		return
	}
	if _, err := a.visible(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	data, ok := a.Blobs.Fetch(protocols.MK8DObjectKey(id), maxBody)
	if !ok {
		fail(w, errNotFound)
		return
	}
	writeGhostBody(w, id, data)
}

func writeGhostBody(w http.ResponseWriter, id uint64, data []byte) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="ghost-%d.bin"`, id))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(data)
}

const tournamentCols = `t.id, t.owner, t.name, t.description, t.community_code, t.attributes, t.official,
	t.repeat_type, t.gameset_num, t.icon_type, t.battle_time, t.red_team, t.blue_team,
	t.start_daytime, t.start_time, t.end_daytime, t.end_time,
	t.starts, t.ends, t.season, t.created, 0`

func scanTournament(row pgx.Row) (tournament, error) {
	var t tournament
	var id, owner, sd, st, ed, et int64
	var rep, gset, icon, btime int
	if err := row.Scan(&id, &owner, &t.Name, &t.Description, &t.Code, &t.Attributes, &t.Official,
		&rep, &gset, &icon, &btime, &t.RedTeam, &t.BlueTeam,
		&sd, &st, &ed, &et,
		&t.Start, &t.End, &t.Season, &t.Created, &t.Participants); err != nil {
		return t, err
	}
	t.ID, t.Owner = uint32(id), strconv.FormatInt(owner, 10)
	t.CurrentSeason = t.Season
	t.Attributes = items(t.Attributes)
	if rep > 0 {
		t.RepeatType = uint32(rep)
	}
	if gset > 0 {
		t.GamesetNum = uint32(gset)
	}
	if icon > 0 {
		t.IconType = uint8(icon)
	}
	if btime > 0 {
		t.BattleTime = uint32(btime)
	}
	if sd > 0 {
		t.StartDaytime = uint32(sd)
	}
	if st > 0 {
		t.StartTime = uint32(st)
	}
	if ed > 0 {
		t.EndDaytime = uint32(ed)
	}
	if et > 0 {
		t.EndTime = uint32(et)
	}
	return t, nil
}

// isTeam reports whether the tournament uses teams (attribute[3] == 2 on MK8D)
// or defines explicit team labels. Solo cups leave all players in team 0, so
// callers must not attach team_scores for them.
func (t *tournament) isTeam() bool {
	return (len(t.Attributes) > 3 && t.Attributes[3] == 2) || t.RedTeam != "" || t.BlueTeam != ""
}

// fillParticipants counts distinct players through the tournament's season (clamped to current_season) and computes team totals.
func (a *API) fillParticipants(ctx context.Context, t *tournament) {
	if a.Store == nil || a.Store.Core == nil {
		return
	}
	partSeason := t.Season
	if t.CurrentSeason > 0 && partSeason > t.CurrentSeason {
		partSeason = t.CurrentSeason
	}
	if partSeason > 0 {
		if n, err := a.Store.Core.Participants(ctx, t.ID, uint32(partSeason)); err == nil {
			t.Participants = int64(n)
		}
	}
	if !t.isTeam() {
		return
	}
	if ts, err := a.Store.Core.SeasonTeamScores(ctx, t.ID, uint32(t.Season)); err == nil {
		for _, v := range ts {
			if v > 0 {
				t.TeamScores = ts
				break
			}
		}
	}
}

func (a *API) tournaments(w http.ResponseWriter, r *http.Request) {
	limit, offset, ok := paging(w, r)
	if !ok {
		return
	}
	where := "NOT t.deleted"
	if r.URL.Query().Get("official") == "true" {
		where += " AND t.official"
	}
	var total int
	if err := a.Store.pool.QueryRow(r.Context(), `SELECT count(*) FROM mk8d.tournaments t WHERE `+where).Scan(&total); err != nil {
		fail(w, err)
		return
	}
	rows, err := a.Store.pool.Query(r.Context(), `SELECT `+tournamentCols+` FROM mk8d.tournaments t WHERE `+where+`
ORDER BY t.official DESC, t.created DESC, t.id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		fail(w, err)
		return
	}
	defer rows.Close()
	var out []tournament
	for rows.Next() {
		t, err := scanTournament(rows)
		if err != nil {
			fail(w, err)
			return
		}
		out = append(out, t)
	}
	rows.Close()
	for i := range out {
		a.fillParticipants(r.Context(), &out[i])
	}
	a.fillTournamentOwnerNames(r.Context(), out)
	writeJSON(w, http.StatusOK, page{total, offset, limit, items(out)})
}

func (a *API) tournament(w http.ResponseWriter, r *http.Request) {
	id, ok := pathUint(w, r, "id", 32)
	if !ok {
		return
	}
	var season int64
	if v := r.URL.Query().Get("season"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			badRequest(w, "season must be a positive integer")
			return
		}
		season = n
	}
	limit, offset, ok := pagingDefault(w, r, maxLimit)
	if !ok {
		return
	}
	var playerPID uint64
	var hasPlayer bool
	if v := r.URL.Query().Get("player"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			badRequest(w, "player must be a number")
			return
		}
		playerPID = n
		hasPlayer = true
	}
	t, err := scanTournament(a.Store.pool.QueryRow(r.Context(), `SELECT `+tournamentCols+` FROM mk8d.tournaments t WHERE t.id=$1 AND NOT t.deleted`, int64(id)))
	if err != nil {
		fail(w, err)
		return
	}
	if err := a.populateTournament(r.Context(), &t, season, offset, limit); err != nil {
		fail(w, err)
		return
	}
	if hasPlayer {
		a.fillTournamentMyScore(r.Context(), &t, playerPID)
	}
	writeJSON(w, http.StatusOK, t)
}

// displayCompetitionScore converts MK8D's stored +1 wire tournament score
// (e.g. 16 for 15 pts, 1 for 0 pts) back to the in-game point total. Storage
// and the NEX 0x70/0x10 reply keep the raw +1 value that the console expects.
func displayCompetitionScore(raw int64) int64 {
	if raw <= 0 {
		return 0
	}
	return raw - 1
}

func (a *API) fillTournamentMyScore(ctx context.Context, t *tournament, pid uint64) {
	pidStr := strconv.FormatUint(pid, 10)
	for i := range t.Scores {
		if t.Scores[i].Player == pidStr {
			cp := t.Scores[i]
			t.MyScore = &cp
			return
		}
	}
	if a.Store == nil || a.Store.Core == nil || t.Season <= 0 {
		return
	}
	timeout := a.myScoreTimeout
	if timeout <= 0 {
		timeout = myScoreTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	sc, ok, err := a.Store.Core.PlayerSeasonEntry(rctx, t.ID, uint32(t.Season), pid)
	if err != nil || !ok {
		return
	}
	item := scoreItem{
		Rank:    int(sc.Rank),
		Player:  pidStr,
		Score:   displayCompetitionScore(int64(sc.Score)),
		Team:    int(sc.TeamID),
		Updated: sc.Updated,
	}
	if names := a.resolvePIDs(ctx, []uint64{pid}); len(names) > 0 {
		item.Name = names[pid]
	}
	t.MyScore = &item
}

func (a *API) populateTournament(ctx context.Context, t *tournament, season int64, offset, limit int) error {
	t.CurrentSeason = t.Season
	if season == 0 {
		season = t.Season
	}
	t.Season = season
	a.fillParticipants(ctx, t)
	var pids []uint64
	if !t.Official {
		if pid := parsePID(t.Owner); pid != 0 {
			pids = append(pids, pid)
		}
	}
	t.Scores = []scoreItem{}
	if a.Store != nil && a.Store.Core != nil {
		ss, total, err := a.Store.Core.SeasonPage(ctx, t.ID, uint32(season), offset, limit)
		if err != nil {
			return err
		}
		t.TotalScores = total
		for _, s := range ss {
			t.Scores = append(t.Scores, scoreItem{Rank: int(s.Rank), Player: strconv.FormatUint(s.PID, 10), Score: displayCompetitionScore(int64(s.Score)), Team: int(s.TeamID), Updated: s.Updated})
			if s.PID != 0 {
				pids = append(pids, s.PID)
			}
		}
	}
	if names := a.resolvePIDs(ctx, pids); len(names) > 0 {
		if !t.Official {
			t.OwnerName = names[parsePID(t.Owner)]
		}
		for i := range t.Scores {
			t.Scores[i].Name = names[parsePID(t.Scores[i].Player)]
		}
	}
	return nil
}

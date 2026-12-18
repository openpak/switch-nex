package protocols

import (
	"bytes"
	"context"
	"log"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/rmc"
)

// fakeMK8D is a minimal in-memory MK8DBackend: enough ordering to prove the
// wire. Update and rank semantics are tested on Postgres (internal/mk8dstore).
type fakeMK8D struct {
	mu      sync.Mutex
	scores  map[uint32]map[uint64]RankingScore
	uploads []RankingScore
	last       RankQuery
	lastSearch MK8DTournamentSearch
	common  map[uint64][]byte
	packs   map[uint64][]byte
	comp    []CompetitionUpload
	tours      []MK8DTournament
	onSaveTour func(id uint32, blob []byte) []byte
	favs       map[uint64][]uint32
	objs    map[uint64]*MK8DObject
	next    uint64
}

func newFakeMK8D() *fakeMK8D {
	return &fakeMK8D{scores: map[uint32]map[uint64]RankingScore{}, common: map[uint64][]byte{}, packs: map[uint64][]byte{},
		favs: map[uint64][]uint32{}, objs: map[uint64]*MK8DObject{}, next: 100}
}

func (f *fakeMK8D) UploadScore(_ context.Context, pid, _ uint64, s RankingScore) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads = append(f.uploads, s)
	if f.scores[s.Category] == nil {
		f.scores[s.Category] = map[uint64]RankingScore{}
	}
	f.scores[s.Category][pid] = s
	return true, nil
}
func (f *fakeMK8D) Ranking(_ context.Context, q RankQuery) ([]RankRow, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.last = q
	var rows []RankRow
	for pid, s := range f.scores[q.Category] {
		rows = append(rows, RankRow{PID: pid, UniqueID: pid + 1000, Category: q.Category, Score: s.Score, Groups: s.Groups, Param: s.Param, CommonData: f.common[pid]})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Score < rows[j].Score })
	for i := range rows {
		rows[i].Order = uint32(i + 1)
	}
	return rows, len(rows), nil
}
func (f *fakeMK8D) PutCommonData(_ context.Context, pid, _ uint64, b []byte) error {
	f.common[pid] = b
	return nil
}
func (f *fakeMK8D) CommonData(_ context.Context, pids []uint64) (map[uint64][]byte, error) {
	return f.common, nil
}
func (f *fakeMK8D) PutScorePack(_ context.Context, pid uint64, _ uint32, m []byte) error {
	f.packs[pid] = m
	return nil
}
func (f *fakeMK8D) ScorePacks(context.Context, []uint64, uint32) (map[uint64][]byte, error) {
	return f.packs, nil
}
func (f *fakeMK8D) CompetitionUpload(_ context.Context, _ uint64, p CompetitionUpload) error {
	f.comp = append(f.comp, p)
	return nil
}
func (f *fakeMK8D) CompetitionScores(_ context.Context, id uint32, n uint32, _ int) ([]CompetitionSeason, error) {
	return []CompetitionSeason{{Season: 3, Participants: 2, Scores: []CompetitionScore{
		{Rank: 1, PID: 9, Score: 777, Updated: time.Date(2026, 10, 1, 2, 3, 4, 0, time.UTC), TeamID: 1, Metadata: []byte{1, 2}},
	}}}, nil
}
func (f *fakeMK8D) CompetitionList(context.Context, int, int) ([]CompetitionSummary, error) {
	return []CompetitionSummary{{ID: 5, Participants: 12}}, nil
}
func (f *fakeMK8D) SaveTournament(_ context.Context, owner uint64, v uint8, blob []byte) (uint32, error) {
	id := uint32(len(f.tours) + 1)
	if f.onSaveTour != nil {
		blob = f.onSaveTour(id, blob)
	}
	f.tours = append(f.tours, MK8DTournament{ID: id, Owner: owner, Version: v, Blob: blob})
	return id, nil
}
func (f *fakeMK8D) UpdateTournament(_ context.Context, id uint32, owner uint64, v uint8, blob []byte) (bool, error) {
	for i, t := range f.tours {
		if t.ID == id && t.Owner == owner {
			f.tours[i].Version = v
			f.tours[i].Blob = blob
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeMK8D) ListTournaments(context.Context, int) ([]MK8DTournament, error) {
	return f.tours, nil
}
func (f *fakeMK8D) SearchTournaments(_ context.Context, q MK8DTournamentSearch) ([]MK8DTournament, error) {
	f.mu.Lock()
	f.lastSearch = q
	f.mu.Unlock()
	var out []MK8DTournament
	for _, t := range f.tours {
		if q.ID != 0 && t.ID != q.ID {
			continue
		}
		if q.Owner != 0 && t.Owner != q.Owner {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}
func (f *fakeMK8D) GetTournamentsByIDs(_ context.Context, ids []uint32) ([]MK8DTournament, error) {
	want := map[uint32]bool{}
	for _, id := range ids {
		want[id] = true
	}
	var out []MK8DTournament
	for _, t := range f.tours {
		if want[t.ID] {
			out = append(out, t)
		}
	}
	return out, nil
}
func (f *fakeMK8D) DeleteTournament(_ context.Context, id uint32, owner uint64) (bool, error) {
	for i, t := range f.tours {
		if t.ID == id && t.Owner == owner {
			f.tours = append(f.tours[:i], f.tours[i+1:]...)
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeMK8D) RegisterFavoriteTournament(_ context.Context, pid uint64, id uint32) error {
	for _, x := range f.favs[pid] {
		if x == id {
			return nil
		}
	}
	f.favs[pid] = append(f.favs[pid], id)
	return nil
}
func (f *fakeMK8D) UnregisterFavoriteTournament(_ context.Context, pid uint64, id uint32) error {
	var out []uint32
	for _, x := range f.favs[pid] {
		if x != id {
			out = append(out, x)
		}
	}
	f.favs[pid] = out
	return nil
}
func (f *fakeMK8D) FavoriteTournaments(_ context.Context, pid uint64) ([]uint32, error) {
	return f.favs[pid], nil
}
func (f *fakeMK8D) NewObject(_ context.Context, o MK8DObject) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	o.DataID, o.Created, o.Updated = f.next, time.Now(), time.Now()
	f.objs[o.DataID] = &o
	return o.DataID, nil
}
func (f *fakeMK8D) CompleteObject(_ context.Context, owner, id uint64, size uint32) (bool, error) {
	o := f.objs[id]
	if o == nil || o.Owner != owner {
		return false, nil
	}
	o.Status = MK8DComplete
	if size > 0 {
		o.Size = size
	}
	return true, nil
}
func (f *fakeMK8D) DeleteObject(_ context.Context, owner, id uint64) (bool, error) {
	o := f.objs[id]
	if o == nil || o.Owner != owner {
		return false, nil
	}
	o.Status = MK8DDeleted
	return true, nil
}
func (f *fakeMK8D) Objects(_ context.Context, ids []uint64) (map[uint64]MK8DObject, error) {
	out := map[uint64]MK8DObject{}
	for _, id := range ids {
		if o := f.objs[id]; o != nil && o.Status != MK8DDeleted {
			out[id] = *o
		}
	}
	return out, nil
}
func (f *fakeMK8D) SlotObject(_ context.Context, owner uint64, slot uint16) (MK8DObject, bool, error) {
	for _, o := range f.objs {
		if o.Owner == owner && o.Slot == int(slot) && o.Status == MK8DComplete {
			return *o, true, nil
		}
	}
	return MK8DObject{}, false, nil
}
func (f *fakeMK8D) SearchObjects(_ context.Context, q MK8DSearch) ([]MK8DObject, int, error) {
	var out []MK8DObject
	for _, o := range f.objs {
		if o.Status == MK8DComplete && (len(q.DataTypes) == 0 || q.DataTypes[0] == o.DataType) {
			out = append(out, *o)
		}
	}
	return out, len(out), nil
}

func mk8dEnv() (*Env, *fakeMK8D, *fakeBlobs) {
	e := testEnv()
	e.Ranking = true
	e.DataStore = DSMK8D
	f, b := newFakeMK8D(), &fakeBlobs{sizes: map[string]int64{}}
	e.MK8D, e.MK8DBlobs = f, b
	return e, f, b
}

func scoreData(w *rmc.Writer, category, score uint32, orderBy, mode uint8, groups []byte, param uint64) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(category)
		w.U32(score)
		w.U8(orderBy)
		w.U8(mode)
		w.List(len(groups))
		for _, g := range groups {
			w.U8(g)
		}
		w.U64(param)
	})
}

func rankCall(t *testing.T, e *Env, pid uint64, method uint32, body []byte) []byte {
	t.Helper()
	ok, resp, errCode := decodeResponse(Dispatch(e, conn(pid), request(ProtoRanking, method, body)))
	if errCode != 0 || !ok {
		t.Fatalf("ranking %#x: ok=%v error %#x", method, ok, errCode)
	}
	return resp
}

func orderParam(w *rmc.Writer, calc, gi, gn uint8, offset uint32, length uint8) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U8(calc)
		w.U8(gi)
		w.U8(gn)
		w.U8(0)
		w.U32(offset)
		w.U8(length)
	})
}

func TestMK8DUploadScoreWireAndAnswer(t *testing.T) {
	e, f, _ := mk8dEnv()
	w := rmc.NewWriter()
	scoreData(w, 17, 83210, 0, 1, []byte{3, 4}, 99)
	w.U64(555)
	resp := rankCall(t, e, 41, methodRankingUploadScore, w.Bytes())
	if !bytes.Equal(resp, []byte{1}) {
		t.Fatalf("UploadScore must keep answering bool true: %x", resp)
	}
	if len(f.uploads) != 1 {
		t.Fatal("score not stored")
	}
	u := f.uploads[0]
	if u.Category != 17 || u.Score != 83210 || u.UpdateMode != 1 || !bytes.Equal(u.Groups, []byte{3, 4}) || u.Param != 99 {
		t.Fatalf("decoded %+v", u)
	}
}

func TestMK8DUnparsedUploadStillAcknowledged(t *testing.T) {
	e, f, _ := mk8dEnv()
	resp := rankCall(t, e, 41, methodRankingUploadScore, []byte{1, 2, 3})
	if !bytes.Equal(resp, []byte{1}) || len(f.uploads) != 0 {
		t.Fatalf("resp %x uploads %d", resp, len(f.uploads))
	}
}

func decodeRankingResult(t *testing.T, body []byte) (rows []RankRow, total uint32) {
	t.Helper()
	r := rmc.NewReader(body)
	_, p, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	n, _ := p.ListHeader()
	for range n {
		_, e, err := p.Struct()
		if err != nil {
			t.Fatal(err)
		}
		var row RankRow
		row.PID, _ = e.U64()
		row.UniqueID, _ = e.U64()
		row.Order, _ = e.U32()
		row.Category, _ = e.U32()
		row.Score, _ = e.U32()
		gn, _ := e.ListHeader()
		for range gn {
			g, _ := e.U8()
			row.Groups = append(row.Groups, g)
		}
		row.Param, _ = e.U64()
		row.CommonData, err = e.Buffer()
		if err != nil {
			t.Fatal(err)
		}
		if e.Remaining() != 0 {
			t.Fatalf("rank row has %d trailing bytes", e.Remaining())
		}
		rows = append(rows, row)
	}
	total, _ = p.U32()
	if _, err := p.U64(); err != nil { // sinceTime
		t.Fatal(err)
	}
	if p.Remaining() != 0 || r.Remaining() != 0 {
		t.Fatal("RankingResult has trailing bytes")
	}
	return
}

func TestMK8DGetRankingModesAndShape(t *testing.T) {
	e, f, _ := mk8dEnv()
	for pid, ms := range map[uint64]uint32{1: 90000, 2: 80000, 3: 85000} {
		w := rmc.NewWriter()
		scoreData(w, 4, ms, 0, 0, []byte{1}, pid)
		w.U64(pid + 1000)
		rankCall(t, e, pid, methodRankingUploadScore, w.Bytes())
	}
	put := rmc.NewWriter()
	put.Buffer([]byte("profile"))
	put.U64(1)
	rankCall(t, e, 2, methodRankingUploadCommonData, put.Bytes())

	body := func(mode uint8, offset uint32, length uint8) []byte {
		w := rmc.NewWriter()
		w.U8(mode)
		w.U32(4)
		orderParam(w, 1, 0xFF, 0, offset, length)
		w.U64(0)
		w.U64(3)
		return w.Bytes()
	}
	rows, total := decodeRankingResult(t, rankCall(t, e, 3, methodRankingGetRanking, body(RankModeAround, 0, 1)))
	if total != 3 || len(rows) != 3 { // the fake ignores windows; the query is what matters
		t.Fatalf("rows %d total %d", len(rows), total)
	}
	if f.last.Mode != RankModeAround || f.last.Self != 3 || f.last.Length != 1 || f.last.Category != 4 || f.last.Calc != 1 || f.last.GroupIndex != 0xFF {
		t.Fatalf("query %+v", f.last)
	}
	if rows[0].PID != 2 || rows[0].Score != 80000 || rows[0].Order != 1 || string(rows[0].CommonData) != "profile" || rows[0].Param != 2 || !bytes.Equal(rows[0].Groups, []byte{1}) {
		t.Fatalf("top row %+v", rows[0])
	}
	rankCall(t, e, 3, methodRankingGetRanking, body(RankModeSelf, 0, 1))
	if f.last.Mode != RankModeSelf {
		t.Fatalf("mode %d", f.last.Mode)
	}
	rankCall(t, e, 3, methodRankingGetRanking, body(RankModeGlobal, 10, 20))
	if f.last.Offset != 10 || f.last.Length != 20 {
		t.Fatalf("window %+v", f.last)
	}

	// By PID list / unique id list.
	w := rmc.NewWriter()
	w.List(2)
	w.U64(1)
	w.U64(2)
	w.U8(0)
	w.U32(4)
	orderParam(w, 0, 0xFF, 0, 0, 10)
	w.U64(0)
	rankCall(t, e, 3, methodRankingByPIDList, w.Bytes())
	if len(f.last.PIDs) != 2 || f.last.PIDs[1] != 2 || f.last.Category != 4 {
		t.Fatalf("pid list query %+v", f.last)
	}
	rankCall(t, e, 3, methodRankingByUniqueIDList, w.Bytes())
	if len(f.last.UniqueIDs) != 2 {
		t.Fatalf("unique list query %+v", f.last)
	}
}

func TestMK8DBoardsWithoutStoreStayEmpty(t *testing.T) {
	e := testEnv()
	e.Ranking = true
	for _, m := range []uint32{methodRankingGetRanking, methodRankingByPIDList, methodRankingByUniqueIDList} {
		rows, total := decodeRankingResult(t, rankCall(t, e, 5, m, nil))
		if len(rows) != 0 || total != 0 {
			t.Fatalf("method %#x not empty", m)
		}
	}
	// A garbled request on a title with a store is also an empty board, not an error.
	e2, _, _ := mk8dEnv()
	rows, _ := decodeRankingResult(t, rankCall(t, e2, 5, methodRankingGetRanking, []byte{9}))
	if len(rows) != 0 {
		t.Fatal("garbled request produced rows")
	}
}

func TestMK8DOneZeroByteAnswersAndCompetition(t *testing.T) {
	e, f, _ := mk8dEnv()
	up := rmc.NewWriter()
	up.StructOf(0, func(w *rmc.Writer) {
		w.U32(5)
		w.U32(3)
		w.U32(0)
		w.U32(777)
		w.U8(1)
		w.U32(40)
		w.Bool(true)
		w.QBuffer([]byte{7, 8})
	})
	if r := rankCall(t, e, 9, methodRankingSubmitScore, up.Bytes()); !bytes.Equal(r, []byte{1}) {
		t.Fatalf("0x11 answer %x, want bool true (01)", r)
	}
	if len(f.comp) != 1 {
		t.Fatal("competition score not stored")
	}
	if c := f.comp[0]; c.ID != 5 || c.Season != 3 || c.Score != 777 || c.TeamID != 1 || c.TeamScore != 40 || !c.First || !bytes.Equal(c.Metadata, []byte{7, 8}) {
		t.Fatalf("decoded %+v", c)
	}
	pack := rmc.NewWriter()
	scoreData(pack, 2, 1, 0, 0, nil, 0)
	pack.QBuffer([]byte("pack"))
	if r := rankCall(t, e, 9, methodRankingSubmitTime, pack.Bytes()); !bytes.Equal(r, []byte{0}) {
		t.Fatalf("0x13 answer %x", r)
	}
	if string(f.packs[9]) != "pack" {
		t.Fatal("score pack not stored")
	}

	// GetCompetitionRankingScore.
	g := rmc.NewWriter()
	g.StructOf(0, func(w *rmc.Writer) {
		w.U32(5)
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(2) })
	})
	r := rmc.NewReader(rankCall(t, e, 9, methodRankingCompetitionRanking, g.Bytes()))
	if n, _ := r.ListHeader(); n != 1 {
		t.Fatalf("seasons %d", n)
	}
	_, s, _ := r.Struct()
	if season, _ := s.U32(); season != 3 {
		t.Fatalf("season %d", season)
	}
	if n, _ := s.ListHeader(); n != 1 {
		t.Fatal("scores")
	}
	_, sc, _ := s.Struct()
	rank, _ := sc.U32()
	pid, _ := sc.U64()
	score, _ := sc.U32()
	when, _ := sc.U64()
	team, _ := sc.U8()
	meta, _ := sc.QBuffer()
	if rank != 1 || pid != 9 || score != 777 || when>>26 != 2026 || team != 1 || !bytes.Equal(meta, []byte{1, 2}) || sc.Remaining() != 0 {
		t.Fatalf("score %d %d %d %x %d %x", rank, pid, score, when, team, meta)
	}
	if participants, _ := s.U32(); participants != 2 {
		t.Fatal("participants")
	}
	if n, _ := s.ListHeader(); n != 4 || s.Remaining() != 16 {
		t.Fatalf("team scores %d, %d left", n, s.Remaining())
	}

	// GetCompetitionInfo.
	gi := rmc.NewWriter()
	gi.StructOf(0, func(w *rmc.Writer) {
		w.U8(1)
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(10) })
	})
	r = rmc.NewReader(rankCall(t, e, 9, methodRankingGetCompetitionInfo, gi.Bytes()))
	if n, _ := r.ListHeader(); n != 1 {
		t.Fatal("info count")
	}
	_, ci, _ := r.Struct()
	if id, _ := ci.U32(); id != 5 {
		t.Fatal("info id")
	}
	if n, _ := ci.U32(); n != 12 {
		t.Fatal("info participants")
	}
}

func TestMK8DOneZeroByteAnswersWithoutStore(t *testing.T) {
	e := testEnv()
	e.Ranking = true
	for _, m := range []uint32{methodRankingSubmitScore, methodRankingSubmitTime} {
		if r := rankCall(t, e, 9, m, []byte{1}); !bytes.Equal(r, []byte{0}) {
			t.Fatalf("%#x: %x", m, r)
		}
	}
}

func TestMK8DScorePackOrder(t *testing.T) {
	e, f, _ := mk8dEnv()
	f.packs[2] = []byte("two")
	w := rmc.NewWriter()
	w.List(2)
	w.U64(1)
	w.U64(2)
	w.U32(3)
	r := rmc.NewReader(rankCall(t, e, 1, methodRankingGetScorePack, w.Bytes()))
	_, s, _ := r.Struct()
	if n, _ := s.ListHeader(); n != 2 {
		t.Fatal("count")
	}
	a, _ := s.QBuffer()
	b, _ := s.QBuffer()
	if len(a) != 0 || string(b) != "two" {
		t.Fatalf("%q %q", a, b)
	}
}

func TestMK8DTournamentsAreDurableWithStore(t *testing.T) {
	e, f, _ := mk8dEnv()
	e.Match = NewMatchmakingStore()
	blob := rmc.NewWriter()
	blob.U32(0) // object id left at 0 by the console
	blob.U64(3)
	create := rmc.NewWriter()
	create.Struct(1, blob.Bytes())
	_, resp, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x3D, create.Bytes())))
	if code != 0 || len(f.tours) != 1 {
		t.Fatalf("create 0x3D: code %#x tours %d", code, len(f.tours))
	}
	ver, content, err := rmc.NewReader(resp).Struct()
	if err != nil || ver != 1 {
		t.Fatalf("create 0x3D struct ver=%d err=%v", ver, err)
	}
	if id, _ := content.U32(); id != 1 {
		t.Fatalf("echoed descriptor keeps object id %d, want the assigned 1", id)
	}
	_, resp, _ = decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x39, nil)))
	if n, _ := rmc.NewReader(resp).ListHeader(); n != 1 {
		t.Fatalf("search lists %d", n)
	}
	del := rmc.NewWriter()
	del.U32(1)
	if _, _, code := decodeResponse(Dispatch(e, conn(4), request(ProtoMatchmakeExt, 0x3E, del.Bytes()))); code == 0 {
		t.Fatal("a stranger deleted a tournament")
	}
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x3E, del.Bytes()))); code != 0 || len(f.tours) != 0 {
		t.Fatal("owner delete via 0x3E failed")
	}
}

func TestTournamentWithID(t *testing.T) {
	if got := TournamentWithID([]byte{0, 0, 0, 0, 9}, 258); !bytes.Equal(got, []byte{2, 1, 0, 0, 9}) {
		t.Fatalf("%x", got)
	}
	if got := TournamentWithID([]byte{1, 0, 0, 0}, 5); !bytes.Equal(got, []byte{1, 0, 0, 0}) {
		t.Fatal("an assigned id was overwritten")
	}
}

// --- ghosts ---

func preparePostGhost(name string, dataType uint16, size uint32, slot uint16, tags ...string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(size)
		w.String(name)
		w.U16(dataType)
		w.QBuffer([]byte{0xAA, 0xBB})
		w.StructOf(0, func(w *rmc.Writer) { w.U8(0); w.EmptyList() }) // permission: public
		w.StructOf(0, func(w *rmc.Writer) { w.U8(3); w.EmptyList() }) // delete permission
		w.U32(0)
		w.U16(0xFFFF)
		w.U32(0)
		w.List(len(tags))
		for _, tg := range tags {
			w.String(tg)
		}
		w.EmptyList() // rating init params
		w.StructOf(0, func(w *rmc.Writer) { w.U16(slot); w.Bool(true) })
		w.EmptyList() // extra data
	})
	return w.Bytes()
}

func dsCall(t *testing.T, e *Env, pid uint64, method uint32, body []byte) []byte {
	t.Helper()
	_, resp, code := decodeResponse(Dispatch(e, conn(pid), request(ProtoDataStore, method, body)))
	if code != 0 {
		t.Fatalf("datastore %#x: error %#x", method, code)
	}
	return resp
}

func TestMK8DGhostUploadAndDownload(t *testing.T) {
	e, f, blobs := mk8dEnv()
	r := rmc.NewReader(dsCall(t, e, 7, 0x18, preparePostGhost("ghost", 12, 5000, 3, "tt")))
	_, info, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := info.U64()
	url, _ := info.String()
	if url != "https://ds.test/nex-smm2/" || id == 0 {
		t.Fatalf("post info %d %q", id, url)
	}
	if n, _ := info.ListHeader(); n != 0 {
		t.Fatal("headers")
	}
	if n, _ := info.ListHeader(); n != 2 {
		t.Fatal("form fields")
	}
	o := f.objs[id]
	if o == nil || o.DataType != 12 || o.Slot != 3 || o.Owner != 7 || o.Name != "ghost" || len(o.Tags) != 1 || o.Status != MK8DPending || len(o.Raw) == 0 {
		t.Fatalf("stored %+v", o)
	}
	// Not downloadable before the body lands.
	if _, _, code := decodeResponse(Dispatch(e, conn(8), request(ProtoDataStore, 0x19, getBody(id)))); code != rmc.ResultDataStoreNotFound|rmc.ErrorCodeBit && code == 0 {
		t.Fatalf("pending object was served: %#x", code)
	}
	blobs.sizes[MK8DObjectKey(id)] = 4900
	cw := rmc.NewWriter()
	cw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.Bool(true) })
	dsCall(t, e, 7, 0x1A, cw.Bytes())
	if f.objs[id].Status != MK8DComplete || f.objs[id].Size != 4900 {
		t.Fatalf("complete: %+v", f.objs[id])
	}

	gr := rmc.NewReader(dsCall(t, e, 8, 0x19, getBody(id)))
	_, gi, _ := gr.Struct()
	get, _ := gi.String()
	if get != "https://ds.test/get/ghost/"+uitoa(id)+".bin" {
		t.Fatalf("get url %q", get)
	}
	gi.ListHeader()
	if size, _ := gi.U32(); size != 4900 {
		t.Fatalf("size %d", size)
	}
	gi.Buffer()
	if gid, _ := gi.U64(); gid != id || gi.Remaining() != 0 {
		t.Fatal("get info tail")
	}

	// GetMeta with the meta option returns the meta binary.
	mw := rmc.NewWriter()
	mw.StructOf(0, func(w *rmc.Writer) {
		w.U64(id)
		w.StructOf(0, func(w *rmc.Writer) { w.U64(0); w.U16(0) })
		w.U8(4)
		w.U64(0)
	})
	mresp := dsCall(t, e, 8, 0x08, mw.Bytes())
	mr := rmc.NewReader(mresp)
	_, mi, _ := mr.Struct()
	mid, _ := mi.U64()
	owner, _ := mi.U64()
	size, _ := mi.U32()
	name, _ := mi.String()
	dt, _ := mi.U16()
	meta, _ := mi.QBuffer()
	if mid != id || owner != 7 || size != 4900 || name != "ghost" || dt != 12 || !bytes.Equal(meta, []byte{0xAA, 0xBB}) {
		t.Fatalf("meta %d %d %d %q %d %x", mid, owner, size, name, dt, meta)
	}

	// Persistence lookup by owner and slot.
	pw := rmc.NewWriter()
	pw.U64(7)
	pw.U16(3)
	pr := rmc.NewReader(dsCall(t, e, 8, 0x1D, pw.Bytes()))
	_, pi, _ := pr.Struct()
	po, _ := pi.U64()
	ps, _ := pi.U16()
	pd, _ := pi.U64()
	if po != 7 || ps != 3 || pd != id {
		t.Fatal("persistence info")
	}

	// A stranger cannot delete; the owner can.
	del := rmc.NewWriter()
	del.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U64(0) })
	if _, _, code := decodeResponse(Dispatch(e, conn(8), request(ProtoDataStore, 0x04, del.Bytes()))); code == 0 {
		t.Fatal("stranger deleted a ghost")
	}
	dsCall(t, e, 7, 0x04, del.Bytes())
	if _, _, code := decodeResponse(Dispatch(e, conn(8), request(ProtoDataStore, 0x19, getBody(id)))); code == 0 {
		t.Fatal("deleted ghost still downloads")
	}
}

func getBody(id uint64) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(id)
		w.U32(0)
		w.StructOf(0, func(w *rmc.Writer) { w.U64(0); w.U16(0) })
		w.U64(0)
		w.EmptyList()
	})
	return w.Bytes()
}

func TestMK8DOversizedGhostRefused(t *testing.T) {
	e, _, _ := mk8dEnv()
	_, _, code := decodeResponse(Dispatch(e, conn(7), request(ProtoDataStore, 0x18, preparePostGhost("g", 1, mk8dGhostMax+1, 1))))
	if code == 0 {
		t.Fatal("oversized ghost accepted")
	}
}

func TestMK8DDataStoreWithoutStoreKeepsStub(t *testing.T) {
	e := testEnv()
	e.DataStore = DSMK8D
	_, _, code := decodeResponse(Dispatch(e, conn(7), request(ProtoDataStore, 0x08, nil)))
	if code == 0 {
		t.Fatal("GetMeta with no store should be NotFound like the stub")
	}
}

func TestMK8DTournament0x36To0x41AndSmashSeparation(t *testing.T) {
	e, _, _ := mk8dEnv()
	e.Match = NewMatchmakingStore()

	// CreateSimpleSearchObject (0x36) returns u32 id.
	blob := rmc.NewWriter()
	blob.U32(0)
	blob.U64(3)
	create := rmc.NewWriter()
	create.Struct(1, blob.Bytes())
	_, resp, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x36, create.Bytes())))
	if code != 0 {
		t.Fatalf("0x36 create err=%#x", code)
	}
	id, err := rmc.NewReader(resp).U32()
	if err != nil || id != 1 {
		t.Fatalf("0x36 id=%d err=%v", id, err)
	}

	// UpdateSimpleSearchObject (0x37): stranger refused, owner allowed.
	upd := rmc.NewWriter()
	upd.U32(id)
	upd.Struct(1, blob.Bytes())
	if _, _, code := decodeResponse(Dispatch(e, conn(4), request(ProtoMatchmakeExt, 0x37, upd.Bytes()))); code == 0 {
		t.Fatal("stranger updated tournament")
	}
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x37, upd.Bytes()))); code != 0 {
		t.Fatalf("owner update err=%#x", code)
	}

	// SearchSimpleSearchObject (0x39) parses SimpleSearchParam.
	sp := rmc.NewWriter()
	sp.StructOf(0, func(w *rmc.Writer) {
		w.U32(id)
		w.U64(0)
		w.EmptyList()
		w.String("")
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(10) })
		w.U64(0)
	})
	_, sresp, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x39, sp.Bytes())))
	if code != 0 {
		t.Fatalf("0x39 search err=%#x", code)
	}
	if n, err := rmc.NewReader(sresp).ListHeader(); err != nil || n != 1 {
		t.Fatalf("0x39 count=%d err=%v", n, err)
	}

	// SearchSimpleSearchObjectByObjectIds (0x3A) returns matching descriptors for MK8D.
	idsReq := rmc.NewWriter()
	idsReq.List(1)
	idsReq.U32(id)
	_, iresp, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x3A, idsReq.Bytes())))
	if code != 0 {
		t.Fatalf("0x3A by ids err=%#x", code)
	}
	if n, err := rmc.NewReader(iresp).ListHeader(); err != nil || n != 1 {
		t.Fatalf("0x3A count=%d err=%v", n, err)
	}

	// Favorites (0x3F / 0x41 / 0x40).
	favReq := rmc.NewWriter()
	favReq.U32(id)
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x3F, favReq.Bytes()))); code != 0 {
		t.Fatalf("0x3F register fav err=%#x", code)
	}
	_, favResp, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x41, nil)))
	if code != 0 {
		t.Fatalf("0x41 get fav err=%#x", code)
	}
	fr := rmc.NewReader(favResp)
	if n, _ := fr.ListHeader(); n != 1 {
		t.Fatalf("0x41 count=%d", n)
	}
	ver, entry, err := fr.Struct()
	if err != nil || ver != 1 {
		t.Fatalf("0x41 entry struct ver=%d err=%v", ver, err)
	}
	if gotID, _ := entry.U32(); gotID != id {
		t.Fatalf("0x41 entry id=%d, want %d", gotID, id)
	}
	if fr.Remaining() != 0 {
		t.Fatalf("0x41 trailing bytes=%d", fr.Remaining())
	}
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x40, favReq.Bytes()))); code != 0 {
		t.Fatalf("0x40 unregister fav err=%#x", code)
	}

	// DeleteSimpleSearchObject (0x38): stranger refused, owner allowed.
	del := rmc.NewWriter()
	del.U32(id)
	if _, _, code := decodeResponse(Dispatch(e, conn(4), request(ProtoMatchmakeExt, 0x38, del.Bytes()))); code == 0 {
		t.Fatal("stranger deleted tournament via 0x38")
	}
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x38, del.Bytes()))); code != 0 {
		t.Fatalf("owner delete via 0x38 err=%#x", code)
	}

	// Non-MK8D (Smash) keeps 0x37/0x38 room codes and 0x3A queue-group probe untouched.
	smash := testEnv()
	smash.Name = "super-smash-bros-ultimate"
	smash.Match = NewMatchmakingStore()
	if _, _, code := decodeResponse(Dispatch(smash, conn(9), request(ProtoMatchmakeExt, 0x37, nil))); code == 0 {
		t.Fatal("Smash 0x37 without gathering should return SessionVoid, not tournament error")
	}
	for _, tc := range []struct {
		body []byte
		want uint32
	}{
		{nil, 2},
		{[]byte{0, 0, 0, 0}, 2}, // must not be mistaken for an empty MK8D tournament ID list
		{[]byte{1, 0, 0, 0}, 1},
		{[]byte{13, 0, 0, 0}, 13},
	} {
		ok, body, code := decodeResponse(Dispatch(smash, conn(9), request(ProtoMatchmakeExt, 0x3A, tc.body)))
		if !ok || code != 0 {
			t.Fatalf("Smash 0x3A body=%x: ok=%v code=%#x", tc.body, ok, code)
		}
		got, err := rmc.NewReader(body).U32()
		if err != nil || got != tc.want {
			t.Fatalf("Smash 0x3A body=%x: got %d err=%v, want %d", tc.body, got, err, tc.want)
		}
	}
}

func TestMK8DFavoriteCompetitionsEmptyAndOrderedDescriptors(t *testing.T) {
	e, _, _ := mk8dEnv()
	e.Match = NewMatchmakingStore()

	// Empty favorites -> empty list (4 zero bytes).
	_, emptyResp, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x41, nil)))
	if code != 0 {
		t.Fatalf("0x41 empty err=%#x", code)
	}
	er := rmc.NewReader(emptyResp)
	if n, err := er.ListHeader(); err != nil || n != 0 || er.Remaining() != 0 {
		t.Fatalf("0x41 empty resp=%x n=%d err=%v rem=%d", emptyResp, n, err, er.Remaining())
	}

	makeDesc := func(owner uint64, marker uint32) []byte {
		b := rmc.NewWriter()
		b.U32(0) // left 0 so TournamentWithID fills it in
		b.U64(owner)
		b.U32(marker)
		w := rmc.NewWriter()
		w.Struct(1, b.Bytes())
		return w.Bytes()
	}
	for _, marker := range []uint32{0xAA, 0xBB} {
		if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x36, makeDesc(3, marker)))); code != 0 {
			t.Fatalf("0x36 create marker=%#x err=%#x", marker, code)
		}
	}
	// Register favorite 2, a missing/deleted id 999, then 1.
	for _, favID := range []uint32{2, 999, 1} {
		w := rmc.NewWriter()
		w.U32(favID)
		if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x3F, w.Bytes()))); code != 0 {
			t.Fatalf("0x3F id=%d err=%#x", favID, code)
		}
	}
	_, resp, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x41, nil)))
	if code != 0 {
		t.Fatalf("0x41 populated err=%#x", code)
	}
	r := rmc.NewReader(resp)
	n, err := r.ListHeader()
	if err != nil || n != 2 {
		t.Fatalf("0x41 n=%d err=%v", n, err)
	}
	want := []struct {
		id     uint32
		marker uint32
	}{{2, 0xBB}, {1, 0xAA}}
	for i, w := range want {
		ver, s, err := r.Struct()
		if err != nil || ver != 1 {
			t.Fatalf("0x41[%d] ver=%d err=%v", i, ver, err)
		}
		gotID, _ := s.U32()
		_, _ = s.U64()
		gotMarker, _ := s.U32()
		if gotID != w.id || gotMarker != w.marker || s.Remaining() != 0 {
			t.Fatalf("0x41[%d] id=%d marker=%#x rem=%d, want id=%d marker=%#x", i, gotID, gotMarker, s.Remaining(), w.id, w.marker)
		}
	}
	if r.Remaining() != 0 {
		t.Fatalf("0x41 trailing bytes=%d", r.Remaining())
	}
}

func TestMK8DJoinWithExtraParticipants(t *testing.T) {
	e, _, _ := mk8dEnv()
	e.Match = NewMatchmakingStore()
	e.FinalizeCreateSession = true
	e.JoinEchoSession = true // 0x3B must still answer Buffer session_key, matching 0x1E

	_, createdBody, code := decodeResponse(Dispatch(e, conn(10), request(ProtoMatchmakeExt, 0x06, sessionHolder(&Session{MaxParticipants: 12}))))
	if code != 0 {
		t.Fatalf("create session err=%#x", code)
	}
	created, err := readSession(rmc.NewReader(createdBody))
	if err != nil || len(created.SessionKey) == 0 {
		t.Fatalf("readSession err=%v keyLen=%d", err, len(created.SessionKey))
	}

	build0x3B := func(gid uint32, msg string, ignoreBL bool, count uint16, extra uint32) []byte {
		w := rmc.NewWriter()
		w.U32(gid)
		w.String(msg)
		w.Bool(ignoreBL)
		w.U16(count)
		w.U32(extra)
		return w.Bytes()
	}

	// Truncated request is rejected as InvalidArgument.
	trunc := rmc.NewWriter()
	trunc.U32(created.GID)
	trunc.String("hi")
	if _, _, code := decodeResponse(Dispatch(e, conn(20), request(ProtoMatchmakeExt, 0x3B, trunc.Bytes()))); code != rmc.ResultInvalidArgument {
		t.Fatalf("0x3B truncated err=%#x, want InvalidArgument", code)
	}

	// Unknown GID returns SessionVoid.
	if _, _, code := decodeResponse(Dispatch(e, conn(20), request(ProtoMatchmakeExt, 0x3B, build0x3B(999999, "", false, 2, 1)))); code != rmc.ResultSessionVoid {
		t.Fatalf("0x3B unknown gid err=%#x, want SessionVoid", code)
	}

	// Valid join returns session_key Buffer and increments ParticipationCount once (even on repeat).
	for range 2 {
		_, joinBody, code := decodeResponse(Dispatch(e, conn(20), request(ProtoMatchmakeExt, 0x3B, build0x3B(created.GID, "", true, 2, 1))))
		if code != 0 {
			t.Fatalf("0x3B join err=%#x", code)
		}
		jr := rmc.NewReader(joinBody)
		key, err := jr.Buffer()
		if err != nil || !bytes.Equal(key, created.SessionKey) || jr.Remaining() != 0 {
			t.Fatalf("0x3B key=%x err=%v rem=%d, want %x", key, err, jr.Remaining(), created.SessionKey)
		}
	}
	g, ok := e.Match.get(created.GID)
	if !ok || !g.participants[20] || g.sess.ParticipationCount != 2 {
		t.Fatalf("after 0x3B join: ok=%v joined=%v count=%d", ok, ok && g.participants[20], g.sess.ParticipationCount)
	}

	// Non-MK8D title gets NotImplemented for 0x3B.
	other := testEnv()
	other.Match = NewMatchmakingStore()
	if _, _, code := decodeResponse(Dispatch(other, conn(20), request(ProtoMatchmakeExt, 0x3B, build0x3B(created.GID, "", false, 1, 0)))); code != rmc.ResultNotImplemented {
		t.Fatalf("non-MK8D 0x3B err=%#x, want NotImplemented", code)
	}
}

func TestMK8DCompetition0x42And0x43NotImplementedWithoutMutation(t *testing.T) {
	e, f, _ := mk8dEnv()
	e.Match = NewMatchmakingStore()

	blob := rmc.NewWriter()
	blob.U32(0)
	blob.U64(3)
	create := rmc.NewWriter()
	create.Struct(1, blob.Bytes())

	// 0x42 (GetTeamParticipants) must return NotImplemented and NOT create a tournament.
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x42, create.Bytes()))); code != rmc.ResultNotImplemented {
		t.Fatalf("MK8D 0x42 err=%#x, want NotImplemented", code)
	}
	if len(f.tours) != 0 {
		t.Fatalf("MK8D 0x42 mutated tours: %d", len(f.tours))
	}

	// Seed one tournament via 0x3D, then verify 0x43 (FindCommunityByOwner) does NOT delete it.
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x3D, create.Bytes()))); code != 0 || len(f.tours) != 1 {
		t.Fatalf("MK8D 0x3D seed err=%#x tours=%d", code, len(f.tours))
	}
	del := rmc.NewWriter()
	del.U32(1)
	if _, _, code := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x43, del.Bytes()))); code != rmc.ResultNotImplemented {
		t.Fatalf("MK8D 0x43 err=%#x, want NotImplemented", code)
	}
	if len(f.tours) != 1 {
		t.Fatalf("MK8D 0x43 deleted tournament: tours=%d", len(f.tours))
	}

	// Non-MK8D keeps 0x42/0x43 as create/delete and gets NotImplemented for 0x3D/0x3E.
	other := testEnv()
	other.Match = NewMatchmakingStore()
	if _, _, code := decodeResponse(Dispatch(other, conn(3), request(ProtoMatchmakeExt, 0x3D, create.Bytes()))); code != rmc.ResultNotImplemented {
		t.Fatalf("non-MK8D 0x3D err=%#x, want NotImplemented", code)
	}
	if _, _, code := decodeResponse(Dispatch(other, conn(3), request(ProtoMatchmakeExt, 0x3E, del.Bytes()))); code != rmc.ResultNotImplemented {
		t.Fatalf("non-MK8D 0x3E err=%#x, want NotImplemented", code)
	}
	if _, _, code := decodeResponse(Dispatch(other, conn(3), request(ProtoMatchmakeExt, 0x42, create.Bytes()))); code != 0 {
		t.Fatalf("non-MK8D 0x42 err=%#x", code)
	}
	if _, _, code := decodeResponse(Dispatch(other, conn(3), request(ProtoMatchmakeExt, 0x43, del.Bytes()))); code != 0 {
		t.Fatalf("non-MK8D 0x43 err=%#x", code)
	}
}

func TestMK8DSearchParamNormalizationAndFutureDateTime(t *testing.T) {
	e, f, _ := mk8dEnv()
	e.Match = NewMatchmakingStore()

	build := func(owner uint64, code string, dt uint64) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(0)
			w.U64(owner)
			w.EmptyList()
			w.String(code)
			w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(10) })
			w.U64(dt)
		})
		return w.Bytes()
	}

	future := switchnex.MakeDateTime(time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC))
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(prev)

	_, _, errCode := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x39, build(0, " 9011-1089-7879 ", future))))
	if errCode != 0 {
		t.Fatalf("0x39 err=%#x", errCode)
	}
	if f.lastSearch.Code != "901110897879" {
		t.Fatalf("code=%q, want 901110897879", f.lastSearch.Code)
	}
	if !f.lastSearch.DateTime.IsZero() {
		t.Fatalf("future dt=%v, want zero", f.lastSearch.DateTime)
	}
	line := logs.String()
	if !strings.Contains(line, `owner=0`) || !strings.Contains(line, `code="901110897879"`) || !strings.Contains(line, `dt=none`) {
		t.Fatalf("unexpected log line: %q", line)
	}

	// Non-zero owner is redacted and a normal DateTime is preserved.
	logs.Reset()
	ts := time.Date(2026, 12, 18, 12, 30, 0, 0, time.UTC)
	_, _, errCode = decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x39, build(123456789, "", switchnex.MakeDateTime(ts)))))
	if errCode != 0 {
		t.Fatalf("0x39 err=%#x", errCode)
	}
	if !f.lastSearch.DateTime.Equal(ts) {
		t.Fatalf("dt=%v, want %v", f.lastSearch.DateTime, ts)
	}
	line = logs.String()
	if strings.Contains(line, "123456789") || !strings.Contains(line, "owner=~") || !strings.Contains(line, "dt=2026-12-18T12:30:00Z") {
		t.Fatalf("unexpected log line: %q", line)
	}
}

func TestMK8DCreateCompetition0x3DEchoesStoredCode(t *testing.T) {
	e, f, _ := mk8dEnv()
	e.Match = NewMatchmakingStore()

	rawMeta := []byte{0x5a, 0x5a, 0x0f, 0x02, 0x00, 0xca, 0xfe, 0xff}
	tail := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	makeObj := func(id uint32, code string) []byte {
		w := rmc.NewWriter()
		w.U32(id)
		w.U64(3)
		w.List(1)
		w.U32(1)
		w.QBuffer(rawMeta)
		w.U32(99)
		w.String(code)
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(0)
			w.U32(395616)
			w.U32(0)
			w.U32(4800)
			w.U64(0)
			w.U64(0)
		})
		return append(w.Bytes(), tail...)
	}
	f.onSaveTour = func(id uint32, _ []byte) []byte {
		return makeObj(id, "101000000001")
	}

	req := rmc.NewWriter()
	req.Struct(1, makeObj(0, ""))
	_, resp, errCode := decodeResponse(Dispatch(e, conn(3), request(ProtoMatchmakeExt, 0x3D, req.Bytes())))
	if errCode != 0 {
		t.Fatalf("0x3D err=%#x", errCode)
	}
	ver, s, err := rmc.NewReader(resp).Struct()
	if err != nil || ver != 1 {
		t.Fatalf("0x3D struct ver=%d err=%v", ver, err)
	}
	gotID, _ := s.U32()
	_, _ = s.U64()
	n, _ := s.ListHeader()
	for range n {
		_, _ = s.U32()
	}
	gotMeta, _ := s.QBuffer()
	_, _ = s.U32()
	gotCode, _ := s.String()
	_, _, _ = s.Struct()
	gotTail := make([]byte, s.Remaining())
	for i := range gotTail {
		gotTail[i], _ = s.U8()
	}
	if gotID != 1 || gotCode != "101000000001" || !bytes.Equal(gotMeta, rawMeta) || !bytes.Equal(gotTail, tail) {
		t.Fatalf("echoed id=%d code=%q meta=%x tail=%x", gotID, gotCode, gotMeta, gotTail)
	}
}

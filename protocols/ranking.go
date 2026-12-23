// Ranking (0x70) — the common-data profile store, generic Ranking v1 boards,
// and the competition surface.
//
//	0x01 UploadScore              -> bool true; stored per category/player (+ scorestore)
//	0x04 UploadCommonData        -> empty; the profile blob is kept per player
//	0x09 GetRanking              -> RankingResult (MK8D backend or generic board)
//	0x0C GetRankingByPIDList     -> RankingResult
//	0x0D GetRankingByUniqueIDList-> RankingResult
//	0x10 GetCompetitionRanking   -> empty board
//	0x11 SubmitScore             -> bool true for MK8D; ONE zero byte otherwise
//	0x12 GetCompetitionInfo      -> empty competition list
//	0x13 SubmitTime              -> ONE zero byte
//	0x16 GetCommonDataByPIDList  -> one entry per requested PID, IN ORDER
//
// 0x16 is the one that matters most: it renders every other player's name and
// Mii, and left unanswered it is the wall the worldwide modes hit. It never
// returns an error — a player we hold nothing for is an empty entry, which is a
// valid answer, and the ORDER is the contract because the client pairs the nth
// reply with the nth PID it asked about.
//
// The two submissions answer a single zero byte rather than an empty body. An
// empty answer is a different length and the client counts.
//
// 0x09 is Mario Golf's first call after CONNECT (mode 1, category 1280, a
// window of one around itself). Left unanswered it is a hard wall: the game
// takes the NotImplemented and hangs up one second in, which reads on the
// console as "could not connect to the server" (2026-09-20).
package protocols

import (
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	emit "github.com/openpak/rewards-emit"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

// Ranking method numbers.
const (
	methodRankingUploadScore         uint32 = 0x01
	methodRankingUploadCommonData    uint32 = 0x04
	methodRankingGetRanking          uint32 = 0x09
	methodRankingByPIDList           uint32 = 0x0C
	methodRankingByUniqueIDList      uint32 = 0x0D
	methodRankingCompetitionRanking  uint32 = 0x10 // GetCompetitionRankingScore (MK8D wiki 16)
	methodRankingSubmitScore         uint32 = 0x11 // UploadCompetitionRankingScore (17)
	methodRankingGetCompetitionInfo  uint32 = 0x12 // GetCompetitionInfo (18)
	methodRankingSubmitTime          uint32 = 0x13 // UploadScorePack (19)
	methodRankingGetScorePack        uint32 = 0x14 // GetScorePack (20)
	methodRankingCommonDataByPIDList uint32 = 0x16
)

// commonDataMaxEntries bounds a by-PID request. The count arrives off the
// network; without a bound an absurd one loops for a very long time over a body
// a few bytes long.
const commonDataMaxEntries = 512

// commonDataMaxLen bounds one stored profile.
const commonDataMaxLen = 4096

type rkEntry struct {
	PID        uint64    `json:"pid"`
	UniqueID   uint64    `json:"uid,omitempty"`
	Category   uint32    `json:"cat"`
	Score      uint32    `json:"score"`
	OrderBy    uint8     `json:"order"`
	UpdateMode uint8     `json:"update_mode,omitempty"`
	Groups     []byte    `json:"groups,omitempty"`
	Param      uint64    `json:"param,omitempty"`
	Updated    time.Time `json:"updated"`
}

type rankingStore struct {
	mu     sync.Mutex
	common map[uint64][]byte
	boards map[uint32]map[uint64]rkEntry
}

func (rs *rankingStore) putMem(pid uint64, blob []byte) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.common == nil {
		rs.common = map[uint64][]byte{}
	}
	rs.common[pid] = blob
}

func (rs *rankingStore) put(env *Env, pid uint64, blob []byte) {
	rs.putMem(pid, blob)
	env.putBlob(nsRkCommon, fmt.Sprintf("%x", pid), blob)
}

func (rs *rankingStore) get(pid uint64) []byte {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.common[pid]
}

func (rs *rankingStore) loadScoreMem(en rkEntry) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.boards == nil {
		rs.boards = map[uint32]map[uint64]rkEntry{}
	}
	if rs.boards[en.Category] == nil {
		rs.boards[en.Category] = map[uint64]rkEntry{}
	}
	en.Groups = append([]byte(nil), en.Groups...)
	rs.boards[en.Category][en.PID] = en
}

func (rs *rankingStore) putScoreMem(en rkEntry) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.boards == nil {
		rs.boards = map[uint32]map[uint64]rkEntry{}
	}
	if rs.boards[en.Category] == nil {
		rs.boards[en.Category] = map[uint64]rkEntry{}
	}
	if old, ok := rs.boards[en.Category][en.PID]; ok && en.UpdateMode == 0 {
		if en.OrderBy == 0 && en.Score >= old.Score {
			return false
		}
		if en.OrderBy == 1 && en.Score <= old.Score {
			return false
		}
	}
	en.Groups = append([]byte(nil), en.Groups...)
	rs.boards[en.Category][en.PID] = en
	return true
}

func (rs *rankingStore) putScore(env *Env, pid, uid uint64, sd RankingScore) {
	if sd.OrderBy > 1 || sd.UpdateMode > 1 {
		return
	}
	now := time.Now().UTC()
	if env.now != nil {
		now = env.now().UTC()
	}
	en := rkEntry{
		PID:        pid,
		UniqueID:   uid,
		Category:   sd.Category,
		Score:      sd.Score,
		OrderBy:    sd.OrderBy,
		UpdateMode: sd.UpdateMode,
		Groups:     append([]byte(nil), sd.Groups...),
		Param:      sd.Param,
		Updated:    now,
	}
	if rs.putScoreMem(en) {
		env.keepRkBoard(en)
	}
}

func (rs *rankingStore) query(env *Env, caller uint64, q RankQuery) ([]RankRow, int) {
	rs.mu.Lock()
	cat := rs.boards[q.Category]
	if len(cat) == 0 {
		rs.mu.Unlock()
		return nil, 0
	}
	entries := make([]rkEntry, 0, len(cat))
	for _, en := range cat {
		if q.GroupIndex != 0xFF && !(len(en.Groups) > int(q.GroupIndex) && en.Groups[q.GroupIndex] == q.GroupNum) {
			continue
		}
		entries = append(entries, en)
	}
	rs.mu.Unlock()
	if len(entries) == 0 {
		return nil, 0
	}
	asc := entries[0].OrderBy == 0
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.Score != b.Score {
			if asc {
				return a.Score < b.Score
			}
			return a.Score > b.Score
		}
		if !a.Updated.Equal(b.Updated) {
			return a.Updated.Before(b.Updated)
		}
		return a.PID < b.PID
	})
	if q.Mode == RankModeFriendRange || q.Mode == RankModeFriendNear {
		friendSet := map[uint64]bool{caller: true}
		if q.Self != 0 {
			friendSet[q.Self] = true
		}
		for _, f := range env.FriendPIDs(caller) {
			friendSet[f] = true
		}
		filtered := entries[:0]
		for _, en := range entries {
			if friendSet[en.PID] {
				filtered = append(filtered, en)
			}
		}
		entries = filtered
		if len(entries) == 0 {
			return nil, 0
		}
	}
	total := len(entries)
	ranked := make([]RankRow, total)
	for i, en := range entries {
		order := uint32(i + 1)
		if q.Calc == 0 && i > 0 && entries[i].Score == entries[i-1].Score {
			order = ranked[i-1].Order
		}
		ranked[i] = RankRow{
			PID:      en.PID,
			UniqueID: en.UniqueID,
			Order:    order,
			Category: en.Category,
			Score:    en.Score,
			Groups:   append([]byte(nil), en.Groups...),
			Param:    en.Param,
			Updated:  en.Updated,
		}
	}
	length := int(q.Length)
	if length == 0 || length > 255 {
		length = 20
	}
	var selected []RankRow
	switch {
	case q.PIDs != nil:
		want := map[uint64]bool{}
		for _, p := range q.PIDs {
			want[p] = true
		}
		for _, row := range ranked {
			if want[row.PID] {
				selected = append(selected, row)
				if len(selected) >= length {
					break
				}
			}
		}
	case q.UniqueIDs != nil:
		want := map[uint64]bool{}
		for _, u := range q.UniqueIDs {
			want[u] = true
		}
		for _, row := range ranked {
			if want[row.UniqueID] {
				selected = append(selected, row)
				if len(selected) >= length {
					break
				}
			}
		}
	case q.Mode == RankModeSelf:
		for _, row := range ranked {
			if row.PID == q.Self {
				selected = []RankRow{row}
				break
			}
		}
	case q.Mode == RankModeAround || q.Mode == RankModeFriendNear:
		for i, row := range ranked {
			if row.PID == q.Self {
				start := max(0, i-length/2)
				if len(ranked) > length && start > len(ranked)-length {
					start = len(ranked) - length
				}
				end := min(len(ranked), start+length)
				selected = ranked[start:end]
				break
			}
		}
	default:
		off := min(int(q.Offset), RankingMaxOffset)
		if off < len(ranked) {
			limit := min(length, RankingMaxOffset-off)
			end := min(len(ranked), off+limit)
			selected = ranked[off:end]
		}
	}
	for i := range selected {
		selected[i].CommonData = rs.get(selected[i].PID)
	}
	return selected, total
}

func rankingHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	env.hydrate()
	if env.Name == "splatoon-2" {
		if resp, ok := rankingSplatoon2(env, c, msg); ok {
			return resp
		}
	}
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case methodRankingUploadScore: // (RankingScoreData, u64 uniqueID) -> bool true
		// Mario Golf posts its match points here the moment a ranked match
		// ends (2026-09-21, console: EndParticipation then 0x70/0x01 with
		// category 26, score 1037). Answering NotImplemented disconnects the
		// client with 2306-0103 and the game reports the points as lost, so
		// the upload is acknowledged, never refused. Scores are not stored —
		// same stance as DataStore: shapes first, persistence later.
		logUploadScore(env, c, msg.Body)
		storeUploadScore(env, c, msg.Body)
		return boolTrue(msg)

	case methodRankingUploadCommonData: // (Buffer commonData, …) -> empty
		// MK8D's profile is 132 bytes; the cap keeps a blob inside the QBuffer
		// (u16) it is served back in.
		if blob, err := r.Buffer(); err == nil && len(blob) <= commonDataMaxLen {
			env.ranking.put(env, c.PID, blob)
			if env.mk8dReady() {
				uid, _ := r.U64()
				ctx, cancel := ctxDB()
				if err := env.MK8D.PutCommonData(ctx, c.PID, uid, blob); err != nil {
					log.Printf("[%s] mk8d: common data: %v", env.Name, err)
				}
				cancel()
			}
		}
		return success(msg, nil)

	case methodRankingCommonDataByPIDList:
		return success(msg, commonDataByPIDs(env, msg.Body))

	case methodRankingSubmitScore: // UploadCompetitionRankingScore
		competitionUpload(env, c, msg)
		if env.mk8dReady() {
			return boolTrue(msg)
		}
		// Answered with one zero byte, not an empty body (kept as measured).
		return success(msg, []byte{0})

	case methodRankingSubmitTime: // UploadScorePack(RankingScoreData, qBuffer)
		scorePackUpload(env, c, msg)
		return success(msg, []byte{0})

	case methodRankingGetScorePack:
		return scorePackGet(env, msg)

	case methodRankingGetRanking, methodRankingByPIDList, methodRankingByUniqueIDList:
		// RankingResult from the store; the empty board without one (a valid
		// answer, unlike an error).
		return rankingBoard(env, c, msg)

	case methodRankingCompetitionRanking:
		return competitionRanking(env, msg)

	case methodRankingGetCompetitionInfo:
		return competitionInfo(env, msg)

	default:
		return notImplemented(env, msg)
	}
}

// logUploadScore reads what it can of an UploadScore body for the log: a
// structure version byte, then the RankingScoreData category and score.
// Best effort only — a shape we do not recognise is still acknowledged,
// because refusing is what walls the mode off entirely.
func logUploadScore(env *Env, c *prudplite.Connection, body []byte) {
	sd, err := readRankingScoreData(rmc.NewReader(body))
	if err != nil {
		logHex(env, c.PID, "UploadScore unparsed", body)
		return
	}
	log.Printf("[%s] ranking: pid=%s upload category=%d score=%d order=%d update_mode=%d groups=%x param=%d",
		env.Name, redact.Tag(c.PID), sd.Category, sd.Score, sd.OrderBy, sd.UpdateMode, sd.Groups, sd.Param)
}

// storeUploadScore keeps the score in the title's backend (MK8D) or generic
// Ranking v1 board + scorestore.
func storeUploadScore(env *Env, c *prudplite.Connection, body []byte) {
	r := rmc.NewReader(body)
	sd, err := readRankingScoreData(r)
	if err != nil {
		return
	}
	uid, _ := r.U64()
	if env.courses() == nil {
		keepScore(env, c.PID, sd)
		env.ranking.putScore(env, c.PID, uid, sd)
		return
	}
	ctx, cancel := ctxDB()
	defer cancel()
	if _, err := env.courses().UploadScore(ctx, c.PID, uid, sd); err != nil {
		log.Printf("[%s] mk8d: store score: %v", env.Name, err)
	}
}

func competitionUpload(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) {
	logHex(env, c.PID, "UploadCompetitionRankingScore", msg.Body) // field meanings are unconfirmed
	if !env.mk8dReady() {
		return
	}
	u, err := readCompetitionUpload(msg.Body)
	if err != nil {
		log.Printf("[%s] mk8d: competition upload decode failed: %v", env.Name, err)
		return
	}
	if len(u.Metadata) > 0x100 {
		log.Printf("[%s] mk8d: competition upload metadata too large: %dB", env.Name, len(u.Metadata))
		return
	}
	ctx, cancel := ctxDB()
	defer cancel()
	if err := env.MK8D.CompetitionUpload(ctx, c.PID, u); err != nil {
		log.Printf("[%s] mk8d: competition upload: %v", env.Name, err)
		return
	}
	// One tournament entered per (tournament, season, player): a better score re-uploaded
	// never counts twice. The distinct key is the tournament id.
	env.Rewards.Event(emit.Event{ID: fmt.Sprintf("mk8d:tour:%d:%d:%d:entered", u.ID, u.Season, c.PID), Metric: "kart_tournaments_entered",
		Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)}, Keys: []string{fmt.Sprintf("mk8d:%d:%d", u.ID, u.Season)}})
}

// competitionRanking answers GetCompetitionRankingScore: the last N+1 seasons.
func competitionRanking(env *Env, msg *rmc.RMCMessage) []byte {
	empty := writeCompetitionSeasons(nil)
	if !env.mk8dReady() {
		return success(msg, empty)
	}
	_, p, err := rmc.NewReader(msg.Body).Struct()
	if err != nil {
		return success(msg, empty)
	}
	id, err := p.U32()
	if err != nil {
		return success(msg, empty)
	}
	_, length, err := readResultRange(p)
	if err != nil || length > 5 {
		return success(msg, empty)
	}
	ctx, cancel := ctxDB()
	defer cancel()
	seasons, err := env.MK8D.CompetitionScores(ctx, id, length, 20)
	if err != nil {
		log.Printf("[%s] mk8d: competition scores: %v", env.Name, err)
		return success(msg, empty)
	}
	return success(msg, writeCompetitionSeasons(seasons))
}

// competitionInfo answers GetCompetitionInfo: the competitions by popularity.
func competitionInfo(env *Env, msg *rmc.RMCMessage) []byte {
	empty := writeCompetitionList(nil)
	if !env.mk8dReady() {
		return success(msg, empty)
	}
	_, p, err := rmc.NewReader(msg.Body).Struct()
	if err != nil {
		return success(msg, empty)
	}
	if _, err = p.U8(); err != nil {
		return success(msg, empty)
	}
	offset, length, err := readResultRange(p)
	if err != nil || length > 100 {
		return success(msg, empty)
	}
	if length == 0 {
		length = 100
	}
	ctx, cancel := ctxDB()
	defer cancel()
	list, err := env.MK8D.CompetitionList(ctx, int(offset), int(length))
	if err != nil {
		log.Printf("[%s] mk8d: competition list: %v", env.Name, err)
		return success(msg, empty)
	}
	return success(msg, writeCompetitionList(list))
}

// scorePackUpload keeps an UploadScorePack metadata blob per player and category.
func scorePackUpload(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) {
	if env.courses() == nil && env.Scores == nil {
		return
	}
	r := rmc.NewReader(msg.Body)
	sd, err := readRankingScoreData(r)
	if err != nil {
		logHex(env, c.PID, "UploadScorePack unparsed", msg.Body)
		return
	}
	if env.courses() == nil {
		keepScore(env, c.PID, sd)
		return
	}
	meta, err := r.QBuffer()
	if err != nil || len(meta) > commonDataMaxLen {
		return
	}
	ctx, cancel := ctxDB()
	defer cancel()
	if env.mk8dReady() {
		env.MK8D.PutScorePack(ctx, c.PID, sd.Category, meta)
	}
	if _, err := env.courses().UploadScore(ctx, c.PID, 0, sd); err != nil {
		log.Printf("[%s] mk8d: score pack score: %v", env.Name, err)
	}
}

// scorePackGet answers GetScorePack: one qBuffer per requested PID, in order.
func scorePackGet(env *Env, msg *rmc.RMCMessage) []byte {
	build := func(blobs [][]byte) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.List(len(blobs))
			for _, b := range blobs {
				w.QBuffer(b)
			}
		})
		return success(msg, w.Bytes())
	}
	r := rmc.NewReader(msg.Body)
	pids, err := readU64List(r, commonDataMaxEntries)
	if err != nil {
		return build(nil)
	}
	category, err := r.U32()
	if err != nil {
		return build(nil)
	}
	blobs := make([][]byte, len(pids))
	if env.mk8dReady() {
		ctx, cancel := ctxDB()
		defer cancel()
		if got, err := env.MK8D.ScorePacks(ctx, pids, category); err == nil {
			for i, pid := range pids {
				blobs[i] = got[pid]
			}
		}
	}
	return build(blobs)
}

// commonDataByPIDs answers one entry per requested PID, in the order asked.
// Never an error: an unreadable request falls back to the empty list rather
// than refusing, because refusing is what walls the mode off entirely.
func commonDataByPIDs(env *Env, body []byte) []byte {
	empty := func() []byte {
		w := rmc.NewWriter()
		w.EmptyList()
		return w.Bytes()
	}
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil || n == 0 || n > commonDataMaxEntries {
		return empty()
	}
	pids := make([]uint64, 0, n)
	for range n {
		pid, err := r.U64()
		if err != nil {
			return empty()
		}
		pids = append(pids, pid)
	}
	// The shape Nintendo answers: a structure (version 0) holding the list, each
	// profile a QBuffer (u16 length). Bare u32 Buffers parse harmlessly while
	// every entry is empty, but the first real profile makes MK8D read garbage
	// and abort ~10 s later with 2162-0001 (console, 2026-10-08).
	var stored map[uint64][]byte
	if env.mk8dReady() {
		ctx, cancel := ctxDB()
		stored, _ = env.MK8D.CommonData(ctx, pids)
		cancel()
	}
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.List(len(pids))
		for _, pid := range pids {
			blob := env.ranking.get(pid)
			if blob == nil {
				blob = stored[pid]
			}
			w.QBuffer(blob) // absent renders as a zero-length blob
		}
	})
	return w.Bytes()
}

// Ranking2 (0x7A) — the per-category board and the common data (player name +
// Mii) that renders it.
//
//	0x01 PutScore          -> empty; scores are kept, best-per-category
//	0x02 GetCommonData     -> Ranking2CommonData for the REQUESTED player
//	0x03 PutCommonData     -> empty
//	0x04 DeleteCommonData  -> empty
//	0x05 GetRanking        -> Ranking2Info{list, lowestRank, numRankedIn, season}
//	0x07 GetCategorySetting-> Ranking2CategorySetting
//	0x0B GetEstimateMyRank -> Ranking2EstimateScoreRankOutput
//
// Three shapes here are unforgiving and were all got wrong before:
//
//   - CommonData's mii and binary blobs are QBuffers (u16 length), not Buffers,
//     and an unnamed player's name is a zero-length string, not a lone NUL. A
//     board cites players whose common data we do not hold, so those empty
//     names are the normal case, and one byte each shifts everything after.
//   - GetCommonData for a player we know nothing about answers an EMPTY
//     STRUCTURE. Zero bytes is not the same thing: the client extracts a
//     structure from the empty reply and overruns its buffer (2306-0116).
//   - CategorySetting's reset month is a u16. Written as a u32 it inserts two
//     bytes and the rest of the structure reads shifted.
//
// The board's lowest rank is a CONFIGURATION ceiling, not a count of entrants —
// the same number has to come back from GetCategorySetting, because the two
// describe one category. Reporting a count there means zero on an empty board,
// and the game asks for the board again forever without ever drawing it.
package protocols

import (
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// ranking2LowestRank is the ceiling the category retains.
const ranking2LowestRank uint32 = 10000

type r2Common struct {
	userName   string
	mii        []byte
	binaryData []byte
}

// write renders the Ranking2CommonData structure. A zero value renders as the
// empty structure a player we hold nothing for gets.
func (c r2Common) write(w *rmc.Writer) {
	w.StructOf(1, func(w *rmc.Writer) {
		w.StringEmptyZero(c.userName)
		w.QBuffer(c.mii)
		w.QBuffer(c.binaryData)
	})
}

type r2Entry struct {
	pid         uint64
	nexUniqueID uint64
	misc        uint64
	score       uint32
}

type r2CommonStore struct {
	mu           sync.Mutex
	data         map[uint64]r2Common
	boards       map[uint32]map[uint64]r2Entry
	namedBoards  map[string]map[uint64]r2Entry
}

func (s *r2CommonStore) get(pid uint64) (r2Common, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.data[pid]
	return c, ok
}

func (s *r2CommonStore) put(pid uint64, c r2Common) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[uint64]r2Common{}
	}
	s.data[pid] = c
}

func (s *r2CommonStore) drop(pid uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, pid)
}

// submit keeps the best score per (category, player).
func (s *r2CommonStore) submit(category uint32, e r2Entry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.boards == nil {
		s.boards = map[uint32]map[uint64]r2Entry{}
	}
	if s.boards[category] == nil {
		s.boards[category] = map[uint64]r2Entry{}
	}
	if old, ok := s.boards[category][e.pid]; ok && old.score >= e.score {
		return false
	}
	s.boards[category][e.pid] = e
	return true
}

// load restores a persisted entry at startup.
func (s *r2CommonStore) load(category uint32, e r2Entry) { s.submit(category, e) }

// submitBoard keeps the best score per (namedBoard, player).
func (s *r2CommonStore) submitBoard(board string, e r2Entry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.namedBoards == nil {
		s.namedBoards = map[string]map[uint64]r2Entry{}
	}
	if s.namedBoards[board] == nil {
		s.namedBoards[board] = map[uint64]r2Entry{}
	}
	if old, ok := s.namedBoards[board][e.pid]; ok && old.score >= e.score {
		return false
	}
	s.namedBoards[board][e.pid] = e
	return true
}

// namedBoard returns a named board's entries, best first.
func (s *r2CommonStore) namedBoard(board string) []r2Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]r2Entry, 0, len(s.namedBoards[board]))
	for _, e := range s.namedBoards[board] {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].pid < out[j].pid
	})
	return out
}

// board returns a category's entries, best first.
func (s *r2CommonStore) board(category uint32) []r2Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]r2Entry, 0, len(s.boards[category]))
	for _, e := range s.boards[category] {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].pid < out[j].pid
	})
	return out
}

func ranking2Handler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	env.hydrate()
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case 0x01: // PutScore(list<Ranking2ScoreData>, u64 nexUniqueID) -> empty
		return success(msg, putRanking2Score(env, c, r))

	case 0x02: // GetCommonData(u32 optionFlags, PID target, u64 uniqueID)
		if _, err := r.U32(); err != nil { // optionFlags
			return errorResp(msg, rmc.ResultRanking2InvalidArg)
		}
		target, err := r.U64()
		if err != nil || target == 0 {
			target = c.PID
		}
		common, _ := env.r2common.get(target) // a miss renders as the empty structure
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			common.write(w)
			return w.Bytes()
		}())

	case 0x03: // PutCommonData(Ranking2CommonData, u64 uniqueID) -> empty
		if _, _, err := r.StructHeader(); err != nil {
			return errorResp(msg, rmc.ResultRanking2InvalidArg)
		}
		userName, err := r.String()
		if err != nil {
			return errorResp(msg, rmc.ResultRanking2InvalidArg)
		}
		mii, err := r.QBuffer()
		if err != nil {
			return errorResp(msg, rmc.ResultRanking2InvalidArg)
		}
		binaryData, err := r.QBuffer()
		if err != nil {
			return errorResp(msg, rmc.ResultRanking2InvalidArg)
		}
		rc := r2Common{userName: userName, mii: mii, binaryData: binaryData}
		env.r2common.put(c.PID, rc)
		env.keepR2Common(c.PID, rc)
		return success(msg, nil)

	case 0x04: // DeleteCommonData -> empty
		env.r2common.drop(c.PID)
		env.deleteBlob(nsR2Common, fmt.Sprintf("%x", c.PID))
		return success(msg, nil)

	case 0x05: // GetRanking(Ranking2GetParam) -> Ranking2Info
		return success(msg, ranking2Info(env, r))

	case 0x07: // GetCategorySetting(u32 category) -> Ranking2CategorySetting
		cat, _ := r.U32()
		resetDay := uint8(0)
		resetMode := uint8(0)
		maxBack := uint8(0)
		if env.Name == "super-mario-bros-35" && cat == SMB35CoinRankingCat {
			// Weekly Coin Ranking (Monday 00:00 UTC), retaining 10 past seasons
			// (verified against SMB35 v1.0.2 CSceneRanking at 0x87110..0x8712c).
			resetDay = 1
			resetMode = 2
			maxBack = 10
		}
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.StructOf(1, func(w *rmc.Writer) {
				w.U32(0)                  // MinScore
				w.U32(999999999)          // MaxScore
				w.U32(ranking2LowestRank) // LowestRank — agrees with GetRanking
				w.U16(4095)               // ResetMonth: every month (u16, not u32)
				w.U8(resetDay)            // ResetDay
				w.U8(0)                   // ResetHour
				w.U8(resetMode)           // ResetMode
				w.U8(maxBack)             // MaxSeasonsToGoBack
				w.Bool(true)              // ScoreOrder: descending
			})
			return w.Bytes()
		}())

	case 0x0B: // GetEstimateMyRank(param{category, seasonsBack}) -> estimate
		return success(msg, estimateMyRank(env, c, r))

	default:
		return notImplemented(env, msg)
	}
}

// putRanking2Score records the submitted scores. This is the method that fills
// the board: without it the board can only ever be empty, whatever GetRanking
// does downstream.
func putRanking2Score(env *Env, c *prudplite.Connection, r *rmc.Reader) []byte {
	n, err := r.ListHeader()
	if err != nil || n > 256 { // the count comes off the network; bound it
		return nil
	}
	type submitted struct {
		category uint32
		score    uint32
		misc     uint64
	}
	scores := make([]submitted, 0, n)
	for range n {
		if _, _, err := r.StructHeader(); err != nil {
			return nil
		}
		category, err := r.U32()
		if err != nil {
			return nil
		}
		score, err := r.U32()
		if err != nil {
			return nil
		}
		misc, err := r.U64()
		if err != nil {
			misc = 0
		}
		scores = append(scores, submitted{category: category, score: score, misc: misc})
	}
	uniqueID, _ := r.U64()
	for _, s := range scores {
		if env.Scores.HasCore() {
			// The core holds the board; nothing is kept in memory or in blobs.
			keepRanking2Score(env, c.PID, s.category, s.score, uniqueID, s.misc)
			continue
		}
		en := r2Entry{pid: c.PID, nexUniqueID: uniqueID, misc: s.misc, score: s.score}
		if env.r2common.submit(s.category, en) {
			env.keepR2Board(s.category, en)
		}
		keepRanking2Score(env, c.PID, s.category, s.score, uniqueID, s.misc)
	}
	return nil
}

// ranking2Info renders a category's board.
func ranking2Info(env *Env, r *rmc.Reader) []byte {
	category, offset, length, seasonsBack := readRanking2GetParam(r)
	var (
		all    []r2Entry
		base   int
		total  int
		season int32
	)
	if env.Name == "super-mario-bros-35" {
		board, s, valid := env.smb35SeasonBoard(category, seasonsBack)
		season = s
		if valid {
			all, base, total = env.r2NamedBoard(board, offset, length)
		}
	} else {
		all, base, total = env.r2board(category, offset, length)
	}

	start := 0
	end := len(all)

	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.List(end - start)
		for i := start; i < end; i++ {
			e := all[i]
			common, _ := env.r2common.get(e.pid)
			if common.userName == "" && env.AccountName != nil {
				common.userName = env.AccountName(e.pid)
			}
			w.StructOf(1, func(w *rmc.Writer) {
				w.U64(e.misc)
				w.U64(e.nexUniqueID)
				w.U64(e.pid)
				w.U32(uint32(base + i + 1)) // rank counts from one
				w.U32(e.score)
				common.write(w)
			})
		}
		w.U32(ranking2LowestRank)
		w.U32(uint32(total))
		w.U32(uint32(season)) // Season (i32)
	})
	return w.Bytes()
}

// r2NamedBoard returns a window of a named Ranking2 board (such as a weekly
// season board "r2-100-s335" or Special Battle board "r2-201").
func (e *Env) r2NamedBoard(board string, offset, length uint32) (rows []r2Entry, base, total int) {
	if e.Scores.HasCore() {
		ctx, cancel := scoreCtx()
		defer cancel()
		page, n, err := e.Scores.Page(ctx, e.Name, board, int(offset), int(length))
		if err != nil {
			log.Printf("[%s] ranking2: read board %s: %v", e.Name, board, err)
			return nil, 0, 0
		}
		for _, r := range page {
			rows = append(rows, r2Entry{pid: r.PID, nexUniqueID: uint64(r.UID), misc: uint64(r.Misc), score: uint32(r.Score)})
		}
		return rows, min(int(offset), n), n
	}
	all := e.r2common.namedBoard(board)
	start := min(int(offset), len(all))
	end := len(all)
	if length > 0 && start+int(length) < end {
		end = start + int(length)
	}
	return all[start:end], start, len(all)
}

// r2board returns a window of a category's board, best first, the rank of its first row minus one,
// and the board's size. The core serves it when the title has one; otherwise the in-memory board.
func (e *Env) r2board(category, offset, length uint32) (rows []r2Entry, base, total int) {
	if e.Scores.HasCore() {
		ctx, cancel := scoreCtx()
		defer cancel()
		page, n, err := e.Scores.Page(ctx, e.Name, BoardRanking2(category), int(offset), int(length))
		if err != nil {
			log.Printf("[%s] ranking2: read board: %v", e.Name, err)
			return nil, 0, 0
		}
		for _, r := range page {
			rows = append(rows, r2Entry{pid: r.PID, nexUniqueID: uint64(r.UID), misc: uint64(r.Misc), score: uint32(r.Score)})
		}
		return rows, min(int(offset), n), n
	}
	all := e.r2common.board(category)
	start := min(int(offset), len(all))
	end := len(all)
	if length > 0 && start+int(length) < end {
		end = start + int(length)
	}
	return all[start:end], start, len(all)
}

// readRanking2GetParam parses Ranking2GetParam. NEX 4.6 clients (SMB35 v1.0.2
// at 0x156f60, PAC-MAN 99) serialize 38 bytes inside the struct:
//
//	u64 nexUniqueID, u64 principalID, u32 category, u32 offset, u32 length,
//	u32 optionFlags, u32 sortFlags, u8 mode, u8 numSeasonsToGoBack.
//
// Shorter 12-byte payloads fall back to (category, offset, length).
func readRanking2GetParam(r *rmc.Reader) (category, offset, length uint32, seasonsBack uint8) {
	_, sub, err := r.Struct()
	if err != nil {
		return 0, 0, 0, 0
	}
	if sub.Remaining() >= 38 {
		_, _ = sub.U64() // nexUniqueID
		_, _ = sub.U64() // principalID
		category, _ = sub.U32()
		offset, _ = sub.U32()
		length, _ = sub.U32()
		_, _ = sub.U32() // optionFlags
		_, _ = sub.U32() // sortFlags
		_, _ = sub.U8()  // mode
		seasonsBack, _ = sub.U8()
		return category, offset, length, seasonsBack
	}
	category, _ = sub.U32()
	offset, _ = sub.U32()
	length, _ = sub.U32()
	return category, offset, length, 0
}

// r2NamedRank is the caller's rank on a named Ranking2 board.
func (e *Env) r2NamedRank(board string, pid uint64) (rank, score uint32, total int) {
	if e.Scores.HasCore() {
		ctx, cancel := scoreCtx()
		defer cancel()
		pos, sc, n, err := e.Scores.PositionOf(ctx, e.Name, board, pid)
		if err != nil {
			log.Printf("[%s] ranking2: rank %s: %v", e.Name, board, err)
		}
		if pos == 0 {
			return uint32(n + 1), 0, n
		}
		return uint32(pos), uint32(sc), n
	}
	all := e.r2common.namedBoard(board)
	rank = uint32(len(all) + 1)
	for i, en := range all {
		if en.pid == pid {
			return uint32(i + 1), en.score, len(all)
		}
	}
	return rank, 0, len(all)
}

// r2rank is the caller's rank on a category (just behind the last when unranked), its score and the
// board's size.
func (e *Env) r2rank(category uint32, pid uint64) (rank, score uint32, total int) {
	if e.Scores.HasCore() {
		ctx, cancel := scoreCtx()
		defer cancel()
		pos, sc, n, err := e.Scores.PositionOf(ctx, e.Name, BoardRanking2(category), pid)
		if err != nil {
			log.Printf("[%s] ranking2: rank: %v", e.Name, err)
		}
		if pos == 0 {
			return uint32(n + 1), 0, n
		}
		return uint32(pos), uint32(sc), n
	}
	all := e.r2common.board(category)
	rank = uint32(len(all) + 1)
	for i, en := range all {
		if en.pid == pid {
			return uint32(i + 1), en.score, len(all)
		}
	}
	return rank, 0, len(all)
}

// estimateMyRank answers where the caller sits. Our rank is exact — it is
// computed over the whole list — so the sampling rate is one; the real service
// estimates from a sample because it ranks millions of players.
func estimateMyRank(env *Env, c *prudplite.Connection, r *rmc.Reader) []byte {
	_, sub, err := r.Struct()
	if err != nil {
		return nil
	}
	category, _ := sub.U32()
	seasonsBack, _ := sub.U8()

	var (
		rank   uint32
		score  uint32
		total  int
		season int32
	)
	if env.Name == "super-mario-bros-35" {
		board, s, valid := env.smb35SeasonBoard(category, seasonsBack)
		season = s
		if valid {
			rank, score, total = env.r2NamedRank(board, c.PID)
		}
		// SMB35 CSceneRanking treats rank=0 as unranked and only populates score
		// when rank != 0 (0x87f78: ldr w10, [x19, #0x464]; cbz w10).
		if score == 0 {
			rank = 0
		}
	} else {
		rank, score, total = env.r2rank(category, c.PID)
	}

	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.U32(rank)
		w.U32(uint32(total))
		w.U32(score)
		w.U32(category)
		w.U32(uint32(season)) // Season (i32)
		w.U8(1)               // SamplingRate: exact
	})
	return w.Bytes()
}

// ---------------------------------------------------------------------------
// MatchmakeReferee 0x78
// ---------------------------------------------------------------------------

// Referee method numbers. EndRound is 3, and 4 is the PARTIAL report — not the
// no-report variant, which is 5. Serving the no-report behaviour on 4 answers
// the wrong question and leaves 5 unanswered.
const (
	methodRefereeStartRound         uint32 = 1
	methodRefereeGetStartRoundParam uint32 = 2
	methodRefereeEndRound           uint32 = 3
	methodRefereeEndRoundPartial    uint32 = 4
	methodRefereeEndRoundNoReport   uint32 = 5
	methodRefereeRoundParticipants  uint32 = 6
	methodRefereeNotSummarizedRound uint32 = 7
	methodRefereeGetRound           uint32 = 8
	methodRefereeStatsPrimary       uint32 = 9
	methodRefereeStatsPrimaries     uint32 = 10
	methodRefereeStatsAll           uint32 = 11
	methodRefereeCreateStats        uint32 = 12
	methodRefereeGetOrCreateStats   uint32 = 13
	methodRefereeResetStats         uint32 = 14
)

type round struct {
	gid      uint32
	gameMode uint32
	eventID  uint32
	pids     []uint64
	params   []byte
	started  time.Time
	smb35    map[uint64]smb35RoundRecord
}

type roundStore struct {
	mu     sync.Mutex
	next   uint64
	rounds map[uint64]round
}

const roundLifetime = time.Hour

func (rs *roundStore) start(rd round) uint64 {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.rounds == nil {
		rs.rounds = map[uint64]round{}
	}
	for id, old := range rs.rounds {
		if time.Since(old.started) > roundLifetime {
			delete(rs.rounds, id)
		}
	}
	rs.next++
	rd.started = time.Now()
	rs.rounds[rs.next] = rd
	return rs.next
}

func (rs *roundStore) get(id uint64) (round, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rd, ok := rs.rounds[id]
	return rd, ok
}

func (rs *roundStore) end(id uint64) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	_, ok := rs.rounds[id]
	delete(rs.rounds, id)
	return ok
}

func refereeHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case methodRefereeStartRound:
		return startRound(env, c, msg, r)

	case methodRefereeGetStartRoundParam: // (u64 roundID) -> the StartRound body, echoed
		roundID, err := r.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultRefereeInvalidArg)
		}
		rd, ok := env.referee.get(roundID)
		if !ok {
			return errorResp(msg, rmc.ResultRefereeRoundGone)
		}
		return success(msg, rd.params)

	case methodRefereeEndRound, methodRefereeEndRoundPartial:
		// (param{u64 roundID, list<MatchmakeRefereePersonalRoundResult>})
		_, sub, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultRefereeInvalidArg)
		}
		roundID, err := sub.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultRefereeInvalidArg)
		}
		if env.Name == "super-mario-bros-35" {
			results := parseRefereePersonalResults(sub)
			env.recordSMB35EndRound(c.PID, roundID, results)
		}
		return closeRound(env, msg, roundID)

	case methodRefereeEndRoundNoReport: // (u64 roundID)
		roundID, err := r.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultRefereeInvalidArg)
		}
		return closeRound(env, msg, roundID)

	case methodRefereeRoundParticipants: // (u64 roundID) -> list<PID>
		roundID, err := r.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultRefereeInvalidArg)
		}
		rd, ok := env.referee.get(roundID)
		if !ok {
			return errorResp(msg, rmc.ResultRefereeRoundGone)
		}
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.List(len(rd.pids))
			for _, pid := range rd.pids {
				w.U64(pid)
			}
			return w.Bytes()
		}())

	case methodRefereeNotSummarizedRound, methodRefereeStatsPrimaries, methodRefereeStatsAll:
		// Nothing is summarised and no stats are kept: an empty list is the
		// honest answer and the one the game moves on from.
		return emptyList(msg)

	case methodRefereeGetRound: // (u64 roundID) -> round record
		return success(msg, zeroStruct())

	case methodRefereeStatsPrimary, methodRefereeCreateStats, methodRefereeGetOrCreateStats:
		return success(msg, zeroStruct())

	case methodRefereeResetStats:
		return success(msg, nil)

	default:
		return notImplemented(env, msg)
	}
}

// startRound registers a round and tells the other participants it began. The
// game also learns by polling GetStartRoundParam, so the push is the fast path
// rather than the only one.
func startRound(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	if _, _, err := r.StructHeader(); err != nil {
		return errorResp(msg, rmc.ResultRefereeInvalidArg)
	}
	if _, err := r.U32(); err != nil { // personalDataCategory
		return errorResp(msg, rmc.ResultRefereeInvalidArg)
	}
	gid, err := r.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultRefereeInvalidArg)
	}
	pids, err := readPIDList(r)
	if err != nil || len(pids) == 0 {
		return errorResp(msg, rmc.ResultRefereeInvalidArg)
	}
	// Every named player must really sit in the claimed gathering.
	g, ok := env.Match.get(gid)
	if !ok {
		return errorResp(msg, rmc.ResultRefereeNotJoined)
	}
	for _, pid := range pids {
		if !g.participants[pid] {
			return errorResp(msg, rmc.ResultRefereeNotJoined)
		}
	}
	var eventID uint32
	if _, err := r.U8(); err == nil { // Eagle reportSummaryMode
		if evID, err := r.U32(); err == nil {
			eventID = evID
		}
	}
	roundID := env.referee.start(round{
		gid:      gid,
		gameMode: g.sess.GameMode,
		eventID:  eventID,
		pids:     pids,
		params:   msg.Body,
	})
	log.Printf("[%s] referee: round %d started gid=%d mode=%d event=%d pids=%d", env.Name, roundID, gid, g.sess.GameMode, eventID, len(pids))
	if env.Name == "tetris-99" && eventID > 0 {
		env.recordT99EventRound(eventID, pids)
	}
	if env.Name == "super-mario-bros-35" {
		env.recordSMB35StartRound(eventID, g.sess.GameMode, pids)
	}

	for _, pid := range pids {
		if pid == c.PID && !env.Eagle {
			continue
		}
		event := notificationEvent{
			SourcePID: c.PID,
			Type:      NotifyRefereeRoundStarted,
			Param1:    uint64(gid),
			Param2:    roundID,
		}
		if env.Eagle {
			// SMB35's referee consumer looks up the round in Param1. This is
			// the Eagle variant, including the host's own notification.
			event.Param1, event.Param2 = roundID, 0
		}
		env.notify(pid, event)
	}

	w := rmc.NewWriter()
	w.U64(roundID)
	return success(msg, w.Bytes())
}

func closeRound(env *Env, msg *rmc.RMCMessage, roundID uint64) []byte {
	var exists bool
	if env.Eagle {
		// SMB35 reports independently for each player: the winner's EndRound
		// follows eliminated players' reports. Keep the shared parameters for
		// later reports, partial reports and retries; start prunes old rounds
		// after roundLifetime.
		_, exists = env.referee.get(roundID)
	} else {
		exists = env.referee.end(roundID)
	}
	if !exists {
		return errorResp(msg, rmc.ResultRefereeRoundGone)
	}
	return success(msg, nil)
}

// zeroStruct is an empty versioned structure — a valid "nothing here" for a
// method whose answer is a structure. An empty BODY is a different thing and
// overruns the client's reader.
func zeroStruct() []byte {
	w := rmc.NewWriter()
	w.StructOf(1, func(*rmc.Writer) {})
	return w.Bytes()
}

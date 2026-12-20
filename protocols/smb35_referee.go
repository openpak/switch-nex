// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"sync"
	"time"

	emit "github.com/openpak/rewards-emit"
	"github.com/openpak/switch-nex/internal/scorestore"
	"github.com/openpak/switch-nex/rmc"
)

const (
	// SMB35CoinRankingEpoch is the Monday 00:00 UTC epoch Super Mario Bros. 35
	// uses to map weekly Coin Ranking season indices to calendar weeks
	// (2020-07-13 00:00:00 UTC, measured in v1.0.2 CSceneRanking at 0x87180).
	SMB35CoinRankingEpoch uint32 = 1594598400

	// SMB35CoinRankingPeriod is one weekly Coin Ranking season (7 days in seconds).
	SMB35CoinRankingPeriod int64 = 604800

	// SMB35CoinRankingCat is the Ranking2 category ID for Standard 35-Player Battle
	// Coin Ranking (0x64 = 100, measured at 0x4f08, 0x5970, 0x874a0).
	SMB35CoinRankingCat uint32 = 100

	// SMB35MaxSingleMatchCoins caps accepted MatchmakeReferee coin reports
	// (matches CSceneRanking's key-3 ceiling 999999 at 0x871ec).
	SMB35MaxSingleMatchCoins uint32 = 999999

	// SMB35GameModeStandard is the NEX GameMode for standard 35-Player Battle.
	SMB35GameModeStandard uint32 = 10000

	// SMB35GameModeSpecialBase is the base NEX GameMode for Special Battles
	// (actual GameMode = 20000 + sp_battle.Id, measured at 0xbce24 / 0xbe78c).
	SMB35GameModeSpecialBase uint32 = 20000
)

// smb35ProcessID scopes round-based Rewards event IDs to this process instance
// so sequential round IDs after a restart never collide with previous runs.
var smb35ProcessID = func() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}()

// SMB35CurrentSeason returns the current weekly Coin Ranking season index for now.
func SMB35CurrentSeason(now time.Time) int32 {
	delta := now.UTC().Unix() - int64(SMB35CoinRankingEpoch)
	if delta <= 0 {
		return 0
	}
	return int32(delta / SMB35CoinRankingPeriod)
}

// SMB35SeasonStart returns the UTC start time of weekly Coin Ranking season s.
func SMB35SeasonStart(season int32) time.Time {
	return time.Unix(int64(SMB35CoinRankingEpoch)+int64(season)*SMB35CoinRankingPeriod, 0).UTC()
}

// BoardRanking2Season returns the scorestore board ID for a season-scoped
// Ranking2 category (e.g. "r2-100-s335").
func BoardRanking2Season(category uint32, season int32) string {
	return fmt.Sprintf("r2-%d-s%d", category, season)
}

// SMB35EventParticipant summarizes one player's Special Battle participation.
type SMB35EventParticipant struct {
	Subject   string    `json:"subject"`
	Rounds    uint32    `json:"rounds"`
	BestCoins uint32    `json:"best_coins,omitempty"`
	BestRank  uint8     `json:"best_rank,omitempty"`
	FirstSeen time.Time `json:"first_seen,omitempty"`
	LastSeen  time.Time `json:"last_seen,omitempty"`
}

type smb35PlayerStat struct {
	Rounds    uint32    `json:"rounds"`
	BestCoins uint32    `json:"best_coins,omitempty"`
	BestRank  uint8     `json:"best_rank,omitempty"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type smb35EventStore struct {
	mu     sync.Mutex
	events map[uint32]map[uint64]smb35PlayerStat
}

type refereePersonalResult struct {
	pid       uint64
	placement uint8
	coins     uint32
}

type smb35RoundRecord struct {
	selfReported bool
	placement    uint8
	coins        uint32
}

// parseRefereePersonalResults parses list<MatchmakeRefereePersonalRoundResult>
// following the NEX 4.6 Eagle DDL (verified against SMB35 v1.0.2 at 0xc74dc):
//
//	struct {
//	    u64     pid
//	    u32     personal_round_result_flag
//	    u32     round_win_loss
//	    s32     rating_value_change
//	    qbuffer buffer
//	    u8      report_summary_mode  (SMB35: placement 1..35)
//	    u32     event_id             (SMB35: coins earned in the round)
//	}
func parseRefereePersonalResults(r *rmc.Reader) []refereePersonalResult {
	n, err := r.ListHeader()
	if err != nil || n == 0 || n > 128 {
		return nil
	}
	out := make([]refereePersonalResult, 0, n)
	for range n {
		_, sub, err := r.Struct()
		if err != nil {
			break
		}
		pid, err := sub.U64()
		if err != nil {
			break
		}
		if _, err := sub.U32(); err != nil { // personal_round_result_flag
			break
		}
		if _, err := sub.U32(); err != nil { // round_win_loss
			break
		}
		if _, err := sub.U32(); err != nil { // rating_value_change (s32)
			break
		}
		if _, err := sub.QBuffer(); err != nil { // buffer
			break
		}
		placement, err := sub.U8()
		if err != nil {
			break
		}
		coins, err := sub.U32()
		if err != nil {
			break
		}
		out = append(out, refereePersonalResult{
			pid:       pid,
			placement: placement,
			coins:     coins,
		})
	}
	return out
}

func smb35IsSpecialBattle(eventID, gameMode uint32) bool {
	if gameMode >= SMB35GameModeSpecialBase {
		return true
	}
	return eventID > 0 && eventID != SMB35CoinRankingCat
}

func (e *Env) smb35Now() time.Time {
	if e.now != nil {
		return e.now().UTC()
	}
	return time.Now().UTC()
}

// smb35SeasonBoard resolves the Ranking2 board ID and season integer for SMB35.
// Standard 35-Player Battle (category 100) uses weekly seasons anchored to
// SMB35CoinRankingEpoch; Special Battles (category != 100) use a flat per-event
// board with season 0.
func (e *Env) smb35SeasonBoard(category uint32, seasonsBack uint8) (board string, season int32, valid bool) {
	if category == SMB35CoinRankingCat {
		cur := SMB35CurrentSeason(e.smb35Now())
		s := cur - int32(seasonsBack)
		if s < 0 {
			return "", 0, false
		}
		return BoardRanking2Season(category, s), s, true
	}
	return BoardRanking2(category), 0, true
}

// recordSMB35StartRound records Special Battle participation at StartRound time
// (mirroring Tetris 99 Maximus Cup tracking).
func (e *Env) recordSMB35StartRound(eventID, gameMode uint32, pids []uint64) {
	if !smb35IsSpecialBattle(eventID, gameMode) || len(pids) == 0 {
		return
	}
	boardID := eventID
	if boardID == 0 && gameMode > SMB35GameModeSpecialBase {
		boardID = gameMode - SMB35GameModeSpecialBase
	}
	if boardID == 0 {
		return
	}
	e.hydrate()
	now := e.smb35Now()
	st := &e.smb35Events
	updated := make(map[uint64]smb35PlayerStat, len(pids))
	st.mu.Lock()
	if st.events == nil {
		st.events = map[uint32]map[uint64]smb35PlayerStat{}
	}
	ev := st.events[boardID]
	if ev == nil {
		ev = map[uint64]smb35PlayerStat{}
		st.events[boardID] = ev
	}
	for _, pid := range pids {
		if pid == 0 {
			continue
		}
		ps := ev[pid]
		if ps.Rounds == 0 {
			ps.FirstSeen = now
		}
		ps.Rounds++
		ps.LastSeen = now
		ev[pid] = ps
		updated[pid] = ps
	}
	st.mu.Unlock()

	for pid, ps := range updated {
		if b, err := json.Marshal(ps); err == nil {
			e.putBlob(nsSMB35EventPlayer, fmt.Sprintf("%d/%x", boardID, pid), b)
		}
		if e.Rewards != nil {
			e.Rewards.Event(emit.Event{
				ID:     fmt.Sprintf("smb35:special:%d:%d", boardID, pid),
				Metric: "smb35_special_battles_played",
				Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", pid)},
				Keys:   []string{fmt.Sprintf("smb35:%d", boardID)},
			})
		}
	}
}

// recordSMB35EndRound ingests MatchmakeReferee::EndRound and
// EndRoundWithPartialReport results for Super Mario Bros. 35, populating the
// weekly/all-time/Special Battle Coin Rankings and emitting verified OpenPak
// Rewards events.
func (e *Env) recordSMB35EndRound(reporterPID, roundID uint64, results []refereePersonalResult) {
	if len(results) == 0 {
		return
	}
	e.hydrate()
	now := e.smb35Now()

	type accepted struct {
		pid         uint64
		placement   uint8
		coins       uint32
		firstReport bool
		emitWin     bool
		emitTop5    bool
		emitCoin1k  bool
	}

	var (
		category    uint32
		isSpecial   bool
		multiPlayer bool
		todo        []accepted
	)

	e.referee.mu.Lock()
	rd, ok := e.referee.rounds[roundID]
	if !ok {
		e.referee.mu.Unlock()
		return
	}
	member := make(map[uint64]bool, len(rd.pids))
	for _, p := range rd.pids {
		member[p] = true
	}
	if rd.smb35 == nil {
		rd.smb35 = map[uint64]smb35RoundRecord{}
	}
	category = rd.eventID
	if category == 0 {
		category = SMB35CoinRankingCat
	}
	isSpecial = smb35IsSpecialBattle(rd.eventID, rd.gameMode)
	multiPlayer = len(rd.pids) >= 2

	for _, res := range results {
		if res.pid == 0 || !member[res.pid] {
			continue
		}
		if res.coins > SMB35MaxSingleMatchCoins {
			continue
		}
		isSelf := res.pid == reporterPID
		prev, seen := rd.smb35[res.pid]
		if seen && prev.selfReported && !isSelf {
			continue
		}
		next := prev
		if !seen {
			next = smb35RoundRecord{
				selfReported: isSelf,
				placement:    res.placement,
				coins:        res.coins,
			}
		} else if isSelf {
			next.selfReported = true
			if res.placement > 0 && res.placement <= 35 {
				next.placement = res.placement
			}
			if res.coins > next.coins {
				next.coins = res.coins
			}
		} else {
			if res.coins > next.coins {
				next.coins = res.coins
			}
			if next.placement == 0 && res.placement > 0 && res.placement <= 35 {
				next.placement = res.placement
			}
		}
		rd.smb35[res.pid] = next

		// Emit Rewards only when a real self-report or initial report confirms
		// the outcome in a multi-player match; deterministic event IDs ensure
		// Rewards never double-counts if a later self-report refines a peer report.
		todo = append(todo, accepted{
			pid:         res.pid,
			placement:   next.placement,
			coins:       next.coins,
			firstReport: !seen,
			emitWin:     next.placement == 1,
			emitTop5:    next.placement >= 1 && next.placement <= 5,
			emitCoin1k:  next.coins >= 1000,
		})
	}
	e.referee.rounds[roundID] = rd
	e.referee.mu.Unlock()

	if len(todo) == 0 {
		return
	}

	season := SMB35CurrentSeason(now)
	roundKey := fmt.Sprintf("%s-%d", smb35ProcessID, roundID)

	for _, item := range todo {
		if item.coins > 0 {
			if category == SMB35CoinRankingCat {
				seasonBoard := BoardRanking2Season(category, season)
				e.submitRanking2Board(seasonBoard, item.pid, item.coins, item.pid, 0)
				// Mirror to the all-time 35-Player Battle board so openpak.org/rankings
				// shows both the weekly boards and an all-time best board.
				e.submitRanking2Board(BoardRanking2(category), item.pid, item.coins, item.pid, 0)
			} else {
				e.submitRanking2Board(BoardRanking2(category), item.pid, item.coins, item.pid, 0)
			}
		}

		if isSpecial && category > 0 {
			e.updateSMB35EventResult(category, item.pid, item.coins, item.placement, now)
		}

		if e.Rewards != nil && multiPlayer {
			player := &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", item.pid)}
			if item.firstReport {
				e.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smb35:match:%s:%d", roundKey, item.pid),
					Metric: "smb35_matches_completed",
					Player: player,
					Keys:   []string{roundKey},
				})
			}
			if item.emitWin {
				e.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smb35:win:%s:%d", roundKey, item.pid),
					Metric: "smb35_wins",
					Player: player,
					Keys:   []string{roundKey},
				})
			}
			if item.emitTop5 {
				e.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smb35:top5:%s:%d", roundKey, item.pid),
					Metric: "smb35_top5_finishes",
					Player: player,
					Keys:   []string{roundKey},
				})
			}
			if item.emitCoin1k {
				e.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smb35:coins1000:%s:%d", roundKey, item.pid),
					Metric: "smb35_coin_haul_1000",
					Player: player,
					Keys:   []string{roundKey},
				})
			}
		}
	}

	log.Printf("[%s] referee: ingested round=%d cat=%d players=%d multi=%v",
		e.Name, roundID, category, len(todo), multiPlayer)
}

func (e *Env) submitRanking2Board(board string, pid uint64, score uint32, uid, misc uint64) {
	if e.Scores != nil && e.Scores.HasCore() {
		keepRanking2BoardScore(e, board, pid, score, uid, misc)
		return
	}
	en := r2Entry{pid: pid, nexUniqueID: uid, misc: misc, score: score}
	if e.r2common.submitBoard(board, en) {
		e.keepR2NamedBoard(board, en)
	}
	keepRanking2BoardScore(e, board, pid, score, uid, misc)
}

func (e *Env) updateSMB35EventResult(boardID uint32, pid uint64, coins uint32, rank uint8, now time.Time) {
	st := &e.smb35Events
	st.mu.Lock()
	if st.events == nil {
		st.events = map[uint32]map[uint64]smb35PlayerStat{}
	}
	ev := st.events[boardID]
	if ev == nil {
		ev = map[uint64]smb35PlayerStat{}
		st.events[boardID] = ev
	}
	ps := ev[pid]
	if ps.FirstSeen.IsZero() {
		ps.FirstSeen = now
	}
	if ps.Rounds == 0 {
		ps.Rounds = 1
	}
	if coins > ps.BestCoins {
		ps.BestCoins = coins
	}
	if rank > 0 && rank <= 35 && (ps.BestRank == 0 || rank < ps.BestRank) {
		ps.BestRank = rank
	}
	ps.LastSeen = now
	ev[pid] = ps
	st.mu.Unlock()
	if b, err := json.Marshal(ps); err == nil {
		e.putBlob(nsSMB35EventPlayer, fmt.Sprintf("%d/%x", boardID, pid), b)
	}
}

// SMB35EventParticipants lists recorded Special Battle participants for boardID.
func (e *Env) SMB35EventParticipants(boardID uint32) []SMB35EventParticipant {
	e.hydrate()
	st := &e.smb35Events
	st.mu.Lock()
	defer st.mu.Unlock()
	ev := st.events[boardID]
	if len(ev) == 0 {
		return []SMB35EventParticipant{}
	}
	out := make([]SMB35EventParticipant, 0, len(ev))
	for pid, ps := range ev {
		out = append(out, SMB35EventParticipant{
			Subject:   fmt.Sprintf("%016x", pid),
			Rounds:    ps.Rounds,
			BestCoins: ps.BestCoins,
			BestRank:  ps.BestRank,
			FirstSeen: ps.FirstSeen,
			LastSeen:  ps.LastSeen,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BestCoins != out[j].BestCoins {
			return out[i].BestCoins > out[j].BestCoins
		}
		if out[i].Rounds != out[j].Rounds {
			return out[i].Rounds > out[j].Rounds
		}
		return out[i].Subject < out[j].Subject
	})
	return out
}

func keepRanking2BoardScore(env *Env, board string, pid uint64, score uint32, uid, misc uint64) {
	if env.Scores == nil {
		return
	}
	ctx, cancel := scoreCtx()
	defer cancel()
	if err := env.Scores.SubmitFull(ctx, env.Name, board, pid, int64(score), scorestore.Desc, false, int64(uid), int64(misc)); err != nil {
		log.Printf("[%s] scores: store %s: %v", env.Name, board, err)
	}
}

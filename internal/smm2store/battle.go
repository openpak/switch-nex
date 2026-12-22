package smm2store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/openpak/switch-nex/protocols"
)

// GetBattleRating returns a player's Multiplayer Versus rating and rank.
// In SMM2 v3.0.3 (0x14e75e4 -> 0x174853c..0x1748588), the first bool returned
// by GetBattleModeRating (0x75) indicates that a disconnect penalty was applied
// for an interrupted Versus match and triggers dialog 0x31 ("Your Versus rating
// has decreased because the connection was interrupted while playing Multiplayer
// Versus"). It must be false after normal completed matches and true only once
// when a stale open Versus session (mode=0) is found and penalized here.
func (s *Store) GetBattleRating(ctx context.Context, pid uint64) (prev, cur protocols.SMM2BattleRating, penaltyApplied bool, err error) {
	def := protocols.SMM2BattleRating{Rating: 0, Rank: 1}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return prev, cur, false, err
	}
	defer tx.Rollback(ctx)
	var rating int32
	var rank int16
	err = tx.QueryRow(ctx, `SELECT battle_rating, battle_rank FROM smm2.users WHERE pid=$1 FOR UPDATE`, int64(pid)).
		Scan(&rating, &rank)
	if errors.Is(err, pgx.ErrNoRows) {
		return def, def, false, nil
	}
	if err != nil {
		return prev, cur, false, err
	}
	prev = protocols.SMM2BattleRating{Rating: uint32(max(rating, 0)), Rank: uint8(max(rank, 1))}
	tag, err := tx.Exec(ctx, `DELETE FROM smm2.battle_sessions WHERE pid=$1 AND mode=0`, int64(pid))
	if err != nil {
		return prev, cur, false, err
	}
	if tag.RowsAffected() == 0 {
		return prev, prev, false, nil
	}
	newRating := max(int32(0), rating-30)
	newRank := int16(protocols.SMM2BattleRankForRating(uint32(newRating)))
	if _, err := tx.Exec(ctx, `UPDATE smm2.users SET
  battle_rating=$2, battle_rank=$3, versus_disconnects=versus_disconnects+1,
  versus_win_streak=0, updated=now() WHERE pid=$1`, int64(pid), newRating, newRank); err != nil {
		return prev, cur, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return prev, cur, false, err
	}
	cur = protocols.SMM2BattleRating{Rating: uint32(newRating), Rank: uint8(newRank)}
	return prev, cur, newRating < rating, nil
}

// StartBattle records an active Multiplayer Versus (isCoop=false) or Co-op (isCoop=true) match.
func (s *Store) StartBattle(ctx context.Context, pid, course uint64, gid uint32, isCoop bool) error {
	if pid == 0 {
		return ErrInvalidResult
	}
	mode := int16(0)
	if isCoop {
		mode = 1
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.battle_sessions(pid, course, gid, mode, started)
SELECT u.pid, $2, $3, $4, now() FROM smm2.users u WHERE u.pid=$1
ON CONFLICT (pid) DO UPDATE SET course=$2, gid=$3, mode=$4, started=now()`,
		int64(pid), int64(course), int64(gid), mode)
	return err
}

// EndBattle computes and persists updated Versus rating, rank, win/loss streaks, and kills.
// Returns (previousRating, newRating, won, err).
func (s *Store) EndBattle(ctx context.Context, pid uint64, in protocols.SMM2BattleEndInput) (prev, cur protocols.SMM2BattleRating, won bool, err error) {
	if pid == 0 {
		return prev, cur, false, ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return prev, cur, false, err
	}
	defer tx.Rollback(ctx)
	var (
		rating, plays, wins, losses, wStreak, lStreak int32
		rank                                          int16
	)
	err = tx.QueryRow(ctx, `SELECT battle_rating, battle_rank, versus_plays, versus_wins, versus_losses,
  versus_win_streak, versus_lose_streak FROM smm2.users WHERE pid=$1 FOR UPDATE`, int64(pid)).
		Scan(&rating, &rank, &plays, &wins, &losses, &wStreak, &lStreak)
	if errors.Is(err, pgx.ErrNoRows) {
		return protocols.SMM2BattleRating{Rating: 0, Rank: 1}, protocols.SMM2BattleRating{Rating: 0, Rank: 1}, false, nil
	}
	if err != nil {
		return prev, cur, false, err
	}
	prev = protocols.SMM2BattleRating{Rating: uint32(max(rating, 0)), Rank: uint8(max(rank, 1))}

	// Determine outcome for pid from battleResults map (SMM2 v3.0.3 enum):
	// 1=win (1st), 0=lose, 3=draw/time-up, 5=disconnect, 6=quit, 7=goal-after-winner.
	res, hasSelf := in.Results[pid]
	if !hasSelf {
		res = protocols.SMM2BattleOutcomeLose
	}
	delta := int32(0)
	disconnectsInc := int32(0)
	switch res {
	case protocols.SMM2BattleOutcomeWin:
		won = true
		delta = 100
		wins++
		wStreak++
		lStreak = 0
	case protocols.SMM2BattleOutcomeDraw, protocols.SMM2BattleOutcomeQuit:
		// Draw or non-participant: preserve rating and streaks.
	case protocols.SMM2BattleOutcomeGoalAfterWin:
		// Reached the flagpole after the winner: reduced loss penalty.
		if rating >= 4000 {
			delta = -15
		} else if rating >= 2000 {
			delta = -10
		} else {
			delta = -5
		}
		losses++
		lStreak++
		wStreak = 0
	case protocols.SMM2BattleOutcomeDisconnect:
		delta = -30
		losses++
		lStreak++
		wStreak = 0
		disconnectsInc = 1
	default: // SMM2BattleOutcomeLose (0) and any other non-win outcome
		// Gentle loss penalty at lower ranks, steeper at higher ranks.
		if rating >= 4000 {
			delta = -45
		} else if rating >= 2000 {
			delta = -30
		} else {
			delta = -15
		}
		losses++
		lStreak++
		wStreak = 0
	}
	newRating := min(int32(protocols.SMM2MaxBattleRating), max(int32(0), rating+delta))
	newRank := int16(protocols.SMM2BattleRankForRating(uint32(newRating)))
	plays++

	_, err = tx.Exec(ctx, `UPDATE smm2.users SET
  battle_rating=$2, battle_rank=$3,
  versus_plays=$4, versus_wins=$5, versus_losses=$6,
  versus_win_streak=$7, versus_lose_streak=$8,
  versus_kills=versus_kills+$9, versus_killed=versus_killed+$10,
  glicko_rate=CASE WHEN $11>0 THEN $11 ELSE glicko_rate END,
  glicko_deviation=CASE WHEN $12>0 THEN $12 ELSE glicko_deviation END,
  glicko_volatility=CASE WHEN $13>0 THEN $13 ELSE glicko_volatility END,
  versus_disconnects=versus_disconnects+$14,
  updated=now()
WHERE pid=$1`,
		int64(pid), newRating, newRank, plays, wins, losses, wStreak, lStreak,
		int32(in.KillCount), int32(in.KilledCount),
		int32(in.GlickoRate), int32(in.GlickoDeviation), int32(in.GlickoVolatility),
		disconnectsInc)
	if err != nil {
		return prev, cur, false, err
	}
	_, _ = tx.Exec(ctx, `DELETE FROM smm2.battle_sessions WHERE pid=$1`, int64(pid))
	if err := tx.Commit(ctx); err != nil {
		return prev, cur, false, err
	}
	cur = protocols.SMM2BattleRating{Rating: uint32(newRating), Rank: uint8(newRank)}
	return prev, cur, won, nil
}

// ForceEndBattle closes an interrupted Versus match and records a disconnect.
func (s *Store) ForceEndBattle(ctx context.Context, pid uint64) error {
	if pid == 0 {
		return ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var rating int32
	err = tx.QueryRow(ctx, `SELECT battle_rating FROM smm2.users WHERE pid=$1 FOR UPDATE`, int64(pid)).Scan(&rating)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	newRating := max(int32(0), rating-30)
	newRank := int16(protocols.SMM2BattleRankForRating(uint32(newRating)))
	if _, err := tx.Exec(ctx, `UPDATE smm2.users SET
  battle_rating=$2, battle_rank=$3, versus_disconnects=versus_disconnects+1,
  versus_win_streak=0, updated=now() WHERE pid=$1`, int64(pid), newRating, newRank); err != nil {
		return err
	}
	_, _ = tx.Exec(ctx, `DELETE FROM smm2.battle_sessions WHERE pid=$1`, int64(pid))
	return tx.Commit(ctx)
}

// EndCoop records a Multiplayer Co-op play/clear WITHOUT modifying Versus rating or rank.
func (s *Store) EndCoop(ctx context.Context, pid, course uint64, cleared bool) error {
	if pid == 0 {
		return ErrInvalidResult
	}
	clearInc := int32(0)
	if cleared {
		clearInc = 1
	}
	_, err := s.pool.Exec(ctx, `UPDATE smm2.users SET
  coop_plays=coop_plays+1, coop_clears=coop_clears+$2, updated=now() WHERE pid=$1`, int64(pid), clearInc)
	if err != nil {
		return err
	}
	_, _ = s.pool.Exec(ctx, `DELETE FROM smm2.battle_sessions WHERE pid=$1`, int64(pid))
	if course != 0 {
		_, _ = s.pool.Exec(ctx, `UPDATE smm2.courses SET coop_plays=coop_plays+1, updated=now() WHERE data_id=$1 AND status=1`, int64(course))
	}
	return nil
}

// RecordMultiplayerCoursePlay increments versus_plays or coop_plays on a course.
func (s *Store) RecordMultiplayerCoursePlay(ctx context.Context, course, player uint64, isCoop, cleared bool) error {
	if course == 0 {
		return nil
	}
	if isCoop {
		_, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET coop_plays=coop_plays+1, updated=now() WHERE data_id=$1 AND status=1`, int64(course))
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET versus_plays=versus_plays+1, updated=now() WHERE data_id=$1 AND status=1`, int64(course))
	return err
}

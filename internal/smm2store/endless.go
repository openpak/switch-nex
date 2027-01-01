package smm2store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openpak/switch-nex/protocols"
)

var endlessInitLives = [4]uint8{5, 5, 15, 30}

const (
	// SMM2 v3.0.3 Endless Challenge client limits (verified @ 0x149558c, 0x172fd20).
	smm2MaxEndlessHistory = 48
	smm2MaxEndlessPoints  = 999999990
)

func decodeEndlessHistory(raw []byte) []protocols.SMM2EndlessPlayEntry {
	if len(raw) == 0 {
		return nil
	}
	var out []protocols.SMM2EndlessPlayEntry
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func encodeEndlessHistory(entries []protocols.SMM2EndlessPlayEntry) ([]byte, error) {
	if len(entries) == 0 {
		return []byte("[]"), nil
	}
	if len(entries) > smm2MaxEndlessHistory {
		entries = entries[len(entries)-smm2MaxEndlessHistory:]
	}
	return json.Marshal(entries)
}

// GetEndlessStatus loads all four difficulty run states and high scores for pid.
func (s *Store) GetEndlessStatus(ctx context.Context, pid uint64) (protocols.SMM2EndlessStatus, error) {
	var st protocols.SMM2EndlessStatus
	now := time.Now().UTC()
	for d := range 4 {
		st.Runs[d] = protocols.SMM2EndlessRun{
			Difficulty: uint8(d),
			Lives:      endlessInitLives[d],
			State:      0,
			Started:    now,
			Updated:    now,
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT difficulty, lives, score, coins, points, active_course, state, played_courses, play_history, started, updated
FROM smm2.endless_runs WHERE pid=$1`, int64(pid))
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			d, lives, coins, state int16
			score, points          int32
			active                 int64
			played                 []int64
			histRaw                []byte
			started, upd           time.Time
		)
		if err := rows.Scan(&d, &lives, &score, &coins, &points, &active, &state, &played, &histRaw, &started, &upd); err != nil {
			return st, err
		}
		if d >= 0 && d < 4 {
			pc := make([]uint64, len(played))
			for i, v := range played {
				pc[i] = uint64(v)
			}
			st.Runs[d] = protocols.SMM2EndlessRun{
				Difficulty:    uint8(d),
				Lives:         uint8(lives),
				Score:         uint32(score),
				Coins:         uint8(coins),
				Points:        uint32(points),
				ActiveCourse:  uint64(active),
				State:         uint8(state),
				PlayedCourses: pc,
				PlayHistory:   decodeEndlessHistory(histRaw),
				Started:       started,
				Updated:       upd,
			}
		}
	}
	if err := rows.Err(); err != nil {
		return st, err
	}
	hrows, err := s.pool.Query(ctx, `SELECT difficulty, high_score FROM smm2.endless_highscores WHERE pid=$1`, int64(pid))
	if err != nil {
		return st, err
	}
	defer hrows.Close()
	for hrows.Next() {
		var d int16
		var hs int32
		if err := hrows.Scan(&d, &hs); err != nil {
			return st, err
		}
		if d >= 0 && d < 4 {
			st.HighScores[d] = uint32(hs)
		}
	}
	return st, hrows.Err()
}

// InitEndless starts a fresh durable Endless run on difficulty 0..3.
func (s *Store) InitEndless(ctx context.Context, pid uint64, difficulty uint8) (protocols.SMM2EndlessRun, error) {
	if difficulty > 3 || pid == 0 {
		return protocols.SMM2EndlessRun{}, ErrInvalidResult
	}
	lives := endlessInitLives[difficulty]
	now := time.Now().UTC()
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.endless_runs(pid, difficulty, lives, score, coins, points, active_course, state, played_courses, play_history, started, updated)
VALUES ($1,$2,$3,0,0,0,0,1,'{}','[]'::jsonb,$4,$4)
ON CONFLICT (pid, difficulty) DO UPDATE SET lives=$3, score=0, coins=0, points=0, active_course=0, state=1, played_courses='{}', play_history='[]'::jsonb, started=$4, updated=$4`,
		int64(pid), int16(difficulty), int16(lives), now)
	return protocols.SMM2EndlessRun{
		Difficulty: difficulty, Lives: lives, State: 1, Started: now, Updated: now,
	}, err
}

// StartEndlessCourse records starting (or retrying) a course in the active Endless run.
// Retrying the same active course without a skip or clear costs one life.
func (s *Store) StartEndlessCourse(ctx context.Context, pid uint64, difficulty uint8, course uint64) (protocols.SMM2EndlessRun, error) {
	if difficulty > 3 || pid == 0 || course == 0 {
		return protocols.SMM2EndlessRun{}, ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	defer tx.Rollback(ctx)
	var (
		lives, coins, state int16
		score, points       int32
		active              int64
		played              []int64
		histRaw             []byte
		started             time.Time
	)
	err = tx.QueryRow(ctx, `SELECT lives, score, coins, points, active_course, state, played_courses, play_history, started
FROM smm2.endless_runs WHERE pid=$1 AND difficulty=$2 FOR UPDATE`, int64(pid), int16(difficulty)).
		Scan(&lives, &score, &coins, &points, &active, &state, &played, &histRaw, &started)
	now := time.Now().UTC()
	if errors.Is(err, pgx.ErrNoRows) || state == 0 || state == 3 {
		lives = int16(endlessInitLives[difficulty])
		score = 0
		coins = 0
		points = 0
		active = 0
		state = 1
		played = nil
		histRaw = []byte("[]")
		started = now
	} else if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	if uint64(active) == course && lives > 1 {
		lives--
	}
	active = int64(course)
	seen := false
	for _, p := range played {
		if uint64(p) == course {
			seen = true
			break
		}
	}
	if !seen {
		played = append(played, int64(course))
		if len(played) > 200 {
			played = played[len(played)-200:]
		}
	}
	if len(histRaw) == 0 {
		histRaw = []byte("[]")
	}
	_, err = tx.Exec(ctx, `INSERT INTO smm2.endless_runs(pid, difficulty, lives, score, coins, points, active_course, state, played_courses, play_history, started, updated)
VALUES ($1,$2,$3,$4,$5,$6,$7,1,$8,$9,$10,$11)
ON CONFLICT (pid, difficulty) DO UPDATE SET lives=$3, score=$4, coins=$5, points=$6, active_course=$7, state=1, played_courses=$8, play_history=$9, started=$10, updated=$11`,
		int64(pid), int16(difficulty), lives, score, coins, points, active, played, histRaw, started, now)
	if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	pc := make([]uint64, len(played))
	for i, v := range played {
		pc[i] = uint64(v)
	}
	return protocols.SMM2EndlessRun{
		Difficulty: difficulty, Lives: uint8(lives), Score: uint32(score),
		Coins: uint8(coins), Points: uint32(points),
		ActiveCourse: course, State: 1, PlayedCourses: pc,
		PlayHistory: decodeEndlessHistory(histRaw), Started: started, Updated: now,
	}, nil
}

// DominateEndlessCourse records clearing the active Endless course, adds earned lives (up to 99),
// increments score, persists carried coins/points and the cleared course trail (up to 48 entries),
// marks the run suspended/resumable (state=2), and updates the durable high score.
func (s *Store) DominateEndlessCourse(ctx context.Context, pid uint64, difficulty uint8, course uint64, livesEarned, coins uint8, points uint32, style, theme uint8) (protocols.SMM2EndlessRun, error) {
	if difficulty > 3 || pid == 0 || course == 0 || livesEarned > 3 {
		return protocols.SMM2EndlessRun{}, ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	defer tx.Rollback(ctx)
	var (
		lives, state int16
		score        int32
		active       int64
		histRaw      []byte
		started      time.Time
	)
	err = tx.QueryRow(ctx, `SELECT lives, score, active_course, state, play_history, started
FROM smm2.endless_runs WHERE pid=$1 AND difficulty=$2 FOR UPDATE`, int64(pid), int16(difficulty)).
		Scan(&lives, &score, &active, &state, &histRaw, &started)
	if errors.Is(err, pgx.ErrNoRows) || state == 0 || state == 3 || uint64(active) != course {
		return protocols.SMM2EndlessRun{}, ErrInvalidResult
	}
	if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	newLives := min(int16(99), lives+int16(livesEarned))
	newScore := score + 1
	newCoins := coins % 100
	newPoints := min(uint32(smm2MaxEndlessPoints), points)
	history := append(decodeEndlessHistory(histRaw), protocols.SMM2EndlessPlayEntry{
		CourseID:    course,
		Status:      0, // cleared (verified in SMM2 v3.0.3 @ 0x1521760)
		CourseIndex: uint32(newScore),
		Style:       style,
		Theme:       theme,
	})
	if len(history) > smm2MaxEndlessHistory {
		history = history[len(history)-smm2MaxEndlessHistory:]
	}
	newHistRaw, err := encodeEndlessHistory(history)
	if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE smm2.endless_runs
SET lives=$3, score=$4, coins=$5, points=$6, active_course=0, state=2, play_history=$7, updated=$8
WHERE pid=$1 AND difficulty=$2`,
		int64(pid), int16(difficulty), newLives, newScore, int16(newCoins), int32(newPoints), newHistRaw, now); err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO smm2.endless_highscores(pid, difficulty, high_score, updated)
VALUES ($1,$2,$3,$4)
ON CONFLICT (pid, difficulty) DO UPDATE SET high_score=GREATEST(smm2.endless_highscores.high_score, $3),
  updated=CASE WHEN $3 > smm2.endless_highscores.high_score THEN $4 ELSE smm2.endless_highscores.updated END`,
		int64(pid), int16(difficulty), newScore, now); err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	return protocols.SMM2EndlessRun{
		Difficulty: difficulty, Lives: uint8(newLives), Score: uint32(newScore),
		Coins: newCoins, Points: newPoints,
		ActiveCourse: 0, State: 2, PlayHistory: history, Started: started, Updated: now,
	}, nil
}

// PassEndlessCourse records skipping the active Endless course.
func (s *Store) PassEndlessCourse(ctx context.Context, pid uint64, difficulty uint8, course uint64) (protocols.SMM2EndlessRun, error) {
	if difficulty > 3 || pid == 0 || course == 0 {
		return protocols.SMM2EndlessRun{}, ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	defer tx.Rollback(ctx)
	var (
		lives, coins, state int16
		score, points       int32
		active              int64
		histRaw             []byte
		started             time.Time
	)
	err = tx.QueryRow(ctx, `SELECT lives, score, coins, points, active_course, state, play_history, started
FROM smm2.endless_runs WHERE pid=$1 AND difficulty=$2 FOR UPDATE`, int64(pid), int16(difficulty)).
		Scan(&lives, &score, &coins, &points, &active, &state, &histRaw, &started)
	if errors.Is(err, pgx.ErrNoRows) || state == 0 || state == 3 || uint64(active) != course {
		return protocols.SMM2EndlessRun{}, ErrInvalidResult
	}
	if err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	now := time.Now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE smm2.endless_runs SET active_course=0, state=2, updated=$3 WHERE pid=$1 AND difficulty=$2`,
		int64(pid), int16(difficulty), now); err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return protocols.SMM2EndlessRun{}, err
	}
	return protocols.SMM2EndlessRun{
		Difficulty: difficulty, Lives: uint8(lives), Score: uint32(score),
		Coins: uint8(coins), Points: uint32(points),
		ActiveCourse: 0, State: 2, PlayHistory: decodeEndlessHistory(histRaw), Started: started, Updated: now,
	}, nil
}

// SuspendEndless preserves the active run in state=2 (suspended/resumable) so the player
// can resume after quitting or disconnecting, clearing active_course so resuming never
// penalizes a life if the same course is dealt again.
func (s *Store) SuspendEndless(ctx context.Context, pid uint64, difficulty uint8) error {
	if difficulty > 3 || pid == 0 {
		return ErrInvalidResult
	}
	_, err := s.pool.Exec(ctx, `UPDATE smm2.endless_runs SET state=2, active_course=0, updated=now() WHERE pid=$1 AND difficulty=$2 AND state IN (1, 2)`,
		int64(pid), int16(difficulty))
	return err
}

// FinishEndless ends the active Endless run (game over / give up) and saves its high score.
func (s *Store) FinishEndless(ctx context.Context, pid uint64, difficulty uint8) error {
	if difficulty > 3 || pid == 0 {
		return ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var score int32
	err = tx.QueryRow(ctx, `SELECT score FROM smm2.endless_runs WHERE pid=$1 AND difficulty=$2`, int64(pid), int16(difficulty)).Scan(&score)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if score > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO smm2.endless_highscores(pid, difficulty, high_score, updated)
VALUES ($1,$2,$3,now())
ON CONFLICT (pid, difficulty) DO UPDATE SET high_score=GREATEST(smm2.endless_highscores.high_score, $3),
  updated=CASE WHEN $3 > smm2.endless_highscores.high_score THEN now() ELSE smm2.endless_highscores.updated END`,
			int64(pid), int16(difficulty), score); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE smm2.endless_runs
SET state=0, active_course=0, lives=$3, score=0, coins=0, points=0, played_courses='{}', play_history='[]'::jsonb, updated=now()
WHERE pid=$1 AND difficulty=$2`, int64(pid), int16(difficulty), int16(endlessInitLives[difficulty])); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// GetEndlessRank returns pid's 1-based global rank on difficulty, or 0 if unranked.
func (s *Store) GetEndlessRank(ctx context.Context, pid uint64, difficulty uint8) (uint32, error) {
	if difficulty > 3 || pid == 0 {
		return 0, ErrInvalidResult
	}
	var rank int64
	err := s.pool.QueryRow(ctx, `WITH me AS (
  SELECT high_score, updated FROM smm2.endless_highscores WHERE pid=$1 AND difficulty=$2 AND high_score>0
)
SELECT COALESCE((SELECT 1 + count(*) FROM smm2.endless_highscores e, me
  WHERE e.difficulty=$2 AND (e.high_score > me.high_score OR (e.high_score = me.high_score AND e.updated < me.updated))), 0)`,
		int64(pid), int16(difficulty)).Scan(&rank)
	return uint32(rank), err
}

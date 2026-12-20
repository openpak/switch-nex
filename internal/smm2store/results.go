package smm2store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/openpak/switch-nex/protocols"
)

// A result describes one finished play session, not a download. The caller
// supplies the authenticated PID and a stable, opaque retry key. Never store
// client tokens or raw request bodies as retry keys.
type Result = protocols.SMM2Result

const resultsSchema = `
CREATE TABLE IF NOT EXISTS smm2.results (
 seq bigserial PRIMARY KEY,
 course bigint NOT NULL REFERENCES smm2.courses(data_id) ON DELETE CASCADE,
 player bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
 event_key bytea NOT NULL,
 attempts bigint NOT NULL CHECK (attempts > 0),
 clear_ms bigint NOT NULL CHECK (clear_ms >= 0),
 UNIQUE (course,player,event_key)
);
CREATE INDEX IF NOT EXISTS smm2_results_speed ON smm2.results(course,clear_ms,seq) WHERE clear_ms>0;
CREATE INDEX IF NOT EXISTS smm2_results_first ON smm2.results(course,seq) WHERE clear_ms>0;
CREATE INDEX IF NOT EXISTS smm2_player_results ON smm2.results(player,course,seq);
CREATE TABLE IF NOT EXISTS smm2.votes (
 course bigint NOT NULL REFERENCES smm2.courses(data_id) ON DELETE CASCADE,
 player bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
 liked boolean NOT NULL,
 PRIMARY KEY (course,player)
);
ALTER TABLE smm2.votes ADD COLUMN IF NOT EXISTS seq bigint GENERATED ALWAYS AS IDENTITY;
CREATE INDEX IF NOT EXISTS smm2_player_votes ON smm2.votes(player,seq);
CREATE TABLE IF NOT EXISTS smm2.fetches (
 course bigint NOT NULL REFERENCES smm2.courses(data_id) ON DELETE CASCADE,
 player bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
 PRIMARY KEY (course,player)
);`

var ErrInvalidResult = protocols.ErrInvalidSMM2Result

// RecordResult serializes publication, deletion and first-clear order per course.
// Retried events never increment totals. Different payloads cannot reuse a key.
func (s *Store) RecordResult(ctx context.Context, r Result) (bool, error) {
	out, err := s.RecordResultDetailed(ctx, r)
	return out.Recorded, err
}

// RecordResultDetailed records a single-course play result, updates course difficulty
// from clear rate, and reports whether this clear earned the first clear or a new world record.
func (s *Store) RecordResultDetailed(ctx context.Context, r Result) (protocols.SMM2ResultOutcome, error) {
	if r.Player == 0 || r.Course == 0 || r.Attempts == 0 || r.Key == [32]byte{} {
		return protocols.SMM2ResultOutcome{}, ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return protocols.SMM2ResultOutcome{}, err
	}
	defer tx.Rollback(ctx)
	id, pid := int64(r.Course), int64(r.Player)
	var owner, curClears, curAttempts int64
	err = tx.QueryRow(ctx, "SELECT owner, clears, attempts FROM smm2.courses WHERE data_id=$1 AND status=1 FOR UPDATE", id).
		Scan(&owner, &curClears, &curAttempts)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && owner == pid) {
		return protocols.SMM2ResultOutcome{}, ErrInvalidResult
	}
	if err != nil {
		return protocols.SMM2ResultOutcome{}, err
	}
	var prevBestMS int64
	if r.ClearMS > 0 {
		_ = tx.QueryRow(ctx, `SELECT COALESCE(min(clear_ms), 0) FROM smm2.results WHERE course=$1 AND clear_ms>0`, id).Scan(&prevBestMS)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO smm2.results(course,player,event_key,attempts,clear_ms)
 VALUES($1,$2,$3,$4,$5) ON CONFLICT (course,player,event_key) DO NOTHING`, id, pid, r.Key[:], int64(r.Attempts), int64(r.ClearMS))
	if err != nil {
		return protocols.SMM2ResultOutcome{}, err
	}
	if tag.RowsAffected() == 0 {
		var same bool
		err = tx.QueryRow(ctx, `SELECT attempts=$4 AND clear_ms=$5 FROM smm2.results WHERE course=$1 AND player=$2 AND event_key=$3`, id, pid, r.Key[:], int64(r.Attempts), int64(r.ClearMS)).Scan(&same)
		if err == nil && !same {
			return protocols.SMM2ResultOutcome{}, ErrInvalidResult
		}
		return protocols.SMM2ResultOutcome{CourseOwner: uint64(owner)}, err
	}
	newAttempts := curAttempts + int64(r.Attempts)
	newClears := curClears
	if r.ClearMS > 0 {
		newClears++
	}
	newDiff := smm2DifficultyForClearRate(newClears, newAttempts)
	tag, err = tx.Exec(ctx, `UPDATE smm2.courses SET plays=plays+1,attempts=attempts+$2,clears=clears+$3::boolean::int,difficulty=$4,updated=clock_timestamp()
 WHERE data_id=$1 AND attempts+$2<=4294967295 AND plays<4294967295 AND clears<4294967295`, id, int64(r.Attempts), r.ClearMS > 0, newDiff)
	if err != nil {
		return protocols.SMM2ResultOutcome{}, err
	}
	if tag.RowsAffected() != 1 {
		return protocols.SMM2ResultOutcome{}, ErrInvalidResult
	}
	if err = tx.Commit(ctx); err != nil {
		return protocols.SMM2ResultOutcome{}, err
	}
	out := protocols.SMM2ResultOutcome{
		Recorded:    true,
		CourseOwner: uint64(owner),
	}
	if r.ClearMS > 0 {
		out.IsFirstClear = prevBestMS == 0
		out.IsWorldRecord = prevBestMS == 0 || int64(r.ClearMS) < prevBestMS
	}
	return out, nil
}

// RecordFetch remembers that a player downloaded a course body so they can
// rate it from the pause menu before PostPlayResult arrives. Downloading a
// body never increments plays or appears in played history.
func (s *Store) RecordFetch(ctx context.Context, course, player uint64) error {
	if course == 0 || player == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.fetches(course,player)
 SELECT c.data_id,u.pid FROM smm2.courses c, smm2.users u
 WHERE c.data_id=$1 AND c.status=1 AND c.owner<>$2 AND u.pid=$2
 ON CONFLICT DO NOTHING`, int64(course), int64(player))
	return err
}

// Vote accepts a single like or boo per player who has played or downloaded
// the course (pause-menu voting arrives before PostPlayResult).
// Keep boos private. Only likes contribute to the public star count.
func (s *Store) Vote(ctx context.Context, course, player uint64, liked bool) (bool, error) {
	if player == 0 || course == 0 {
		return false, ErrInvalidResult
	}
	var eligible, added bool
	err := s.pool.QueryRow(ctx, `WITH eligible AS (
 SELECT data_id FROM smm2.courses WHERE data_id=$1 AND status=1 AND owner<>$2
 AND (EXISTS(SELECT 1 FROM smm2.results WHERE course=$1 AND player=$2)
   OR EXISTS(SELECT 1 FROM smm2.fetches WHERE course=$1 AND player=$2)) FOR UPDATE
 ), added AS (
 INSERT INTO smm2.votes(course,player,liked) SELECT data_id,$2,$3 FROM eligible
 ON CONFLICT DO NOTHING RETURNING course,liked
 ), bump AS (
 UPDATE smm2.courses SET
  stars=stars + CASE WHEN added.liked THEN 1 ELSE 0 END,
  boos=boos + CASE WHEN added.liked THEN 0 ELSE 1 END,
  updated=clock_timestamp()
 FROM added WHERE data_id=added.course
 ) SELECT EXISTS(SELECT FROM eligible), EXISTS(SELECT FROM added)`, int64(course), int64(player), liked).Scan(&eligible, &added)
	if err == nil && !eligible {
		return false, ErrInvalidResult
	}
	return added, err
}

// PlayerCourseStates returns per-course play and vote flags for one caller.
func (s *Store) PlayerCourseStates(ctx context.Context, player uint64, courseIDs []uint64) (map[uint64]protocols.SMM2PlayerCourseState, error) {
	out := map[uint64]protocols.SMM2PlayerCourseState{}
	if player == 0 || len(courseIDs) == 0 {
		return out, nil
	}
	arr := make([]int64, len(courseIDs))
	for i, id := range courseIDs {
		arr[i] = int64(id)
	}
	rows, err := s.pool.Query(ctx, `SELECT c.id,
 EXISTS(SELECT 1 FROM smm2.results r WHERE r.course=c.id AND r.player=$1),
 EXISTS(SELECT 1 FROM smm2.results r WHERE r.course=c.id AND r.player=$1 AND r.clear_ms>0),
 v.liked IS NOT NULL,
 COALESCE(v.liked, false)
 FROM (SELECT DISTINCT id FROM unnest($2::bigint[]) AS t(id)) c
 LEFT JOIN smm2.votes v ON v.course=c.id AND v.player=$1`, int64(player), arr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id int64
			st protocols.SMM2PlayerCourseState
		)
		if err := rows.Scan(&id, &st.Played, &st.Cleared, &st.Voted, &st.Liked); err != nil {
			return nil, err
		}
		out[uint64(id)] = st
	}
	return out, rows.Err()
}

type Records struct {
	First, Fastest uint64
	TimeMS         uint32
}

// Records resolves equal times in commit order. Erasure removes attribution
// and promotes the next qualifying run without rewriting historical totals.
func (s *Store) Records(ctx context.Context, course uint64) (Records, error) {
	var first, best, ms int64
	err := s.pool.QueryRow(ctx, `SELECT f.player,b.player,b.clear_ms FROM smm2.courses c
 JOIN LATERAL (SELECT player FROM smm2.results WHERE course=c.data_id AND clear_ms>0 ORDER BY seq LIMIT 1) f ON true
 JOIN LATERAL (SELECT player,clear_ms FROM smm2.results WHERE course=c.data_id AND clear_ms>0 ORDER BY clear_ms,seq LIMIT 1) b ON true
 WHERE c.data_id=$1 AND c.status=1`, int64(course)).Scan(&first, &best, &ms)
	if errors.Is(err, pgx.ErrNoRows) {
		return Records{}, nil
	}
	return Records{uint64(first), uint64(best), uint32(ms)}, err
}

// History selects winners globally before filtering by player. A later faster
// clear must remove the previous record holder from the best-time list.
func (s *Store) History(ctx context.Context, kind protocols.SMM2History, pid uint64, offset, limit int) ([]protocols.SMM2Course, error) {
	var source string
	switch kind {
	case protocols.SMM2Liked:
		source = `SELECT course,player,seq FROM smm2.votes WHERE liked AND player=$1`
	case protocols.SMM2Played:
		source = `SELECT course,player,max(seq) AS seq FROM smm2.results WHERE player=$1 GROUP BY course,player`
	case protocols.SMM2FirstClear:
		source = `SELECT DISTINCT ON (course) course,player,seq FROM smm2.results WHERE clear_ms>0 ORDER BY course,seq`
	case protocols.SMM2BestTime:
		source = `SELECT DISTINCT ON (course) course,player,seq FROM smm2.results WHERE clear_ms>0 ORDER BY course,clear_ms,seq`
	default:
		return nil, ErrInvalidResult
	}
	rows, err := s.pool.Query(ctx, `SELECT `+courseCols+` FROM smm2.courses c JOIN (`+source+`) h ON h.course=c.data_id
 WHERE c.status=1 AND h.player=$1 ORDER BY h.seq DESC,c.data_id DESC LIMIT $2 OFFSET $3`, int64(pid), min(max(limit, 0), 100), max(0, offset))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2Course
	for rows.Next() {
		c, err := scanCourse(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

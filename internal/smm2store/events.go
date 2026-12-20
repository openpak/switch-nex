package smm2store

import (
	"context"
	"errors"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/openpak/switch-nex/protocols"
)

// UpsertEventCourse creates or updates a Ninji Speedrun / Event Course record.
func (s *Store) UpsertEventCourse(ctx context.Context, ec protocols.SMM2EventCourse) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.event_courses
(data_id, name, description, style, theme, clear_condition, clear_magnitude,
 body_size, one_screen_size, entire_size, medal_gold_ms, medal_silver_ms, medal_bronze_ms,
 start_time, end_time, active)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)
ON CONFLICT (data_id) DO UPDATE SET
  name=$2, description=$3, style=$4, theme=$5, clear_condition=$6, clear_magnitude=$7,
  body_size=$8, one_screen_size=$9, entire_size=$10,
  medal_gold_ms=$11, medal_silver_ms=$12, medal_bronze_ms=$13,
  start_time=$14, end_time=$15, active=$16`,
		int64(ec.DataID), ec.Name, ec.Description, int16(ec.Style), int16(ec.Theme),
		int64(ec.ClearCondition), int32(ec.ClearMagnitude), int64(ec.BodySize),
		int64(ec.OneScreenSize), int64(ec.EntireSize),
		int32(ec.MedalGoldMS), int32(ec.MedalSilverMS), int32(ec.MedalBronzeMS),
		ec.StartTime, ec.EndTime, ec.Active)
	return err
}

// ListEventCourses returns event courses (filtered by ids if non-empty) enriched with pid's personal best and ghost.
func (s *Store) ListEventCourses(ctx context.Context, pid uint64, ids []uint64) ([]protocols.SMM2EventCourse, error) {
	q := `SELECT e.data_id, e.name, e.description, e.style, e.theme, e.clear_condition, e.clear_magnitude,
  e.body_size, e.one_screen_size, e.entire_size, e.medal_gold_ms, e.medal_silver_ms, e.medal_bronze_ms,
  e.start_time, e.end_time, e.active,
  (SELECT count(*) FROM smm2.event_results er WHERE er.course=e.data_id),
  (SELECT count(*) FROM smm2.event_results er WHERE er.course=e.data_id AND er.cleared),
  COALESCE(me.best_ms, 0), COALESCE(me.ghost_id, ''), COALESCE(me.ghost_size, 0)
FROM smm2.event_courses e
LEFT JOIN smm2.event_results me ON me.course=e.data_id AND me.player=$1`
	var args []any
	args = append(args, int64(pid))
	if len(ids) > 0 {
		arr := make([]int64, len(ids))
		for i, id := range ids {
			arr[i] = int64(id)
		}
		q += ` WHERE e.data_id = ANY($2)`
		args = append(args, arr)
	}
	q += ` ORDER BY e.start_time DESC, e.data_id DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2EventCourse
	for rows.Next() {
		var (
			ec                                                protocols.SMM2EventCourse
			id, cc, bsz, osz, esz, plays, clears, gsz         int64
			sty, th                                           int16
			mag, mg, ms, mb, pbest                            int32
		)
		if err := rows.Scan(&id, &ec.Name, &ec.Description, &sty, &th, &cc, &mag,
			&bsz, &osz, &esz, &mg, &ms, &mb, &ec.StartTime, &ec.EndTime, &ec.Active,
			&plays, &clears, &pbest, &ec.PersonalGhost, &gsz); err != nil {
			return nil, err
		}
		ec.DataID = uint64(id)
		ec.Style, ec.Theme = uint8(sty), uint8(th)
		ec.ClearCondition, ec.ClearMagnitude = uint32(cc), uint16(mag)
		ec.BodySize, ec.OneScreenSize, ec.EntireSize = uint32(bsz), uint32(osz), uint32(esz)
		ec.MedalGoldMS, ec.MedalSilverMS, ec.MedalBronzeMS = uint32(mg), uint32(ms), uint32(mb)
		ec.Plays, ec.Clears, ec.PersonalBestMS, ec.GhostSize = uint32(plays), uint32(clears), uint32(pbest), uint32(gsz)
		out = append(out, ec)
	}
	return out, rows.Err()
}

// RecordEventResult stores a player's best Ninji Speedrun time and ghost replay.
func (s *Store) RecordEventResult(ctx context.Context, pid, course uint64, clearMS uint32, ghostID string, ghostSize uint32) (bool, error) {
	if pid == 0 || course == 0 || clearMS == 0 {
		return false, ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var prev int32
	err = tx.QueryRow(ctx, `SELECT best_ms FROM smm2.event_results WHERE course=$1 AND player=$2 FOR UPDATE`,
		int64(course), int64(pid)).Scan(&prev)
	isNew := errors.Is(err, pgx.ErrNoRows)
	if err != nil && !isNew {
		return false, err
	}
	if isNew {
		t, err := tx.Exec(ctx, `INSERT INTO smm2.event_results(course, player, best_ms, ghost_id, ghost_size, cleared, updated)
SELECT e.data_id, u.pid, $3, $4, $5, true, now() FROM smm2.event_courses e, smm2.users u WHERE e.data_id=$1 AND u.pid=$2`,
			int64(course), int64(pid), int32(clearMS), ghostID, int64(ghostSize))
		if err != nil {
			return false, err
		}
		if t.RowsAffected() == 0 {
			return false, ErrInvalidResult
		}
	} else if int32(clearMS) < prev {
		_, err = tx.Exec(ctx, `UPDATE smm2.event_results SET best_ms=$3,
  ghost_id=CASE WHEN $4<>'' THEN $4 ELSE ghost_id END,
  ghost_size=CASE WHEN $5>0 THEN $5 ELSE ghost_size END,
  updated=now() WHERE course=$1 AND player=$2`,
			int64(course), int64(pid), int32(clearMS), ghostID, int64(ghostSize))
		if err != nil {
			return false, err
		}
	}
	return isNew, tx.Commit(ctx)
}

// GetEventStamps returns the number of distinct event courses pid has cleared.
func (s *Store) GetEventStamps(ctx context.Context, pid uint64) (uint32, error) {
	var n int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM smm2.event_results WHERE player=$1 AND cleared`, int64(pid)).Scan(&n)
	return uint32(n), err
}

// MarkEventRead updates last_event_read (when course==0) or marks an event result read.
func (s *Store) MarkEventRead(ctx context.Context, pid, course uint64) error {
	if course == 0 {
		_, err := s.pool.Exec(ctx, `UPDATE smm2.users SET last_event_read=now() WHERE pid=$1`, int64(pid))
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE smm2.event_results SET result_read=true WHERE course=$1 AND player=$2`, int64(course), int64(pid))
	return err
}

// GetEventHistogram builds a 20-bin clear time histogram and percentile medal times.
func (s *Store) GetEventHistogram(ctx context.Context, course uint64) (protocols.SMM2EventHistogram, error) {
	var h protocols.SMM2EventHistogram
	h.Course = course
	var mg, ms, mb int32
	err := s.pool.QueryRow(ctx, `SELECT medal_gold_ms, medal_silver_ms, medal_bronze_ms FROM smm2.event_courses WHERE data_id=$1`,
		int64(course)).Scan(&mg, &ms, &mb)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, ErrInvalidResult
	}
	if err != nil {
		return h, err
	}
	h.MedalGoldMS, h.MedalSilverMS, h.MedalBronzeMS = uint32(mg), uint32(ms), uint32(mb)
	rows, err := s.pool.Query(ctx, `SELECT best_ms FROM smm2.event_results WHERE course=$1 AND cleared ORDER BY best_ms ASC`, int64(course))
	if err != nil {
		return h, err
	}
	defer rows.Close()
	var times []uint32
	for rows.Next() {
		var t int32
		if err := rows.Scan(&t); err != nil {
			return h, err
		}
		if t > 0 {
			times = append(times, uint32(t))
		}
	}
	if err := rows.Err(); err != nil {
		return h, err
	}
	h.TotalPlayers = uint32(len(times))
	h.Bins = make([]uint32, 20)
	if len(times) == 0 {
		h.StartMS, h.EndMS, h.StepMS = 0, 60000, 3000
		return h, nil
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	minT, maxT := times[0], times[len(times)-1]
	if maxT <= minT {
		maxT = minT + 20000
	}
	step := max(uint32(1000), (maxT-minT+19)/20)
	h.StartMS = minT
	h.StepMS = step
	h.EndMS = minT + step*20
	for _, t := range times {
		idx := int((t - minT) / step)
		if idx >= len(h.Bins) {
			idx = len(h.Bins) - 1
		}
		h.Bins[idx]++
	}
	// Update medal thresholds from percentiles when >= 10 players have cleared.
	if len(times) >= 10 {
		h.MedalGoldMS = times[len(times)/10]
		h.MedalSilverMS = times[(len(times)*3)/10]
		h.MedalBronzeMS = times[len(times)/2]
	}
	return h, nil
}

// GetEventGhosts returns ghost replays closest to approxMS, optionally restricted to onlyPIDs (friends).
func (s *Store) GetEventGhosts(ctx context.Context, course uint64, approxMS uint32, limit int, onlyPIDs []uint64) ([]protocols.SMM2EventGhost, error) {
	lim := min(max(limit, 1), 100)
	var (
		rows pgx.Rows
		err  error
	)
	if len(onlyPIDs) > 0 {
		arr := make([]int64, len(onlyPIDs))
		for i, p := range onlyPIDs {
			arr[i] = int64(p)
		}
		rows, err = s.pool.Query(ctx, `SELECT player, best_ms, ghost_id, ghost_size FROM smm2.event_results
WHERE course=$1 AND cleared AND ghost_id<>'' AND player = ANY($2)
ORDER BY best_ms ASC LIMIT $3`, int64(course), arr, lim)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT player, best_ms, ghost_id, ghost_size FROM smm2.event_results
WHERE course=$1 AND cleared AND ghost_id<>''
ORDER BY abs(best_ms - $2) ASC, best_ms ASC LIMIT $3`, int64(course), int32(approxMS), lim)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2EventGhost
	for rows.Next() {
		var p, sz int64
		var ms int32
		var gid string
		if err := rows.Scan(&p, &ms, &gid, &sz); err != nil {
			return nil, err
		}
		out = append(out, protocols.SMM2EventGhost{Player: uint64(p), TimeMS: uint32(ms), GhostID: gid, Size: uint32(sz)})
	}
	return out, rows.Err()
}

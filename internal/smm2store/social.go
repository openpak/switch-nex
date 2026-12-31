package smm2store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/openpak/switch-nex/protocols"
)

// Ensure *Store satisfies protocols.SMM2FullBackend at compile time.
var _ protocols.SMM2FullBackend = (*Store)(nil)

// GetUserStats computes live stats for a batch of makers (used by GetUsers 48 and rankings 50-58).
func (s *Store) GetUserStats(ctx context.Context, pids []uint64) (map[uint64]protocols.SMM2UserStats, error) {
	out := make(map[uint64]protocols.SMM2UserStats, len(pids))
	if len(pids) == 0 {
		return out, nil
	}
	arr := make([]int64, len(pids))
	for i, p := range pids {
		arr[i] = int64(p)
	}
	rows, err := s.pool.Query(ctx, `
SELECT u.pid, u.updated, u.is_official,
  u.battle_rating, u.battle_rank, u.versus_plays, u.versus_wins, u.versus_losses,
  u.versus_win_streak, u.versus_lose_streak, u.versus_disconnects, u.versus_kills, u.versus_killed,
  u.coop_plays, u.coop_clears,
  COALESCE((SELECT count(DISTINCT course) FROM smm2.results r WHERE r.player=u.pid), 0),
  COALESCE((SELECT sum(attempts) FROM smm2.results r WHERE r.player=u.pid), 0),
  COALESCE((SELECT count(DISTINCT course) FROM smm2.results r WHERE r.player=u.pid AND r.clear_ms>0), 0),
  COALESCE((SELECT sum(CASE WHEN clear_ms>0 THEN GREATEST(attempts-1,0) ELSE attempts END) FROM smm2.results r WHERE r.player=u.pid), 0),
  COALESCE((SELECT sum(stars) FROM smm2.courses c WHERE c.owner=u.pid AND c.status=1), 0),
  COALESCE((SELECT count(*) FROM smm2.votes v JOIN smm2.courses c ON c.data_id=v.course WHERE c.owner=u.pid AND c.status=1 AND v.liked AND v.created >= now() - interval '7 days'), 0),
  COALESCE((SELECT count(*) FROM smm2.courses c WHERE c.owner=u.pid AND c.status=1), 0),
  COALESCE((SELECT max(c.created) FROM smm2.courses c WHERE c.owner=u.pid AND c.status=1), u.created),
  COALESCE((SELECT count(*) FROM (SELECT DISTINCT ON (course) player FROM smm2.results WHERE clear_ms>0 ORDER BY course, seq) fc WHERE fc.player=u.pid), 0),
  COALESCE((SELECT count(*) FROM (SELECT DISTINCT ON (course) player FROM smm2.results WHERE clear_ms>0 ORDER BY course, clear_ms, seq) wr WHERE wr.player=u.pid), 0),
  COALESCE((SELECT wm.id FROM smm2.world_maps wm WHERE wm.owner=u.pid), ''),
  COALESCE((SELECT count(*) FROM smm2.world_progress wp WHERE wp.player=u.pid AND wp.cleared), 0),
  COALESCE((SELECT high_score FROM smm2.endless_highscores e WHERE e.pid=u.pid AND e.difficulty=0), 0),
  COALESCE((SELECT high_score FROM smm2.endless_highscores e WHERE e.pid=u.pid AND e.difficulty=1), 0),
  COALESCE((SELECT high_score FROM smm2.endless_highscores e WHERE e.pid=u.pid AND e.difficulty=2), 0),
  COALESCE((SELECT high_score FROM smm2.endless_highscores e WHERE e.pid=u.pid AND e.difficulty=3), 0)
FROM smm2.users u
WHERE u.pid = ANY($1)`, arr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			pid, plays, attempts, clears, deaths, likes, weeklyLikes, uploaded, fc, wr, swClears int64
			eh0, eh1, eh2, eh3                                                                   int64
			bRating, vPlays, vWins, vLosses, vWStreak, vLStreak, vDisc, vKills, vKilled          int64
			cPlays, cClears                                                                      int64
			bRank                                                                                int16
			lastActive, lastUpload                                                               time.Time
			isOfficial                                                                           bool
			swID                                                                                 string
		)
		if err := rows.Scan(
			&pid, &lastActive, &isOfficial,
			&bRating, &bRank, &vPlays, &vWins, &vLosses,
			&vWStreak, &vLStreak, &vDisc, &vKills, &vKilled,
			&cPlays, &cClears,
			&plays, &attempts, &clears, &deaths,
			&likes, &weeklyLikes, &uploaded, &lastUpload,
			&fc, &wr, &swID, &swClears,
			&eh0, &eh1, &eh2, &eh3,
		); err != nil {
			return nil, err
		}
		// Maker Points come strictly from Likes received on published courses
		// (never from playing other makers' courses via First Clears / World Records,
		// and never from unliked uploads).
		mp := uint32(likes * 100)
		wmp := uint32(weeklyLikes * 100)
		var badges []protocols.SMM2Badge
		if mp >= 5000 {
			badges = append(badges, protocols.SMM2Badge{Type: 0, Rank: 4})
		} else if mp >= 1000 {
			badges = append(badges, protocols.SMM2Badge{Type: 0, Rank: 5})
		} else if mp >= 100 {
			badges = append(badges, protocols.SMM2Badge{Type: 0, Rank: 6})
		}
		if clears >= 100 {
			badges = append(badges, protocols.SMM2Badge{Type: 6, Rank: 4})
		} else if clears >= 25 {
			badges = append(badges, protocols.SMM2Badge{Type: 6, Rank: 5})
		} else if clears >= 5 {
			badges = append(badges, protocols.SMM2Badge{Type: 6, Rank: 6})
		}
		if wr >= 10 {
			badges = append(badges, protocols.SMM2Badge{Type: 8, Rank: 4})
		} else if wr >= 1 {
			badges = append(badges, protocols.SMM2Badge{Type: 8, Rank: 6})
		}
		out[uint64(pid)] = protocols.SMM2UserStats{
			Plays:                  uint32(plays),
			Attempts:               uint32(attempts),
			Clears:                 uint32(clears),
			Deaths:                 uint32(deaths),
			LikesReceived:          uint32(likes),
			MakerPoints:            mp,
			WeeklyMakerPoints:      wmp,
			EndlessHighScores:      [4]uint32{uint32(eh0), uint32(eh1), uint32(eh2), uint32(eh3)},
			BattleRating:           uint32(bRating),
			BattleRank:             uint8(max(bRank, 1)),
			VersusPlays:            uint32(vPlays),
			VersusWins:             uint32(vWins),
			VersusLosses:           uint32(vLosses),
			VersusWinStreak:        uint32(vWStreak),
			VersusLoseStreak:       uint32(vLStreak),
			VersusDisconnects:      uint32(vDisc),
			VersusKills:            uint32(vKills),
			VersusKilled:           uint32(vKilled),
			CoopPlays:              uint32(cPlays),
			CoopClears:             uint32(cClears),
			FirstClears:            uint32(fc),
			WorldRecords:           uint32(wr),
			UploadedCourses:        uint32(uploaded),
			LastUploaded:           lastUpload,
			LastActive:             lastActive,
			IsOfficial:             isOfficial,
			SuperWorldID:           swID,
			UniqueSuperWorldClears: uint32(swClears),
			Badges:                 badges,
		}
	}
	return out, rows.Err()
}

// UpdateUserPrefs saves a maker's comments_enabled and tags_enabled settings from SyncUserProfile.
func (s *Store) UpdateUserPrefs(ctx context.Context, pid uint64, commentsEnabled, tagsEnabled bool) error {
	_, err := s.pool.Exec(ctx, `UPDATE smm2.users SET comments_enabled=$2, tags_enabled=$3, updated=now() WHERE pid=$1`,
		int64(pid), commentsEnabled, tagsEnabled)
	return err
}

// GetMiiClothes returns all persisted Mii outfit entries for pid.
func (s *Store) GetMiiClothes(ctx context.Context, pid uint64) ([]protocols.SMM2MiiClothes, error) {
	rows, err := s.pool.Query(ctx, `SELECT category, item_id, is_new FROM smm2.clothes WHERE pid=$1 ORDER BY category, item_id`, int64(pid))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2MiiClothes
	for rows.Next() {
		var cat, it int32
		var isNew bool
		if err := rows.Scan(&cat, &it, &isNew); err != nil {
			return nil, err
		}
		out = append(out, protocols.SMM2MiiClothes{Category: uint16(cat), ItemID: uint16(it), IsNew: isNew})
	}
	return out, rows.Err()
}

// UpdateMiiClothes upserts unlocked Mii outfits for pid.
func (s *Store) UpdateMiiClothes(ctx context.Context, pid uint64, items []protocols.SMM2MiiClothes) error {
	if len(items) == 0 {
		return nil
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, it := range items {
		if _, err := tx.Exec(ctx, `INSERT INTO smm2.clothes(pid, item_id, category, is_new)
VALUES ($1,$2,$3,$4) ON CONFLICT (pid, item_id, category) DO UPDATE SET is_new=$4`,
			int64(pid), int32(it.ItemID), int32(it.Category), it.IsNew); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// ListFollowees returns PIDs followed by follower, paginated, plus reachedEnd.
func (s *Store) ListFollowees(ctx context.Context, follower uint64, offset, limit int) ([]uint64, bool, error) {
	lim := min(max(limit, 1), 100)
	rows, err := s.pool.Query(ctx, `SELECT f.maker FROM smm2.follows f
JOIN smm2.users u ON u.pid=f.maker
WHERE f.follower=$1 ORDER BY u.updated DESC, f.maker ASC LIMIT $2 OFFSET $3`,
		int64(follower), lim+1, max(offset, 0))
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var p int64
		if err := rows.Scan(&p); err != nil {
			return nil, true, err
		}
		out = append(out, uint64(p))
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	reachedEnd := len(out) <= lim
	if len(out) > lim {
		out = out[:lim]
	}
	return out, reachedEnd, nil
}

// ListOfficialUsers returns makers flagged as official.
func (s *Store) ListOfficialUsers(ctx context.Context, offset, limit int) ([]uint64, bool, error) {
	lim := min(max(limit, 1), 100)
	rows, err := s.pool.Query(ctx, `SELECT pid FROM smm2.users WHERE is_official ORDER BY created ASC LIMIT $1 OFFSET $2`,
		lim+1, max(offset, 0))
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var p int64
		if err := rows.Scan(&p); err != nil {
			return nil, true, err
		}
		out = append(out, uint64(p))
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	reachedEnd := len(out) <= lim
	if len(out) > lim {
		out = out[:lim]
	}
	return out, reachedEnd, nil
}

// ListCourseUsers lists players who played, cleared, or liked a published course.
func (s *Store) ListCourseUsers(ctx context.Context, course uint64, kind string, limit int) ([]uint64, error) {
	lim := min(max(limit, 1), 200)
	var q string
	switch kind {
	case "played":
		q = `SELECT player FROM (SELECT player, max(seq) AS s FROM smm2.results WHERE course=$1 GROUP BY player) t ORDER BY s DESC LIMIT $2`
	case "cleared":
		q = `SELECT player FROM (SELECT player, min(seq) AS s FROM smm2.results WHERE course=$1 AND clear_ms>0 GROUP BY player) t ORDER BY s ASC LIMIT $2`
	case "liked":
		q = `SELECT player FROM smm2.votes WHERE course=$1 AND liked ORDER BY seq DESC LIMIT $2`
	default:
		return nil, ErrInvalidResult
	}
	rows, err := s.pool.Query(ctx, q, int64(course), lim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var p int64
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, uint64(p))
	}
	return out, rows.Err()
}

// RankUsers queries the SMM2 user leaderboards (methods 50, 51, 52, 57, 58).
// board: "maker_points" | "weekly_maker_points" | "endless" | "battle" | "clears" | "first_clears" | "world_records"
func (s *Store) RankUsers(ctx context.Context, board string, difficulty uint8, rejectRegions []uint8, offset, limit int) ([]protocols.SMM2UserRankEntry, bool, error) {
	lim := min(max(limit, 1), 100)
	off := max(offset, 0)
	rej := make([]int16, len(rejectRegions))
	for i, r := range rejectRegions {
		rej[i] = int16(r)
	}
	var q string
	var args []any
	switch board {
	case "maker_points":
		q = `WITH scored AS (
  SELECT u.pid,
    COALESCE((SELECT sum(stars) FROM smm2.courses c WHERE c.owner=u.pid AND c.status=1), 0) * 100 AS score
  FROM smm2.users u
  WHERE NOT (u.region = ANY($1))
), ranked AS (
  SELECT pid, RANK() OVER (ORDER BY score DESC) AS rnk
  FROM scored
  WHERE score > 0
)
SELECT pid, rnk FROM ranked
ORDER BY rnk ASC, pid ASC
LIMIT $2 OFFSET $3`
		args = []any{rej, lim + 1, off}
	case "weekly_maker_points":
		q = `WITH scored AS (
  SELECT u.pid,
    COALESCE((SELECT count(*) FROM smm2.votes v JOIN smm2.courses c ON c.data_id=v.course
              WHERE c.owner=u.pid AND c.status=1 AND v.liked AND v.created >= now() - interval '7 days'), 0) * 100 AS score
  FROM smm2.users u
  WHERE NOT (u.region = ANY($1))
), ranked AS (
  SELECT pid, RANK() OVER (ORDER BY score DESC) AS rnk
  FROM scored
  WHERE score > 0
)
SELECT pid, rnk FROM ranked
ORDER BY rnk ASC, pid ASC
LIMIT $2 OFFSET $3`
		args = []any{rej, lim + 1, off}
	case "endless":
		q = `WITH ranked AS (
  SELECT e.pid, RANK() OVER (ORDER BY e.high_score DESC) AS rnk, e.updated
  FROM smm2.endless_highscores e
  JOIN smm2.users u ON u.pid=e.pid
  WHERE e.difficulty=$1 AND e.high_score>0 AND NOT (u.region = ANY($2))
)
SELECT pid, rnk FROM ranked
ORDER BY rnk ASC, updated ASC, pid ASC
LIMIT $3 OFFSET $4`
		args = []any{int16(difficulty), rej, lim + 1, off}
	case "battle":
		q = `WITH ranked AS (
  SELECT u.pid, RANK() OVER (ORDER BY u.battle_rating DESC) AS rnk, u.versus_wins
  FROM smm2.users u
  WHERE u.versus_plays>0 AND NOT (u.region = ANY($1))
)
SELECT pid, rnk FROM ranked
ORDER BY rnk ASC, versus_wins DESC, pid ASC
LIMIT $2 OFFSET $3`
		args = []any{rej, lim + 1, off}
	case "clears":
		q = `WITH scored AS (
  SELECT u.pid,
    COALESCE((SELECT count(DISTINCT course) FROM smm2.results r WHERE r.player=u.pid AND r.clear_ms>0),0) AS score
  FROM smm2.users u
  WHERE NOT (u.region = ANY($1))
), ranked AS (
  SELECT pid, RANK() OVER (ORDER BY score DESC) AS rnk
  FROM scored
  WHERE score > 0
)
SELECT pid, rnk FROM ranked
ORDER BY rnk ASC, pid ASC
LIMIT $2 OFFSET $3`
		args = []any{rej, lim + 1, off}
	case "first_clears":
		q = `WITH scored AS (
  SELECT u.pid,
    COALESCE((SELECT count(*) FROM (SELECT DISTINCT ON (course) player FROM smm2.results WHERE clear_ms>0 ORDER BY course, seq) fc WHERE fc.player=u.pid),0) AS score
  FROM smm2.users u
  WHERE NOT (u.region = ANY($1))
), ranked AS (
  SELECT pid, RANK() OVER (ORDER BY score DESC) AS rnk
  FROM scored
  WHERE score > 0
)
SELECT pid, rnk FROM ranked
ORDER BY rnk ASC, pid ASC
LIMIT $2 OFFSET $3`
		args = []any{rej, lim + 1, off}
	case "world_records":
		q = `WITH scored AS (
  SELECT u.pid,
    COALESCE((SELECT count(*) FROM (SELECT DISTINCT ON (course) player FROM smm2.results WHERE clear_ms>0 ORDER BY course, clear_ms, seq) wr WHERE wr.player=u.pid),0) AS score
  FROM smm2.users u
  WHERE NOT (u.region = ANY($1))
), ranked AS (
  SELECT pid, RANK() OVER (ORDER BY score DESC) AS rnk
  FROM scored
  WHERE score > 0
)
SELECT pid, rnk FROM ranked
ORDER BY rnk ASC, pid ASC
LIMIT $2 OFFSET $3`
		args = []any{rej, lim + 1, off}
	default:
		return nil, true, ErrInvalidResult
	}
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	var out []protocols.SMM2UserRankEntry
	for rows.Next() {
		var (
			p   int64
			rnk int64
		)
		if err := rows.Scan(&p, &rnk); err != nil {
			return nil, true, err
		}
		out = append(out, protocols.SMM2UserRankEntry{PID: uint64(p), Rank: uint32(rnk)})
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	reachedEnd := len(out) <= lim
	if len(out) > lim {
		out = out[:lim]
	}
	return out, reachedEnd, nil
}

// UpdateCourseTags updates tag1 and tag2 on a published course when called by the owner
// or by another player when the owner has tags_enabled=true.
func (s *Store) UpdateCourseTags(ctx context.Context, caller, dataID uint64, tag1, tag2 uint8) (bool, error) {
	if caller == 0 || dataID == 0 || tag1 > 15 || tag2 > 15 {
		return false, ErrInvalidResult
	}
	t, err := s.pool.Exec(ctx, `UPDATE smm2.courses c SET tag1=$3, tag2=$4, updated=now()
FROM smm2.users u
WHERE c.data_id=$1 AND c.status=1 AND u.pid=c.owner AND (c.owner=$2 OR u.tags_enabled)`,
		int64(dataID), int64(caller), int16(tag1), int16(tag2))
	return t.RowsAffected() > 0, err
}

// RecordDeath saves a single death marker on a published course.
func (s *Store) RecordDeath(ctx context.Context, d protocols.SMM2DeathPosition) error {
	if d.Course == 0 {
		return nil
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.deaths(course, player, x, y, is_subworld)
SELECT c.data_id, c.owner, $2, $3, $4 FROM smm2.courses c WHERE c.data_id=$1 AND c.status=1`,
		int64(d.Course), int32(d.X), int32(d.Y), d.IsSubworld)
	return err
}

// GetDeaths returns the newest death markers on a published course.
func (s *Store) GetDeaths(ctx context.Context, course uint64, limit int) ([]protocols.SMM2DeathPosition, error) {
	lim := min(max(limit, 1), 200)
	rows, err := s.pool.Query(ctx, `SELECT d.course, d.x, d.y, d.is_subworld
FROM smm2.deaths d JOIN smm2.courses c ON c.data_id=d.course
WHERE d.course=$1 AND c.status=1 ORDER BY d.seq DESC LIMIT $2`, int64(course), lim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2DeathPosition
	for rows.Next() {
		var cid int64
		var x, y int32
		var sub bool
		if err := rows.Scan(&cid, &x, &y, &sub); err != nil {
			return nil, err
		}
		out = append(out, protocols.SMM2DeathPosition{Course: uint64(cid), X: uint16(x), Y: uint16(y), IsSubworld: sub})
	}
	return out, rows.Err()
}

// AddNotification inserts a Course World notification for recipient.
func (s *Store) AddNotification(ctx context.Context, n protocols.SMM2Notification) error {
	if n.Recipient == 0 || n.Recipient == n.Actor {
		return nil
	}
	id := n.ID
	if id == "" {
		var b [8]byte
		_, _ = rand.Read(b[:])
		id = hex.EncodeToString(b[:])
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.notifications(id, recipient, actor, course, kind, message)
SELECT $1, u.pid, $3, $4, $5, $6 FROM smm2.users u WHERE u.pid=$2 ON CONFLICT DO NOTHING`,
		id, int64(n.Recipient), int64(n.Actor), int64(n.Course), int16(n.Kind), n.Message)
	return err
}

// HasUnreadNotifications reports whether pid has unacknowledged notifications, news, or active event courses.
func (s *Store) HasUnreadNotifications(ctx context.Context, pid uint64) (hasNotif, hasNews, hasEvent bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT
  EXISTS(
    SELECT 1 FROM smm2.notifications n
    JOIN smm2.users u ON u.pid=n.recipient
    WHERE n.recipient=$1 AND NOT n.is_read AND n.kind NOT IN (4, 5) AND n.created > u.last_notif_read
      AND (n.course=0 OR EXISTS(SELECT 1 FROM smm2.courses c WHERE c.data_id=n.course AND c.status=1))
  ),
  false,
  EXISTS(SELECT 1 FROM smm2.event_courses e, smm2.users u WHERE u.pid=$1 AND e.active AND e.end_time > now() AND e.start_time > u.last_event_read)`,
		int64(pid)).Scan(&hasNotif, &hasNews, &hasEvent)
	return hasNotif, hasNews, hasEvent, err
}

// AckNewNotifications advances last_notif_read so GetNewNotification (0x7D) clears
// after ReadNewNotification (0x7E) without flipping individual notification is_read badges.
func (s *Store) AckNewNotifications(ctx context.Context, pid uint64, _ uint32) error {
	_, err := s.pool.Exec(ctx, `UPDATE smm2.users SET last_notif_read = GREATEST(
  now(),
  COALESCE((SELECT max(created) FROM smm2.notifications WHERE recipient=$1 AND kind NOT IN (4, 5)), to_timestamp(0))
) WHERE pid=$1`, int64(pid))
	return err
}

// ListNotifications returns the newest Course World notifications for pid.
func (s *Store) ListNotifications(ctx context.Context, pid uint64, limit int) ([]protocols.SMM2Notification, error) {
	lim := min(max(limit, 1), 100)
	rows, err := s.pool.Query(ctx, `SELECT id, recipient, actor, course, kind, message, is_read, created
FROM smm2.notifications WHERE recipient=$1 AND kind NOT IN (4, 5) ORDER BY created DESC LIMIT $2`, int64(pid), lim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2Notification
	for rows.Next() {
		var n protocols.SMM2Notification
		var rec, act, crs int64
		var k int16
		if err := rows.Scan(&n.ID, &rec, &act, &crs, &k, &n.Message, &n.IsRead, &n.Created); err != nil {
			return nil, err
		}
		n.Recipient, n.Actor, n.Course, n.Kind = uint64(rec), uint64(act), uint64(crs), uint8(k)
		out = append(out, n)
	}
	return out, rows.Err()
}

// MarkNotificationsRead marks either specific tab watermarks (ids plus older items in the same tab)
// or all notifications for pid as read.
func (s *Store) MarkNotificationsRead(ctx context.Context, pid uint64, ids []string) error {
	if len(ids) == 0 {
		_, err := s.pool.Exec(ctx, `UPDATE smm2.notifications SET is_read=true WHERE recipient=$1 AND NOT is_read`, int64(pid))
		if err == nil {
			_, _ = s.pool.Exec(ctx, `UPDATE smm2.users SET last_notif_read=GREATEST(last_notif_read, now()) WHERE pid=$1`, int64(pid))
		}
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE smm2.notifications n SET is_read=true
WHERE n.recipient=$1 AND NOT n.is_read AND n.kind<>5 AND (
  n.id = ANY($2)
  OR (n.course<>0 AND n.created <= COALESCE((SELECT max(created) FROM smm2.notifications WHERE recipient=$1 AND course<>0 AND id = ANY($2)), to_timestamp(0)))
  OR (n.course=0 AND n.created <= COALESCE((SELECT max(created) FROM smm2.notifications WHERE recipient=$1 AND course=0 AND id = ANY($2)), to_timestamp(0)))
)`, int64(pid), ids)
	if err == nil {
		_, _ = s.pool.Exec(ctx, `UPDATE smm2.users SET last_notif_read=GREATEST(last_notif_read, now()) WHERE pid=$1`, int64(pid))
	}
	return err
}

// ListNgCourseNotifications returns moderation/takedown notifications for pid.
func (s *Store) ListNgCourseNotifications(ctx context.Context, pid uint64) ([]protocols.SMM2Notification, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, recipient, actor, course, kind, message, is_read, created
FROM smm2.notifications WHERE recipient=$1 AND kind=5 ORDER BY created DESC LIMIT 50`, int64(pid))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2Notification
	for rows.Next() {
		var n protocols.SMM2Notification
		var rec, act, crs int64
		var k int16
		if err := rows.Scan(&n.ID, &rec, &act, &crs, &k, &n.Message, &n.IsRead, &n.Created); err != nil {
			return nil, err
		}
		n.Recipient, n.Actor, n.Course, n.Kind = uint64(rec), uint64(act), uint64(crs), uint8(k)
		out = append(out, n)
	}
	return out, rows.Err()
}

// CreateReport persists an in-game report (methods 139-142).
func (s *Store) CreateReport(ctx context.Context, rep protocols.SMM2Report) error {
	if rep.Reporter == 0 || rep.TargetID == "" {
		return ErrInvalidResult
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.reports(reporter, target_kind, target_id, reason, detail)
SELECT u.pid, $2, $3, $4, $5 FROM smm2.users u WHERE u.pid=$1`,
		int64(rep.Reporter), int16(rep.TargetKind), rep.TargetID, int16(rep.Reason), rep.Detail)
	return err
}

package smm2store

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openpak/switch-nex/protocols"
)

// schema is created on start. PIDs and data ids are stored as bigint; both stay
// far below 2^63.
const schema = `
CREATE SCHEMA IF NOT EXISTS smm2;
CREATE SEQUENCE IF NOT EXISTS smm2.course_ids START 1000000;
CREATE TABLE IF NOT EXISTS smm2.users (
  pid bigint PRIMARY KEY,
  name text NOT NULL,
  clothes integer[] NOT NULL DEFAULT '{0,0,0,0}',
  mii bytea,
  region smallint NOT NULL DEFAULT 0,
  country text NOT NULL DEFAULT '',
  device text NOT NULL DEFAULT '',
  created timestamptz NOT NULL DEFAULT now(),
  updated timestamptz NOT NULL DEFAULT now(),
  code text NOT NULL DEFAULT ''
);
ALTER TABLE smm2.users ADD COLUMN IF NOT EXISTS code text NOT NULL DEFAULT '';
CREATE INDEX IF NOT EXISTS smm2_users_code ON smm2.users (code);
CREATE TABLE IF NOT EXISTS smm2.follows (
 follower bigint REFERENCES smm2.users(pid) ON DELETE CASCADE,
 maker bigint REFERENCES smm2.users(pid) ON DELETE CASCADE,
 PRIMARY KEY(follower,maker), CHECK(follower<>maker)
);
CREATE INDEX IF NOT EXISTS follows_maker ON smm2.follows(maker);
CREATE TABLE IF NOT EXISTS smm2.courses (
  data_id bigint PRIMARY KEY DEFAULT nextval('smm2.course_ids'),
  owner bigint NOT NULL,
  name text NOT NULL DEFAULT '',
  description text NOT NULL DEFAULT '',
  style smallint NOT NULL DEFAULT 0,
  theme smallint NOT NULL DEFAULT 0,
  difficulty smallint NOT NULL DEFAULT 0,
  tag1 smallint NOT NULL DEFAULT 0,
  tag2 smallint NOT NULL DEFAULT 0,
  clear_condition bigint NOT NULL DEFAULT 0,
  clear_magnitude integer NOT NULL DEFAULT 0,
  status smallint NOT NULL DEFAULT 0,
  created timestamptz NOT NULL DEFAULT now(),
  updated timestamptz NOT NULL DEFAULT now(),
  plays bigint NOT NULL DEFAULT 0,
  clears bigint NOT NULL DEFAULT 0,
  attempts bigint NOT NULL DEFAULT 0,
  stars bigint NOT NULL DEFAULT 0,
  body_size bigint NOT NULL DEFAULT 0,
  raw bytea
);
CREATE INDEX IF NOT EXISTS smm2_courses_owner ON smm2.courses (owner, status);
CREATE INDEX IF NOT EXISTS smm2_courses_updated ON smm2.courses (status, updated DESC);
CREATE TABLE IF NOT EXISTS smm2.relations (
  data_id bigint NOT NULL,
  typ smallint NOT NULL,
  size bigint NOT NULL DEFAULT 0,
  created timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (data_id, typ)
);`

// Store implements protocols.SMM2Backend over Postgres.
type Store struct{ pool *pgxpool.Pool }

// Open connects and creates the schema.
func Open(ctx context.Context, dsn string) (*Store, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, schema+resultsSchema+commentsSchema+fullSchema); err != nil {
		pool.Close()
		return nil, err
	}
	s := &Store{pool: pool}
	if err := s.backfillUploadTimes(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if err := s.repairCorruptedCommentPrefs(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if err := s.normalizeUserRegions(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return s, nil
}

// normalizeUserRegions is a one-time idempotent startup migration that moves
// legacy RegionLanguageType (0..15) values previously stored in smm2.users.region
// into smm2.users.language and replaces smm2.users.region with SMM2's 4-region
// code (0=Asia, 1=Americas, 2=Europe, 3=Other) derived from country + language.
func (s *Store) normalizeUserRegions(ctx context.Context) error {
	const migrationID = "20261223_normalize_smm2_user_regions"
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `INSERT INTO smm2.schema_migrations (id) VALUES ($1) ON CONFLICT DO NOTHING`, migrationID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		rows, err := tx.Query(ctx, `SELECT pid, region, country FROM smm2.users`)
		if err != nil {
			return err
		}
		type row struct {
			pid     int64
			lang    int16
			country string
		}
		var todo []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.pid, &r.lang, &r.country); err != nil {
				rows.Close()
				return err
			}
			todo = append(todo, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, r := range todo {
			reg := protocols.SMM2RegionFromProfile(r.country, uint8(r.lang))
			if _, err := tx.Exec(ctx, `UPDATE smm2.users SET language=$2, region=$3 WHERE pid=$1`, r.pid, r.lang, int16(reg)); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

// repairCorruptedCommentPrefs is a one-time idempotent startup migration that
// restores comments_enabled and tags_enabled to true for accounts that were
// locked out while SyncUserProfileResult hardcoded false/false (openpak/prds#697).
// Recorded in smm2.schema_migrations so intentional future toggles are preserved.
func (s *Store) repairCorruptedCommentPrefs(ctx context.Context) error {
	const migrationID = "20261221_reset_sync_user_profile_prefs"
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `INSERT INTO smm2.schema_migrations (id) VALUES ($1) ON CONFLICT DO NOTHING`, migrationID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		if _, err := tx.Exec(ctx, `UPDATE smm2.users SET comments_enabled=true, tags_enabled=true WHERE NOT comments_enabled OR NOT tags_enabled`); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// backfillUploadTimes recovers real clear-check times from stored raw
// PreparePostCourseParam payloads for courses uploaded before the +0x74 offset
// fix (which previously stored 0 or the hardcoded 5 at +0x68).
func (s *Store) backfillUploadTimes(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `SELECT data_id, raw, upload_time_ms FROM smm2.courses
WHERE raw IS NOT NULL AND octet_length(raw) > 0 AND upload_time_ms IN (0, 5)`)
	if err != nil {
		return err
	}
	type fix struct {
		id int64
		ut int32
	}
	var fixes []fix
	for rows.Next() {
		var (
			id  int64
			raw []byte
			cur int32
		)
		if err := rows.Scan(&id, &raw, &cur); err != nil {
			rows.Close()
			return err
		}
		ut, ok := protocols.ParseSMM2PreparePostCourseRaw(raw)
		if ok && ut <= math.MaxInt32 && int32(ut) != cur {
			fixes = append(fixes, fix{id: id, ut: int32(ut)})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, f := range fixes {
		if _, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET upload_time_ms=$2 WHERE data_id=$1`, f.id, f.ut); err != nil {
			return err
		}
	}
	return nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// TouchUser records activity without replacing a profile or creating a maker
// before the player has completed registration.
func (s *Store) TouchUser(ctx context.Context, pid uint64) error {
	_, err := s.pool.Exec(ctx, "UPDATE smm2.users SET updated=now() WHERE pid=$1", int64(pid))
	return err
}

func (s *Store) PutUser(ctx context.Context, pid uint64, u *protocols.SMM2UserRecord) error {
	cl := []int32{int32(u.Clothes[0]), int32(u.Clothes[1]), int32(u.Clothes[2]), int32(u.Clothes[3])}
	commOn := u.CommentsEnabled == nil || *u.CommentsEnabled
	tagsOn := u.TagsEnabled == nil || *u.TagsEnabled
	_, err := s.pool.Exec(ctx, `INSERT INTO smm2.users (pid, name, clothes, mii, region, language, country, device, code, comments_enabled, tags_enabled)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (pid) DO UPDATE SET name=$2, clothes=$3, mii=$4, region=$5, language=$6, country=$7,
  device=CASE WHEN $8 = '' THEN smm2.users.device ELSE $8 END, code=$9,
  comments_enabled=CASE WHEN $12 THEN $10 ELSE smm2.users.comments_enabled END,
  tags_enabled=CASE WHEN $13 THEN $11 ELSE smm2.users.tags_enabled END,
  updated=now()`,
		int64(pid), u.Name, cl, u.Mii, int16(u.Region), int16(u.Language), u.Country, u.Device, protocols.SMM2MakerCode(pid),
		commOn, tagsOn, u.CommentsEnabled != nil, u.TagsEnabled != nil)
	return err
}

func (s *Store) GetUser(ctx context.Context, pid uint64) (*protocols.SMM2UserRecord, bool, error) {
	var (
		u              protocols.SMM2UserRecord
		cl             []int32
		rg, lg         int16
		commOn, tagsOn bool
	)
	err := s.pool.QueryRow(ctx, `SELECT name, clothes, mii, region, language, country, device, comments_enabled, tags_enabled FROM smm2.users WHERE pid=$1`,
		int64(pid)).Scan(&u.Name, &cl, &u.Mii, &rg, &lg, &u.Country, &u.Device, &commOn, &tagsOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for i := 0; i < 4 && i < len(cl); i++ {
		u.Clothes[i] = uint16(cl[i])
	}
	u.Region = uint8(rg)
	u.Language = uint8(lg)
	u.CommentsEnabled = &commOn
	u.TagsEnabled = &tagsOn
	return &u, true, nil
}

func (s *Store) NewCourse(ctx context.Context, c protocols.SMM2Course) (uint64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO smm2.courses
(owner, name, description, style, theme, tag1, tag2, clear_condition, clear_magnitude, upload_time_ms, unk1, unk2, meta_blob, raw)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING data_id`,
		int64(c.Owner), c.Name, c.Description, int16(c.Style), int16(c.Theme), int16(c.Tag1), int16(c.Tag2),
		int64(c.ClearCondition), int32(c.ClearMagnitude), int32(c.UploadTimeMS), int16(c.Unk1), int32(c.Unk2), c.MetaBlob, c.Raw).Scan(&id)
	return uint64(id), err
}

func (s *Store) UpdateCourse(ctx context.Context, c protocols.SMM2Course) (bool, error) {
	t, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET name=$3, description=$4, style=$5, theme=$6,
tag1=CASE WHEN $7>0 THEN $7 ELSE tag1 END, tag2=CASE WHEN $8>0 THEN $8 ELSE tag2 END,
clear_condition=$9, clear_magnitude=$10,
upload_time_ms=CASE WHEN $11>0 THEN $11 ELSE upload_time_ms END,
unk1=CASE WHEN $12>0 THEN $12 ELSE unk1 END, unk2=CASE WHEN $13>0 THEN $13 ELSE unk2 END,
meta_blob=CASE WHEN $14 IS NOT NULL AND octet_length($14)>0 THEN $14 ELSE meta_blob END,
updated=now() WHERE data_id=$1 AND owner=$2 AND status<>2`,
		int64(c.DataID), int64(c.Owner), c.Name, c.Description, int16(c.Style), int16(c.Theme),
		int16(c.Tag1), int16(c.Tag2), int64(c.ClearCondition), int32(c.ClearMagnitude),
		int32(c.UploadTimeMS), int16(c.Unk1), int32(c.Unk2), c.MetaBlob)
	return t.RowsAffected() > 0, err
}

func (s *Store) CompleteCourse(ctx context.Context, owner, dataID uint64, bodySize uint32) (bool, error) {
	t, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET status=1, body_size=$3, updated=now()
WHERE data_id=$1 AND owner=$2 AND status IN (0,1)`, int64(dataID), int64(owner), int64(bodySize))
	return t.RowsAffected() > 0, err
}

func (s *Store) SetRelation(ctx context.Context, owner, dataID uint64, typ uint8, size uint32) (bool, error) {
	t, err := s.pool.Exec(ctx, `INSERT INTO smm2.relations (data_id, typ, size)
SELECT data_id, $3, $4 FROM smm2.courses WHERE data_id=$1 AND owner=$2 AND status<>2
ON CONFLICT (data_id, typ) DO UPDATE SET size=$4`, int64(dataID), int64(owner), int16(typ), int64(size))
	if err == nil && t.RowsAffected() > 0 {
		s.pool.Exec(ctx, `UPDATE smm2.courses SET updated=now() WHERE data_id=$1`, int64(dataID))
	}
	return t.RowsAffected() > 0, err
}

func (s *Store) LatestPending(ctx context.Context, owner uint64) (uint64, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `SELECT data_id FROM smm2.courses WHERE owner=$1 AND status=0
ORDER BY data_id DESC LIMIT 1`, int64(owner)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return uint64(id), err
}

func (s *Store) DeleteCourse(ctx context.Context, owner, dataID uint64) (bool, error) {
	t, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET status=2, updated=now()
WHERE data_id=$1 AND owner=$2 AND status<>2`, int64(dataID), int64(owner))
	return t.RowsAffected() > 0, err
}

const courseCols = `c.data_id, c.owner, c.name, c.description, c.style, c.theme, c.difficulty, c.tag1, c.tag2,
c.clear_condition, c.clear_magnitude, c.upload_time_ms, c.unk1, c.unk2, c.meta_blob,
c.status, c.created, c.updated, c.plays, c.clears, c.attempts, c.stars, c.boos, c.versus_plays, c.coop_plays,
c.body_size, COALESCE((SELECT jsonb_object_agg(r.typ::text, r.size) FROM smm2.relations r WHERE r.data_id=c.data_id), '{}'::jsonb),
COALESCE((SELECT player FROM smm2.results WHERE course=c.data_id AND clear_ms>0 ORDER BY seq LIMIT 1),0),
COALESCE((SELECT player FROM smm2.results WHERE course=c.data_id AND clear_ms>0 ORDER BY clear_ms,seq LIMIT 1),0),
COALESCE((SELECT min(clear_ms) FROM smm2.results WHERE course=c.data_id AND clear_ms>0),0),
(SELECT count(*) FROM smm2.comments cm WHERE cm.course=c.data_id AND cm.status=1),
(SELECT count(*) FROM smm2.votes v WHERE v.course=c.data_id AND v.liked AND v.created >= now() - interval '7 days'),
(SELECT count(*) FROM smm2.results r WHERE r.course=c.data_id AND r.created >= now() - interval '7 days')`

func scanCourse(row pgx.Row) (protocols.SMM2Course, error) {
	var (
		c                                                                                    protocols.SMM2Course
		id, owner, cc, pl, cl, at, st, boos, vpl, cpl, bs, first, best, comments, wlik, wpl int64
		sty, th, di, t1, t2, status, mag, utms, u1, u2                                       int32
		created, updated                                                                     time.Time
		rel                                                                                  map[string]int64
	)
	err := row.Scan(&id, &owner, &c.Name, &c.Description, &sty, &th, &di, &t1, &t2, &cc, &mag,
		&utms, &u1, &u2, &c.MetaBlob, &status,
		&created, &updated, &pl, &cl, &at, &st, &boos, &vpl, &cpl, &bs, &rel,
		&first, &best, &c.RecordMS, &comments, &wlik, &wpl)
	if err != nil {
		return c, err
	}
	c.FirstClear, c.Fastest = uint64(first), uint64(best)
	c.DataID, c.Owner = uint64(id), uint64(owner)
	c.Style, c.Theme, c.Difficulty, c.Tag1, c.Tag2 = uint8(sty), uint8(th), uint8(di), uint8(t1), uint8(t2)
	c.ClearCondition, c.ClearMagnitude, c.UploadTimeMS = uint32(cc), uint16(mag), uint32(utms)
	c.Unk1, c.Unk2, c.Status = uint8(u1), uint16(u2), int(status)
	c.Created, c.Updated = created, updated
	c.Plays, c.Clears, c.Attempts, c.Stars, c.Boos = uint32(pl), uint32(cl), uint32(at), uint32(st), uint32(boos)
	c.VersusPlays, c.CoopPlays = uint32(vpl), uint32(cpl)
	c.WeeklyLikes, c.WeeklyPlays = uint32(wlik), uint32(wpl)
	c.Comments, c.BodySize = uint32(comments), uint32(bs)
	c.Rel = map[uint8]uint32{}
	for k, v := range rel {
		var n uint8
		for _, ch := range k {
			n = n*10 + uint8(ch-'0')
		}
		c.Rel[n] = uint32(v)
	}
	return c, nil
}

func (s *Store) GetCourses(ctx context.Context, ids []uint64) (map[uint64]protocols.SMM2Course, error) {
	out := map[uint64]protocols.SMM2Course{}
	if len(ids) == 0 {
		return out, nil
	}
	arr := make([]int64, len(ids))
	for i, id := range ids {
		arr[i] = int64(id)
	}
	rows, err := s.pool.Query(ctx, `SELECT `+courseCols+` FROM smm2.courses c WHERE c.data_id = ANY($1)`, arr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanCourse(rows)
		if err != nil {
			return nil, err
		}
		out[c.DataID] = c
	}
	return out, rows.Err()
}

// Search lists complete courses; the second result is the total matching.
func (s *Store) Search(ctx context.Context, q protocols.SMM2Query) ([]protocols.SMM2Course, int, error) {
	where := []string{"c.status = 1"}
	args := []any{}
	add := func(cond string, v any) {
		args = append(args, v)
		where = append(where, strings.ReplaceAll(cond, "?", "$"+itoa(len(args))))
	}
	if q.EndlessDifficulty != nil {
		add("c.difficulty = ?", int16(*q.EndlessDifficulty))
		where = append(where, "c.body_size > 0")
	}
	if q.Difficulty != nil {
		add("c.difficulty = ?", int16(*q.Difficulty))
	}
	if q.Style != nil {
		add("c.style = ?", int16(*q.Style))
	}
	if q.Theme != nil {
		add("c.theme = ?", int16(*q.Theme))
	}
	if len(q.Tags) > 0 {
		var tags []int16
		for _, tg := range q.Tags {
			if tg > 0 && tg <= 15 {
				tags = append(tags, int16(tg))
			}
		}
		if len(tags) > 0 {
			add("(c.tag1 = ANY(?) OR c.tag2 = ANY(?))", tags)
		}
	}
	if len(q.RejectRegions) > 0 {
		rej := make([]int16, len(q.RejectRegions))
		for i, r := range q.RejectRegions {
			rej[i] = int16(r)
		}
		add("NOT EXISTS(SELECT 1 FROM smm2.users u WHERE u.pid=c.owner AND u.region = ANY(?))", rej)
	}
	if q.FollowerOf != 0 {
		add("EXISTS(SELECT 1 FROM smm2.follows f WHERE f.follower = ? AND f.maker = c.owner)", int64(q.FollowerOf))
	}
	if q.ExcludeOwner != 0 {
		add("c.owner <> ?", int64(q.ExcludeOwner))
	}
	if len(q.ExcludeCourses) > 0 {
		ex := make([]int64, len(q.ExcludeCourses))
		for i, id := range q.ExcludeCourses {
			ex[i] = int64(id)
		}
		add("NOT (c.data_id = ANY(?))", ex)
	}
	if q.RequireBody {
		where = append(where, "c.body_size > 0")
	}
	if len(q.Owners) > 0 {
		o := make([]int64, len(q.Owners))
		for i, p := range q.Owners {
			o[i] = int64(p)
		}
		add("c.owner = ANY(?)", o)
	}
	if t := strings.TrimSpace(q.Text); t != "" {
		add("(c.name ILIKE ? OR c.description ILIKE ?)", "%"+escapeLike(t)+"%")
	}
	if !q.Since.IsZero() {
		add("c.updated >= ?", q.Since)
	}
	w := strings.Join(where, " AND ")
	order := "c.created DESC, c.data_id DESC"
	if q.EndlessDifficulty != nil || q.Random {
		order = "random()"
	}
	switch q.Sort {
	case "stars", "popular":
		order = "(c.stars * 2 - c.boos) DESC, c.stars DESC, c.created DESC, c.data_id DESC"
	case "hot":
		order = "(SELECT count(*) FROM smm2.votes v WHERE v.course=c.data_id AND v.liked AND v.created >= now() - interval '7 days') DESC, c.stars DESC, c.created DESC"
	case "plays":
		order = "c.plays DESC, c.created DESC, c.data_id DESC"
	case "clear_rate_asc":
		order = "(CASE WHEN c.attempts>0 THEN c.clears::float8/c.attempts::float8 ELSE 1.0 END) ASC, c.created DESC"
	case "clear_rate_desc":
		order = "(CASE WHEN c.attempts>0 THEN c.clears::float8/c.attempts::float8 ELSE 0.0 END) DESC, c.created DESC"
	case "updated":
		order = "c.updated ASC, c.data_id ASC"
	}
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM smm2.courses c WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	args = append(args, limit, max(q.Offset, 0))
	rows, err := s.pool.Query(ctx, `SELECT `+courseCols+` FROM smm2.courses c WHERE `+w+
		` ORDER BY `+order+` LIMIT $`+itoa(len(args)-1)+` OFFSET $`+itoa(len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []protocols.SMM2Course
	for rows.Next() {
		c, err := scanCourse(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, c)
	}
	return out, total, rows.Err()
}

func (s *Store) CountByOwner(ctx context.Context, owner uint64) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM smm2.courses WHERE owner=$1 AND status IN (0,1)`, int64(owner)).Scan(&n)
	return n, err
}

// Makers lists registered makers with their totals.
func (s *Store) Makers(ctx context.Context, limit, offset int) ([]protocols.SMM2Maker, int, error) {
	var total int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM smm2.users`).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.pool.Query(ctx, makerSQL+` ORDER BY u.created DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []protocols.SMM2Maker
	for rows.Next() {
		m, err := scanMaker(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, m)
	}
	return out, total, rows.Err()
}

// Maker is one maker by PID.
func (s *Store) Maker(ctx context.Context, pid uint64) (protocols.SMM2Maker, bool, error) {
	m, err := scanMaker(s.pool.QueryRow(ctx, makerSQL+` WHERE u.pid=$1`, int64(pid)))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

const makerSQL = `SELECT u.pid, u.name, u.created,
 (SELECT count(*) FROM smm2.courses c WHERE c.owner=u.pid AND c.status=1),
 (SELECT COALESCE(sum(stars),0) FROM smm2.courses c WHERE c.owner=u.pid AND c.status=1),
 (SELECT COALESCE(sum(plays),0) FROM smm2.courses c WHERE c.owner=u.pid AND c.status=1)
 FROM smm2.users u`

func scanMaker(row pgx.Row) (protocols.SMM2Maker, error) {
	var (
		m   protocols.SMM2Maker
		pid int64
	)
	err := row.Scan(&pid, &m.Name, &m.Created, &m.Courses, &m.Stars, &m.Plays)
	m.PID = uint64(pid)
	return m, err
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// MakerByCode finds a maker by the visible maker code.
func (s *Store) MakerByCode(ctx context.Context, code string) (protocols.SMM2Maker, bool, error) {
	m, err := scanMaker(s.pool.QueryRow(ctx, makerSQL+` WHERE u.code=$1`, strings.ToUpper(code)))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

// UserNames maps PIDs to maker names.
func (s *Store) UserNames(ctx context.Context, pids []uint64) (map[uint64]string, error) {
	out := map[uint64]string{}
	if len(pids) == 0 {
		return out, nil
	}
	a := make([]int64, len(pids))
	for i, p := range pids {
		a[i] = int64(p)
	}
	rows, err := s.pool.Query(ctx, `SELECT pid, name FROM smm2.users WHERE pid = ANY($1)`, a)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p int64
		var n string
		if err := rows.Scan(&p, &n); err != nil {
			return nil, err
		}
		out[uint64(p)] = n
	}
	return out, rows.Err()
}

// SetFollow changes only the caller's outgoing edge. Repeated updates are idempotent.
func (s *Store) SetFollow(ctx context.Context, caller, maker uint64, follow bool) error {
	q := `DELETE FROM smm2.follows WHERE follower=$1 AND maker=$2`
	if follow {
		q = `INSERT INTO smm2.follows(follower,maker) VALUES ($1,$2) ON CONFLICT DO NOTHING`
	}
	_, err := s.pool.Exec(ctx, q, int64(caller), int64(maker))
	return err
}

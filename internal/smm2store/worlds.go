package smm2store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/openpak/switch-nex/protocols"
)

func newWorldID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// RegisterWorldMap publishes (or replaces) a maker's Super World.
// Verifies that every referenced course is published and belongs to wm.Owner.
func (s *Store) RegisterWorldMap(ctx context.Context, wm protocols.SMM2WorldMap) (string, error) {
	if wm.Owner == 0 || len(wm.CourseIDs) == 0 || len(wm.CourseIDs) > 40 {
		return "", ErrInvalidResult
	}
	cids := make([]int64, len(wm.CourseIDs))
	uniq := map[int64]bool{}
	for i, id := range wm.CourseIDs {
		cids[i] = int64(id)
		uniq[int64(id)] = true
	}
	var ownedCount int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM smm2.courses WHERE data_id = ANY($1) AND owner=$2 AND status=1`,
		cids, int64(wm.Owner)).Scan(&ownedCount); err != nil {
		return "", err
	}
	if ownedCount != len(uniq) {
		return "", ErrInvalidResult
	}
	id := wm.ID
	if id == "" {
		id = newWorldID()
	}
	// Replace any previous Super World by this maker cleanly.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	_, _ = tx.Exec(ctx, `DELETE FROM smm2.world_maps WHERE owner=$1`, int64(wm.Owner))
	_, err = tx.Exec(ctx, `INSERT INTO smm2.world_maps
(id, owner, map_data, course_ids, thumbnail_id, thumbnail_size, worlds, levels, planet_type, unk5)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		id, int64(wm.Owner), wm.MapData, cids, wm.ThumbnailID, int64(wm.ThumbnailSize),
		int16(wm.Worlds), int16(wm.Levels), int16(wm.PlanetType), int32(wm.Unk5))
	if err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

func scanWorldMap(row pgx.Row) (protocols.SMM2WorldMap, error) {
	var (
		wm            protocols.SMM2WorldMap
		owner, tsz    int64
		cids          []int64
		w, lv, planet int16
		u5            int32
		plays, clears int64
	)
	err := row.Scan(&wm.ID, &owner, &wm.MapData, &cids, &wm.ThumbnailID, &tsz,
		&w, &lv, &planet, &u5, &wm.Created, &wm.Updated, &plays, &clears)
	if err != nil {
		return wm, err
	}
	wm.Owner = uint64(owner)
	wm.ThumbnailSize = uint32(tsz)
	wm.Worlds, wm.Levels, wm.PlanetType = uint8(w), uint8(lv), uint8(planet)
	wm.Unk5 = uint32(u5)
	wm.CourseIDs = make([]uint64, len(cids))
	for i, c := range cids {
		wm.CourseIDs[i] = uint64(c)
	}
	wm.NinjiCounts = map[uint8]uint32{0: uint32(plays), 1: uint32(clears)}
	return wm, nil
}

const worldMapCols = `wm.id, wm.owner, wm.map_data, wm.course_ids, wm.thumbnail_id, wm.thumbnail_size,
wm.worlds, wm.levels, wm.planet_type, wm.unk5, wm.created, wm.updated,
(SELECT count(*) FROM smm2.world_progress wp WHERE wp.world_id=wm.id),
(SELECT count(*) FROM smm2.world_progress wp WHERE wp.world_id=wm.id AND wp.cleared)`

// GetWorldMaps fetches Super Worlds by ID.
func (s *Store) GetWorldMaps(ctx context.Context, ids []string) (map[string]protocols.SMM2WorldMap, error) {
	out := map[string]protocols.SMM2WorldMap{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `SELECT `+worldMapCols+` FROM smm2.world_maps wm WHERE wm.id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		wm, err := scanWorldMap(rows)
		if err != nil {
			return nil, err
		}
		out[wm.ID] = wm
	}
	return out, rows.Err()
}

// SearchWorldMapsPlayedBy returns Super Worlds played by pid, newest activity first.
func (s *Store) SearchWorldMapsPlayedBy(ctx context.Context, pid uint64, offset, limit int) ([]protocols.SMM2WorldMap, error) {
	lim := min(max(limit, 1), 100)
	rows, err := s.pool.Query(ctx, `SELECT `+worldMapCols+` FROM smm2.world_maps wm
JOIN smm2.world_progress wp ON wp.world_id=wm.id
WHERE wp.player=$1 ORDER BY wp.updated DESC LIMIT $2 OFFSET $3`, int64(pid), lim, max(offset, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2WorldMap
	for rows.Next() {
		wm, err := scanWorldMap(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, wm)
	}
	return out, rows.Err()
}

// SearchWorldMapsPickUp returns published Super Worlds (preferring worlds by other makers).
func (s *Store) SearchWorldMapsPickUp(ctx context.Context, excludeOwner uint64, limit int) ([]protocols.SMM2WorldMap, error) {
	lim := min(max(limit, 1), 100)
	rows, err := s.pool.Query(ctx, `SELECT `+worldMapCols+` FROM smm2.world_maps wm
ORDER BY (wm.owner=$1) ASC, random() LIMIT $2`, int64(excludeOwner), lim)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocols.SMM2WorldMap
	for rows.Next() {
		wm, err := scanWorldMap(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, wm)
	}
	return out, rows.Err()
}

// DeleteWorldMap removes the caller's published Super World.
func (s *Store) DeleteWorldMap(ctx context.Context, owner uint64) (bool, error) {
	t, err := s.pool.Exec(ctx, `DELETE FROM smm2.world_maps WHERE owner=$1`, int64(owner))
	return t.RowsAffected() > 0, err
}

// GetWorldProgress loads a player's saved progress inside a Super World.
func (s *Store) GetWorldProgress(ctx context.Context, pid uint64, worldID string) (protocols.SMM2WorldProgress, bool, error) {
	var (
		p                    protocols.SMM2WorldProgress
		u64_1, u64_2         int64
		b1, b2, b3, b4, b5, b6 int16
		u32_1, u32_2         int32
		upd                  time.Time
	)
	err := s.pool.QueryRow(ctx, `SELECT world_id, u64_1, u64_2, b1, b2, b3, b4, b5, b6, u32_1, u32_2, progress_data, cleared, updated
FROM smm2.world_progress WHERE world_id=$1 AND player=$2`, worldID, int64(pid)).
		Scan(&p.WorldID, &u64_1, &u64_2, &b1, &b2, &b3, &b4, &b5, &b6, &u32_1, &u32_2, &p.ProgressData, &p.Cleared, &upd)
	if errors.Is(err, pgx.ErrNoRows) {
		return protocols.SMM2WorldProgress{}, false, nil
	}
	if err != nil {
		return protocols.SMM2WorldProgress{}, false, err
	}
	p.Player = pid
	p.U64_1, p.U64_2 = uint64(u64_1), uint64(u64_2)
	p.B1, p.B2, p.B3, p.B4, p.B5, p.B6 = uint8(b1), uint8(b2), uint8(b3), uint8(b4), uint8(b5), uint8(b6)
	p.U32_1, p.U32_2 = uint32(u32_1), uint32(u32_2)
	p.Updated = upd
	return p, true, nil
}

// InitWorldProgress starts or resets a player's progress in a Super World.
func (s *Store) InitWorldProgress(ctx context.Context, pid uint64, worldID string, lives uint32) error {
	if pid == 0 || worldID == "" {
		return ErrInvalidResult
	}
	t, err := s.pool.Exec(ctx, `INSERT INTO smm2.world_progress(world_id, player, b3, u32_1, updated)
SELECT wm.id, u.pid, $3, $4, now() FROM smm2.world_maps wm, smm2.users u WHERE wm.id=$1 AND u.pid=$2
ON CONFLICT (world_id, player) DO UPDATE SET u64_1=0, u64_2=0, b1=0, b2=0, b3=$3, b4=0, b5=0, b6=0,
  u32_1=$4, u32_2=0, progress_data=NULL, updated=now()`,
		worldID, int64(pid), int16(min(lives, 99)), int32(lives))
	if err != nil {
		return err
	}
	if t.RowsAffected() == 0 {
		return ErrInvalidResult
	}
	return nil
}

// UpdateWorldProgress saves a player's Super World progress and reports whether this update
// cleared the Super World for the first time for this player.
func (s *Store) UpdateWorldProgress(ctx context.Context, p protocols.SMM2WorldProgress) (bool, error) {
	if p.Player == 0 || p.WorldID == "" {
		return false, ErrInvalidResult
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var prevCleared bool
	err = tx.QueryRow(ctx, `SELECT cleared FROM smm2.world_progress WHERE world_id=$1 AND player=$2 FOR UPDATE`,
		p.WorldID, int64(p.Player)).Scan(&prevCleared)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	nowCleared := prevCleared || p.Cleared
	t, err := tx.Exec(ctx, `INSERT INTO smm2.world_progress
(world_id, player, u64_1, u64_2, b1, b2, b3, b4, b5, b6, u32_1, u32_2, progress_data, cleared, updated)
SELECT wm.id, u.pid, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, now()
FROM smm2.world_maps wm, smm2.users u WHERE wm.id=$1 AND u.pid=$2
ON CONFLICT (world_id, player) DO UPDATE SET
  u64_1=$3, u64_2=$4, b1=$5, b2=$6, b3=$7, b4=$8, b5=$9, b6=$10,
  u32_1=$11, u32_2=$12, progress_data=$13, cleared=$14, updated=now()`,
		p.WorldID, int64(p.Player), int64(p.U64_1), int64(p.U64_2),
		int16(p.B1), int16(p.B2), int16(p.B3), int16(p.B4), int16(p.B5), int16(p.B6),
		int32(p.U32_1), int32(p.U32_2), p.ProgressData, nowCleared)
	if err != nil {
		return false, err
	}
	if t.RowsAffected() == 0 {
		return false, ErrInvalidResult
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return nowCleared && !prevCleared, nil
}

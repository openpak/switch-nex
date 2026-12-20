package smm2store

import (
	"context"
	"time"

	"github.com/openpak/switch-nex/protocols"
)

const commentsSchema = `
CREATE TABLE IF NOT EXISTS smm2.comments (
 seq bigserial PRIMARY KEY,
 id text NOT NULL UNIQUE,
 course bigint NOT NULL REFERENCES smm2.courses(data_id) ON DELETE CASCADE,
 player bigint NOT NULL REFERENCES smm2.users(pid) ON DELETE CASCADE,
 kind smallint NOT NULL CHECK (kind IN (0,1,2)),
 context smallint NOT NULL DEFAULT 0,
 x integer NOT NULL DEFAULT 0,
 y integer NOT NULL DEFAULT 0,
 is_subworld smallint NOT NULL DEFAULT 0,
 reaction_face smallint NOT NULL DEFAULT 0,
 meta16 integer NOT NULL DEFAULT 0,
 has_beaten boolean NOT NULL DEFAULT false,
 flag12 boolean NOT NULL DEFAULT false,
 custom_data bytea,
 text text NOT NULL DEFAULT '',
 stamp_id integer NOT NULL DEFAULT 0,
 picture_size bigint NOT NULL DEFAULT 0,
 status smallint NOT NULL DEFAULT 0,
 created timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS smm2_comments_course ON smm2.comments(course, status, seq DESC);
CREATE INDEX IF NOT EXISTS smm2_comments_player ON smm2.comments(player, course, status);`

const (
	smm2MaxPlayerComments = 50
	smm2MaxCourseComments = 200
)

// CreateComment inserts a new text, stamp, or pending picture comment on a
// published course, enforcing per-player and per-course caps.
func (s *Store) CreateComment(ctx context.Context, cm protocols.SMM2Comment) error {
	if cm.ID == "" || cm.Course == 0 || cm.Player == 0 || cm.Kind > protocols.SMM2CommentStamp {
		return ErrInvalidResult
	}
	t, err := s.pool.Exec(ctx, `INSERT INTO smm2.comments (
 id, course, player, kind, context, x, y, is_subworld, reaction_face, meta16,
 has_beaten, flag12, custom_data, text, stamp_id, picture_size, status
)
SELECT $1, c.data_id, u.pid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17
FROM smm2.courses c, smm2.users u
WHERE c.data_id=$2 AND c.status=1 AND u.pid=$3
  AND (SELECT count(*) FROM smm2.comments WHERE course=$2 AND status=1) < $18
  AND (SELECT count(*) FROM smm2.comments WHERE course=$2 AND player=$3 AND status=1) < $19`,
		cm.ID, int64(cm.Course), int64(cm.Player), int16(cm.Kind), int16(cm.Context),
		int32(cm.X), int32(cm.Y), int16(cm.IsSubworld), int16(cm.ReactionFace), int32(cm.Meta16),
		cm.HasBeaten, cm.Flag12, cm.CustomData, cm.Text, int32(cm.StampID), int64(cm.PictureSize),
		int16(cm.Status), smm2MaxCourseComments, smm2MaxPlayerComments)
	if err != nil {
		return err
	}
	if t.RowsAffected() != 1 {
		return ErrInvalidResult
	}
	return nil
}

// CompleteComment makes a pending picture comment visible. Repeatable on an
// already-complete comment so both 0x59 and 0x5A succeed in sequence.
func (s *Store) CompleteComment(ctx context.Context, owner uint64, commentID string, pictureSize uint32) (bool, error) {
	if owner == 0 || commentID == "" {
		return false, nil
	}
	t, err := s.pool.Exec(ctx, `UPDATE smm2.comments
SET status=1, picture_size=CASE WHEN $3 > 0 THEN $3 ELSE picture_size END
WHERE id=$1 AND player=$2 AND status IN (0,1)`,
		commentID, int64(owner), int64(pictureSize))
	return t.RowsAffected() > 0, err
}

// CommentOwnedBy reports whether commentID exists (pending or complete) and belongs to player.
func (s *Store) CommentOwnedBy(ctx context.Context, commentID string, player uint64) (bool, error) {
	if commentID == "" || player == 0 {
		return false, nil
	}
	var ok bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM smm2.comments WHERE id=$1 AND player=$2 AND status IN (0,1)
)`, commentID, int64(player)).Scan(&ok)
	return ok, err
}

// DeleteComment marks a comment deleted when called by either its author or the course creator.
func (s *Store) DeleteComment(ctx context.Context, caller uint64, commentID string) (bool, error) {
	if caller == 0 || commentID == "" {
		return false, nil
	}
	t, err := s.pool.Exec(ctx, `UPDATE smm2.comments cm SET status=2
FROM smm2.courses c
WHERE cm.id=$1 AND cm.course=c.data_id AND cm.status IN (0,1)
  AND (cm.player=$2 OR c.owner=$2)`, commentID, int64(caller))
	return t.RowsAffected() > 0, err
}

// ListComments returns visible comments on a published course newest first,
// and whether the end of the list was reached.
func (s *Store) ListComments(ctx context.Context, course uint64, offset, limit int) ([]protocols.SMM2Comment, bool, error) {
	if course == 0 || limit <= 0 {
		return nil, true, nil
	}
	lim := min(limit, 100)
	rows, err := s.pool.Query(ctx, `SELECT cm.id, cm.course, cm.player, cm.kind, cm.context,
 cm.x, cm.y, cm.is_subworld, cm.reaction_face, cm.meta16,
 cm.has_beaten, cm.flag12, cm.custom_data, cm.text, cm.stamp_id, cm.picture_size, cm.status, cm.created
FROM smm2.comments cm
JOIN smm2.courses c ON c.data_id=cm.course
WHERE cm.course=$1 AND cm.status=1 AND c.status=1
ORDER BY cm.seq DESC
LIMIT $2 OFFSET $3`, int64(course), lim+1, max(offset, 0))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []protocols.SMM2Comment
	for rows.Next() {
		var (
			cm                                         protocols.SMM2Comment
			courseID, playerID, picSize                int64
			kind, ctxVal, x, y, subw, face, m16, stamp int32
			status                                     int16
			created                                    time.Time
		)
		if err := rows.Scan(&cm.ID, &courseID, &playerID, &kind, &ctxVal,
			&x, &y, &subw, &face, &m16,
			&cm.HasBeaten, &cm.Flag12, &cm.CustomData, &cm.Text, &stamp, &picSize, &status, &created); err != nil {
			return nil, false, err
		}
		cm.Course, cm.Player = uint64(courseID), uint64(playerID)
		cm.Kind, cm.Context = uint8(kind), uint8(ctxVal)
		cm.X, cm.Y = uint16(x), uint16(y)
		cm.IsSubworld, cm.ReactionFace, cm.Meta16 = uint8(subw), uint8(face), uint16(m16)
		cm.StampID, cm.PictureSize, cm.Status, cm.Created = uint16(stamp), uint32(picSize), int(status), created
		out = append(out, cm)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	reachedEnd := len(out) <= lim
	if len(out) > lim {
		out = out[:lim]
	}
	return out, reachedEnd, nil
}

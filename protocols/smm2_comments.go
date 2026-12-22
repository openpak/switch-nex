package protocols

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	emit "github.com/openpak/rewards-emit"
	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// SMM2 comment kinds (CommentInfo.unk4).
const (
	SMM2CommentPicture uint8 = 0
	SMM2CommentText    uint8 = 1
	SMM2CommentStamp   uint8 = 2
)

// SMM2 comment statuses.
const (
	SMM2CommentPending  = 0
	SMM2CommentComplete = 1
	SMM2CommentDeleted  = 2
)

const (
	smm2CommentTextMax   = 512
	smm2CommentCustomMax = 1024
	smm2CommentPicMax    = 1 << 20
	smm2MaxPlayerComms   = 50
	smm2MaxCourseComms   = 200
)

// SMM2Comment is one course comment stored durably.
type SMM2Comment struct {
	ID           string
	Course       uint64
	Player       uint64
	Kind         uint8 // 0=picture, 1=text, 2=stamp
	Context      uint8 // PostCommentParam+0x18 echoed in CommentInfo.unk3
	X, Y         uint16
	IsSubworld   uint8
	ReactionFace uint8
	Meta16       uint16
	HasBeaten    bool
	Flag12       bool
	CustomData   []byte
	Text         string
	StampID      uint16
	PictureSize  uint32
	Status       int
	Created      time.Time
}

// SMM2CommentPictureKey is the S3 key of a hand-drawn comment picture.
func SMM2CommentPictureKey(id string) string { return fmt.Sprintf("comment/%s", id) }

// SMM2CommentRelKey is the S3 key of the auxiliary relation blob uploaded during picture comment posting.
func SMM2CommentRelKey(id string) string { return fmt.Sprintf("comment_rel/%s", id) }

// SMM2ValidCommentID checks that an externally supplied comment ID is safe for storage keys and URLs.
func SMM2ValidCommentID(id string) bool {
	if len(id) == 0 || len(id) > 40 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		ok := c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func newSMM2CommentID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// readPostCommentParam reads the shared base PostCommentParam struct (0x5f1510).
func readPostCommentParam(r *rmc.Reader) (SMM2Comment, bool) {
	v, p, err := r.Struct()
	if err != nil || v != 0 {
		return SMM2Comment{}, false
	}
	var cm SMM2Comment
	if cm.Course, err = p.U64(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.Context, err = p.U8(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.X, err = p.U16(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.Y, err = p.U16(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.IsSubworld, err = p.U8(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.ReactionFace, err = p.U8(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.Meta16, err = p.U16(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.HasBeaten, err = p.Bool(); err != nil {
		return SMM2Comment{}, false
	}
	if cm.CustomData, err = p.QBuffer(); err != nil || len(cm.CustomData) > smm2CommentCustomMax {
		return SMM2Comment{}, false
	}
	if cm.Flag12, err = p.Bool(); err != nil {
		return SMM2Comment{}, false
	}
	if _, err = p.Bool(); err != nil {
		return SMM2Comment{}, false
	}
	if p.Remaining() != 0 || cm.Course == 0 {
		return SMM2Comment{}, false
	}
	return cm, true
}

// readPreparePostCommentPicture reads PreparePostCommentPictureParam (base + derived struct).
func readPreparePostCommentPicture(r *rmc.Reader) (SMM2Comment, uint32, bool) {
	cm, ok := readPostCommentParam(r)
	if !ok {
		return SMM2Comment{}, 0, false
	}
	v, sub, err := r.Struct()
	if err != nil || v != 0 {
		return SMM2Comment{}, 0, false
	}
	size, err := sub.U32()
	if err != nil {
		return SMM2Comment{}, 0, false
	}
	if _, err = sub.U32(); err != nil {
		return SMM2Comment{}, 0, false
	}
	n, err := sub.ListHeader()
	if err != nil || n > 32 {
		return SMM2Comment{}, 0, false
	}
	for range n {
		if _, err = sub.String(); err != nil {
			return SMM2Comment{}, 0, false
		}
	}
	if sub.Remaining() != 0 || size == 0 || size > smm2CommentPicMax {
		return SMM2Comment{}, 0, false
	}
	return cm, size, true
}

func writeSMM2CommentInfo(w *rmc.Writer, env *Env, cm SMM2Comment) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(cm.Course)
		w.String(cm.ID)
		w.U8(cm.Context)
		w.U8(cm.Kind)
		w.U64(cm.Player)
		w.U16(cm.X)
		w.U16(cm.Y)
		w.U8(cm.IsSubworld)
		w.U8(cm.ReactionFace)
		w.U16(cm.Meta16)
		w.Bool(cm.HasBeaten)
		w.Bool(cm.Flag12)
		w.U64(switchnex.MakeDateTime(cm.Created))
		w.QBuffer(cm.CustomData)
		w.String(cm.Text)
		w.StructOf(0, func(w *rmc.Writer) {
			url := ""
			filename := ""
			var size uint32
			if cm.Kind == SMM2CommentPicture && env.SMM2Blobs != nil {
				url = env.SMM2Blobs.GetURL(SMM2CommentPictureKey(cm.ID), smm2URLTTL)
				// SMM2 v3.0.3 (0x14b7530, 0x14b84b0, 0x151fc7c, 0x15285d0) indexes its
				// comment picture cache by CommentInfo.id and looks up the completed
				// download by CommentPictureReqGetInfoWithoutHeaders.filename; any suffix
				// (such as ".png") misses the cache and loops downloads indefinitely.
				filename = cm.ID
				size = cm.PictureSize
			}
			w.String(url)
			w.U8(10) // RelationDataType 10 = comment picture
			w.U32(size)
			w.Buffer(nil)
			w.String(filename)
		})
		w.U16(cm.StampID)
		w.U8(0) // 0 = active/visible
	})
}

func smm2CommentMethods(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) ([]byte, bool) {
	switch msg.MethodID {
	case 0x58: // PreparePostObjectCommentPicture -> CommentPictureReqPostInfo
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cm, size, ok := readPreparePostCommentPicture(r)
		if !ok || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cm.ID = newSMM2CommentID()
		cm.Player = c.PID
		cm.Kind = SMM2CommentPicture
		cm.PictureSize = size
		cm.Status = SMM2CommentPending
		if err := env.SMM2.CreateComment(ctx, cm); err != nil {
			if errors.Is(err, ErrInvalidSMM2Result) {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
			return errorResp(msg, rmc.ResultSystemError), true
		}
		url, fields, err := env.SMM2Blobs.PostForm(SMM2CommentPictureKey(cm.ID), smm2CommentPicMax, smm2URLTTL)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(cm.ID)
			w.String(url)
			w.EmptyList()
			formList(w, fields)
			w.Buffer(nil)
		})
		return success(msg, w.Bytes()), true

	case 0x59: // CompletePostObjectCommentPicture(CompletePostCommentPictureParam) -> empty
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		v, p, err := r.Struct()
		if err != nil || v != 0 || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		commentID, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		okFlag, err := p.Bool()
		if err != nil || p.Remaining() != 0 || !SMM2ValidCommentID(commentID) {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if !okFlag {
			_, _ = env.SMM2.DeleteComment(ctx, c.PID, commentID)
			return success(msg, nil), true
		}
		var size uint32
		if n, ok := env.SMM2Blobs.Size(SMM2CommentPictureKey(commentID)); ok && n > 0 {
			size = uint32(n)
		}
		ok, err := env.SMM2.CompleteComment(ctx, c.PID, commentID, size)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		if !ok {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		return success(msg, nil), true

	case 0x5A: // CompletePostObjectsCommentPicture(CompletePostObjectsCommentPictureParam) -> empty
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		v, p, err := r.Struct()
		if err != nil || v != 0 || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		commentID, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err = p.String(); err != nil { // relation object ID from step 2 (0x84)
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, _, ok := readPreparePostCommentPicture(p); !ok || p.Remaining() != 0 || !SMM2ValidCommentID(commentID) {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var size uint32
		if n, ok := env.SMM2Blobs.Size(SMM2CommentPictureKey(commentID)); ok && n > 0 {
			size = uint32(n)
		}
		ok, err := env.SMM2.CompleteComment(ctx, c.PID, commentID, size)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		if !ok {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		return success(msg, nil), true

	case 0x5B: // PostCommentText(PostCommentTextParam) -> string commentID
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cm, ok := readPostCommentParam(r)
		if !ok {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		v, sub, err := r.Struct()
		if err != nil || v != 0 || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		text, err := sub.String()
		if err != nil || sub.Remaining() != 0 || strings.TrimSpace(text) == "" || len(text) > smm2CommentTextMax {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cm.ID = newSMM2CommentID()
		cm.Player = c.PID
		cm.Kind = SMM2CommentText
		cm.Text = text
		cm.Status = SMM2CommentComplete
		if err := env.SMM2.CreateComment(ctx, cm); err != nil {
			if errors.Is(err, ErrInvalidSMM2Result) {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
			return errorResp(msg, rmc.ResultSystemError), true
		}
		smm2OnCommentPosted(ctx, env, cm)
		w := rmc.NewWriter()
		w.String(cm.ID)
		return success(msg, w.Bytes()), true

	case 0x5C: // PostCommentStamp(PostCommentStampParam) -> string commentID
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cm, ok := readPostCommentParam(r)
		if !ok {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		v, sub, err := r.Struct()
		if err != nil || v != 0 || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		stampID, err := sub.U16()
		if err != nil || sub.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cm.ID = newSMM2CommentID()
		cm.Player = c.PID
		cm.Kind = SMM2CommentStamp
		cm.StampID = stampID
		cm.Status = SMM2CommentComplete
		if err := env.SMM2.CreateComment(ctx, cm); err != nil {
			if errors.Is(err, ErrInvalidSMM2Result) {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
			return errorResp(msg, rmc.ResultSystemError), true
		}
		smm2OnCommentPosted(ctx, env, cm)
		w := rmc.NewWriter()
		w.String(cm.ID)
		return success(msg, w.Bytes()), true

	case 0x5D: // DeleteComment(string commentID) -> empty
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		commentID, err := r.String()
		if err != nil || r.Remaining() != 0 || !SMM2ValidCommentID(commentID) {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ok, err := env.SMM2.DeleteComment(ctx, c.PID, commentID)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		if !ok {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		return success(msg, nil), true

	case 0x5E: // SearchCommentsInOrder(SearchCommentsInOrderParam) -> (List<CommentInfo>, bool)
		v, p, err := r.Struct()
		if err != nil || v != 0 || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, rng, err := p.Struct()
		if err != nil || p.Remaining() != 0 || rng.Remaining() != 8 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		off, _ := rng.U32()
		size, _ := rng.U32()
		if courseID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		limit := int(min(max(size, 1), 100))
		comments, reachedEnd, err := env.SMM2.ListComments(ctx, courseID, int(min(off, 10000)), limit)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		w := rmc.NewWriter()
		w.List(len(comments))
		for _, cm := range comments {
			writeSMM2CommentInfo(w, env, cm)
		}
		w.Bool(reachedEnd)
		return success(msg, w.Bytes()), true

	case 0x5F: // SearchComments(uint64 dataID) -> List<CommentInfo>
		if r.Remaining() != 8 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, _ := r.U64()
		if courseID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		comments, _, err := env.SMM2.ListComments(ctx, courseID, 0, 100)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		w := rmc.NewWriter()
		w.List(len(comments))
		for _, cm := range comments {
			writeSMM2CommentInfo(w, env, cm)
		}
		return success(msg, w.Bytes()), true
	}
	return nil, false
}

func smm2OnCommentPosted(ctx context.Context, env *Env, cm SMM2Comment) {
	if env.Rewards != nil && cm.Player != 0 {
		env.Rewards.Event(emit.Event{
			ID:     fmt.Sprintf("smm2:comment:%s", cm.ID),
			Metric: "smm2_comments_posted",
			Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", cm.Player)},
		})
	}
	if full, ok := env.SMM2.(SMM2FullBackend); ok && cm.Course != 0 {
		if got, err := env.SMM2.GetCourses(ctx, []uint64{cm.Course}); err == nil {
			if cr, ok := got[cm.Course]; ok && cr.Owner != 0 && cr.Owner != cm.Player {
				_ = full.AddNotification(ctx, SMM2Notification{
					Recipient: cr.Owner, Actor: cm.Player, Course: cm.Course, Kind: 1, Message: cm.Text,
				})
			}
		}
	}
}

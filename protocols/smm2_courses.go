// Super Mario Maker 2 course storage: upload, download, search and list.
//
// Wire shapes are kinnay's NintendoClients datastore_smm2 definitions (MIT) and
// its wiki page "Data Store Protocol (SMM 2)". The wiki leaves most of
// PreparePostCourseParam as "Unknown"; which of its fields carry the course name,
// description, style and theme is INFERRED from the order of CourseInfo (see
// parsePreparePostCourse) and has not been seen from a console. The raw
// parameter is stored with every course so a first capture can correct the
// mapping without losing uploads.
//
// The server stores nothing itself: the metadata lives behind SMM2Backend
// (Postgres in production) and the level body and thumbnails are S3 objects the
// console reads and writes directly through presigned URLs (SMM2Blobs).
package protocols

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	emit "github.com/openpak/rewards-emit"
	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// SMM2 course statuses.
const (
	SMM2Pending  = 0 // PreparePost answered, body not confirmed yet
	SMM2Complete = 1 // visible
	SMM2Deleted  = 2
)

// Relation object types a console uploads next to a course (method 132).
// Types 1..5 belong to the course upload; types 6..13 are player play/WR replays;
// type 15 (v3.0.3 @ 0x14f5ab4, plus legacy 20..29) is the Super World thumbnail;
// type 40 covers Ninji ghost replays.
const (
	SMM2RelOneScreen      = 1
	SMM2RelEntire         = 2
	SMM2RelReport         = 3
	SMM2RelCourse4        = 4
	SMM2RelReplay         = 5
	SMM2RelWorldThumbnail = 15
)

// SMM2Course is one uploaded course as the store keeps it.
type SMM2Course struct {
	DataID              uint64
	Owner               uint64
	Name                string
	Description         string
	Style               uint8
	Theme               uint8
	Difficulty          uint8
	Tag1, Tag2          uint8
	ClearCondition      uint32
	ClearMagnitude      uint16
	UploadTimeMS        uint32
	Unk1                uint8
	Unk2                uint16
	MetaBlob            []byte
	Status              int
	Created             time.Time
	Updated             time.Time
	FirstClear, Fastest uint64
	RecordMS            uint32
	Plays               uint32
	Clears              uint32
	Attempts            uint32
	Stars               uint32 // hearts
	Boos                uint32 // private
	VersusPlays         uint32
	CoopPlays           uint32
	WeeklyLikes         uint32
	WeeklyPlays         uint32
	Comments            uint32
	BodySize            uint32
	Rel                 map[uint8]uint32 // relation type -> uploaded size
	Raw                 []byte           // PreparePostCourseParam as received
}

// SMM2Query selects courses for a search method.
type SMM2Query struct {
	Owners            []uint64 // empty: every maker
	FollowerOf        uint64   // when nonzero, courses posted by makers followed by this PID
	EndlessDifficulty *uint8   // nil outside Endless, 0 is Easy
	Difficulty        *uint8   // optional filter (0..3)
	Style             *uint8   // optional game style filter (0..4)
	Theme             *uint8   // optional course theme filter (0..9)
	Tags              []uint8  // optional tag filter (course must match at least one non-zero tag)
	RejectRegions     []uint8  // optional excluded maker regions
	ExcludeOwner      uint64
	ExcludeCourses    []uint64 // optional excluded course IDs (e.g., already played in Endless)
	RequireBody       bool     // require body_size > 0
	Random            bool     // random ordering (Battle / Endless / PickUp)
	Sort              string   // "newest" (default), "stars", "plays", "hot", "popular", "clear_rate_asc", "clear_rate_desc", "updated"
	Text              string   // name/description substring, read API only
	Offset            int
	Limit             int
	Since             time.Time // updated at or after, read API only
}

// SMM2Maker is a registered maker with the totals the read API shows.
type SMM2Maker struct {
	PID     uint64
	Name    string
	Created time.Time
	Courses int
	Stars   int
	Plays   int
}

// SMM2Backend is the durable half of the SMM2 title.
type SMM2Backend interface {
	SetFollow(ctx context.Context, caller, maker uint64, follow bool) error
	RecordResult(context.Context, SMM2Result) (bool, error)
	RecordFetch(ctx context.Context, course, player uint64) error
	Vote(ctx context.Context, course, player uint64, liked bool) (bool, error)
	PlayerCourseStates(ctx context.Context, player uint64, courseIDs []uint64) (map[uint64]SMM2PlayerCourseState, error)
	CreateComment(ctx context.Context, cm SMM2Comment) error
	CompleteComment(ctx context.Context, owner uint64, commentID string, pictureSize uint32) (bool, error)
	CommentOwnedBy(ctx context.Context, commentID string, player uint64) (bool, error)
	DeleteComment(ctx context.Context, caller uint64, commentID string) (bool, error)
	ListComments(ctx context.Context, course uint64, offset, limit int) ([]SMM2Comment, bool, error)
	History(ctx context.Context, kind SMM2History, pid uint64, offset, limit int) ([]SMM2Course, error)
	MakerByCode(ctx context.Context, code string) (SMM2Maker, bool, error)
	TouchUser(ctx context.Context, pid uint64) error
	PutUser(ctx context.Context, pid uint64, u *SMM2UserRecord) error
	GetUser(ctx context.Context, pid uint64) (*SMM2UserRecord, bool, error)
	// NewCourse allocates a data id and stores a pending course.
	NewCourse(ctx context.Context, c SMM2Course) (uint64, error)
	// UpdateCourse sets the descriptive fields of a course the owner posted.
	UpdateCourse(ctx context.Context, c SMM2Course) (bool, error)
	// CompleteCourse makes a pending course visible; false when the owner has none such.
	CompleteCourse(ctx context.Context, owner, dataID uint64, bodySize uint32) (bool, error)
	// SetRelation records an uploaded relation object (thumbnail, replay).
	SetRelation(ctx context.Context, owner, dataID uint64, typ uint8, size uint32) (bool, error)
	// LatestPending is the owner's newest pending course, 0 when none.
	LatestPending(ctx context.Context, owner uint64) (uint64, error)
	DeleteCourse(ctx context.Context, owner, dataID uint64) (bool, error)
	GetCourses(ctx context.Context, ids []uint64) (map[uint64]SMM2Course, error)
	Search(ctx context.Context, q SMM2Query) ([]SMM2Course, int, error)
	CountByOwner(ctx context.Context, owner uint64) (int, error)
}

// SMM2UserRecord is the stored maker profile.
type SMM2UserRecord = smm2User

// SMM2Blobs hands the console presigned URLs for course bodies and thumbnails.
type SMM2Blobs interface {
	// PostForm returns the upload URL and the form fields the console must send
	// with the file (S3 POST policy), limited to maxSize bytes.
	PostForm(key string, maxSize uint32, ttl time.Duration) (url string, fields [][2]string, err error)
	// GetURL is a presigned GET for key.
	GetURL(key string, ttl time.Duration) string
	// Size is the stored object's size (a HEAD), ok false when absent.
	Size(key string) (size int64, ok bool)
}

// SMM2BodyKey and SMM2RelationKey are the bucket keys.
func SMM2BodyKey(id uint64) string { return fmt.Sprintf("course/%d.bcd", id) }

// SMM2RelationKey is the key of a course-owned relation object.
func SMM2RelationKey(id uint64, typ uint8) string { return fmt.Sprintf("relation/%d/%d", id, typ) }

// SMM2ReplayKey is the key of a player-uploaded play/WR replay relation object.
func SMM2ReplayKey(id uint64, typ uint8, objID string) string {
	return fmt.Sprintf("replay/%d/%d/%s", id, typ, objID)
}

const (
	smm2BodyMax     = 4 << 20 // a .bcd is a few hundred KiB
	smm2RelationMax = 2 << 20 // thumbnails and replays
	smm2URLTTL      = time.Hour
	smm2DBTimeout   = 8 * time.Second
	smm2CodeBits    = 36 // data ids stay under 2^36; the checksum fills the rest of 30^9
)

// --- course codes ---------------------------------------------------------

func smm2Check(id uint64) uint64 {
	h := sha256.Sum256(binary.LittleEndian.AppendUint64([]byte("openpak-smm2-course:"), id))
	return uint64(h[0])
}

// SMM2CourseCode is the visible XXX-XXX-XXX id of a course: the data id and an
// 8-bit checksum in base 30. These are OpenPak's own codes, not Nintendo's.
func SMM2CourseCode(id uint64) string {
	n := smm2Check(id)<<smm2CodeBits | id&(1<<smm2CodeBits-1)
	b := make([]byte, 9)
	for i := 8; i >= 0; i-- {
		b[i] = makerCodeAlphabet[n%30]
		n /= 30
	}
	return string(b[0:3]) + "-" + string(b[3:6]) + "-" + string(b[6:9])
}

// SMM2ParseCourseCode reverses SMM2CourseCode; ok is false for a mistyped code.
func SMM2ParseCourseCode(code string) (uint64, bool) {
	code = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	if len(code) != 9 {
		return 0, false
	}
	var n uint64
	for _, c := range code {
		i := strings.IndexRune(makerCodeAlphabet, c)
		if i < 0 {
			return 0, false
		}
		n = n*30 + uint64(i)
	}
	id := n & (1<<smm2CodeBits - 1)
	if n>>smm2CodeBits != smm2Check(id) {
		return 0, false
	}
	return id, true
}

// SMM2MakerCode is a maker's visible id.
func SMM2MakerCode(pid uint64) string { return makerCode(pid) }

// --- request parsing ------------------------------------------------------

// postCourseParam is what PreparePostCourseParam yields.
type postCourseParam struct {
	Name, Description string
	Style, Theme      uint8
	Tag1, Tag2        uint8
	UploadTimeMS      uint32
	Unk1              uint8
	Unk2              uint16
	MetaBlob          []byte
	ClearCondition    uint32
	ClearMagnitude    uint16
}

// parsePreparePostCourse reads PreparePostCourseParam's 3.0.3 layout (@ 0x5f2950):
//
//	+0x10 string  name
//	+0x38 string  description
//	+0x60 u32     clear_check_tries (BCD header +0x1c)
//	+0x64 bool    unk_bool
//	+0x65 u8      style
//	+0x66 u8      theme
//	+0x68 u32     hardcoded constant 5 in 3.0.3
//	+0x6c u32     unk_game_version (BCD header +0x14)
//	+0x70 u32     game_version (BCD header +0x30)
//	+0x74 u32     clear_check_time in ms (BCD header +0x20; 0xFFFFFFFF = unset)
//	+0x78 qbuffer meta_blob (48 bytes)
//	+0xb0 u8      unk1
//	+0xb4 u32     clear_condition
//	+0xb8 u16     clear_magnitude
//	+0xba u16     unk2
//	+0xbc bool    unk_bool2
//	+0xc0 u32     body_size (0x5c000 in 3.0.3; synthetic fixtures may pass tag1 <= 15)
//	+0xc4 u32     aux_size (0x40 in 3.0.3; synthetic fixtures may pass tag2 <= 15)
//	+0xc8 list<string>
func parsePreparePostCourse(r *rmc.Reader) postCourseParam {
	var p postCourseParam
	p.Name, _ = r.String()
	p.Description, _ = r.String()
	r.U32()
	r.Bool()
	p.Style, _ = r.U8()
	p.Theme, _ = r.U8()
	for range 3 {
		r.U32()
	}
	if ut, err := r.U32(); err == nil && ut != math.MaxUint32 {
		p.UploadTimeMS = ut
	}
	p.MetaBlob, _ = r.QBuffer()
	p.Unk1, _ = r.U8()
	p.ClearCondition, _ = r.U32()
	p.ClearMagnitude, _ = r.U16()
	p.Unk2, _ = r.U16()
	r.Bool()
	if t1, err := r.U32(); err == nil && t1 <= 15 {
		p.Tag1 = uint8(t1)
	}
	if t2, err := r.U32(); err == nil && t2 <= 15 {
		p.Tag2 = uint8(t2)
	}
	return p
}

// ParseSMM2PreparePostCourseRaw extracts the verified clear-check time (ms) from
// a stored PreparePostObjectCourse (0x42) request body (smm2.courses.raw).
// Returns ok=false if raw is empty, malformed, or truncated before +0x74.
func ParseSMM2PreparePostCourseRaw(raw []byte) (uint32, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	_, p, err := rmc.NewReader(raw).Struct()
	if err != nil {
		return 0, false
	}
	if _, err := p.String(); err != nil {
		return 0, false
	}
	if _, err := p.String(); err != nil {
		return 0, false
	}
	if _, err := p.U32(); err != nil {
		return 0, false
	}
	if _, err := p.Bool(); err != nil {
		return 0, false
	}
	if _, err := p.U8(); err != nil {
		return 0, false
	}
	if _, err := p.U8(); err != nil {
		return 0, false
	}
	for range 3 {
		if _, err := p.U32(); err != nil {
			return 0, false
		}
	}
	ut, err := p.U32()
	if err != nil {
		return 0, false
	}
	if ut == math.MaxUint32 {
		return 0, true
	}
	return ut, true
}

func ctxDB() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), smm2DBTimeout)
}

func formList(w *rmc.Writer, kv [][2]string) {
	w.List(len(kv))
	for _, p := range kv {
		w.StructOf(0, func(w *rmc.Writer) { w.String(p[0]); w.String(p[1]) })
	}
}

func (e *Env) smm2Ready() bool { return e.SMM2 != nil && e.SMM2Blobs != nil }

// smm2CourseMethods serves the course half of the DSSMM2 DataStore.
func smm2CourseMethods(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	if !env.smm2Ready() {
		return nil, false
	}
	r := rmc.NewReader(msg.Body)
	ctx, cancel := ctxDB()
	defer cancel()
	switch msg.MethodID {
	case 0x91, 0x92: // 145/146 Debug*AdditionalMiiClothes
		return errorResp(msg, rmc.ResultAccessDenied), true
	case 0x85: // 133 CompletePostRelationObject (legacy ack)
		return success(msg, nil), true
	case 0x43: // 67 CompletePostObjectCourse (legacy alias of 0x1A)
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		id, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ok, err := p.Bool()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if !ok {
			env.SMM2.DeleteCourse(ctx, c.PID, id)
			return success(msg, nil), true
		}
		if !smm2Finish(ctx, env, c.PID, id) {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		return success(msg, nil), true
	case 0x32, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3A,
		0x3E, 0x3F, 0x40, 0x7D, 0x7E, 0x7F, 0x80, 0x81, 0x82,
		0x87, 0x88, 0x89, 0x8A, 0x8B, 0x8C, 0x8D, 0x8E,
		0x8F, 0x90, 0x93, 0xA7, 0xA8:
		return smm2SocialMethods(ctx, env, c, msg, r)
	case 0x63, 0x64, 0x65, 0x6A, 0x6B, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7A, 0x94, 0x95, 0x96:
		return smm2BattleMethods(ctx, env, c, msg, r)
	case 0x9F, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5, 0xA6:
		return smm2WorldMethods(ctx, env, c, msg, r)
	case 0x55, 0x56, 0x57, 0x66, 0x99, 0x9A, 0x9B, 0x9C, 0x9D, 0x9E, 0xA9:
		return smm2EventMethods(ctx, env, c, msg, r)
	case 108, 109, 110, 111, 112, 113, 114, 115, 116:
		return smm2Endless(ctx, env, c, msg, r), true
	case 0x4F: // SearchCoursesEndlessMode: options, count, difficulty.
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 || p.Remaining() != 9 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, _ = p.U32()
		count, _ := p.U32()
		difficulty, _ := p.U8()
		if difficulty > 3 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var excludeCourses []uint64
		if full, ok := env.SMM2.(SMM2FullBackend); ok && c.PID != 0 {
			if st, err := full.GetEndlessStatus(ctx, c.PID); err == nil && (st.Runs[difficulty].State == 1 || st.Runs[difficulty].State == 2) {
				excludeCourses = st.Runs[difficulty].PlayedCourses
			}
		}
		var courses []SMM2Course
		if count != 0 {
			courses, _, err = env.SMM2.Search(ctx, SMM2Query{
				EndlessDifficulty: &difficulty, ExcludeOwner: c.PID, ExcludeCourses: excludeCourses, Limit: int(min(count, 100)),
			})
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			// If excluding already-played courses exhausted the pool, allow repeats rather than returning empty.
			if len(courses) == 0 && len(excludeCourses) > 0 {
				courses, _, err = env.SMM2.Search(ctx, SMM2Query{
					EndlessDifficulty: &difficulty, ExcludeOwner: c.PID, Limit: int(min(count, 100)),
				})
				if err != nil {
					return errorResp(msg, rmc.ResultSystemError), true
				}
			}
		}
		states, err := smm2CourseStates(ctx, env, c.PID, courses)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		w := rmc.NewWriter()
		w.List(len(courses))
		for _, course := range courses {
			writeSMM2CourseInfo(w, env, course, states[course.DataID])
		}
		return success(msg, w.Bytes()), true
	case 0x86: // GetReqGetInfoHeadersInfo
		if r.Remaining() != 1 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		// Presigned URLs carry authorization for every relation type, but SMM2 v3.0.3
		// (0x14e1a00) returns early without storing expiration/valid when the headers
		// list is empty, causing a fresh 0x86 call on every download batch and a blank
		// HTTP header. Return a short harmless header (key buffer is FixedSafeString<8>
		// at 0x14c635c, max 7 chars).
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) {
			formList(p, [][2]string{{"X-Rel", "1"}})
			p.U32(uint32(smm2URLTTL / time.Second))
		})
		return success(msg, w.Bytes()), true
	case 0x3D: // CanPostRatingAndComment
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 || p.Remaining() != 12 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		id, _ := p.U64()
		// The remaining u32 is an option mask.
		canRate := false
		canComment := false
		if id != 0 && c.PID != 0 {
			got, err := env.SMM2.GetCourses(ctx, []uint64{id})
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if cr, ok := got[id]; ok && cr.Status == SMM2Complete {
				canComment = true
				if owner, ok := env.getSMM2User(cr.Owner); ok && !owner.commentsOn() && cr.Owner != c.PID {
					canComment = false
				}
				if cr.Owner != c.PID {
					states, err := env.SMM2.PlayerCourseStates(ctx, c.PID, []uint64{id})
					if err != nil {
						return errorResp(msg, rmc.ResultSystemError), true
					}
					canRate = !states[id].Voted
				}
			}
		}
		var rateReason, commentReason uint32
		if !canRate {
			rateReason = 2
		}
		if !canComment {
			commentReason = 2
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(result *rmc.Writer) {
			result.U64(id)
			result.Bool(canRate)
			result.U32(rateReason)
			result.EmptyList()
			result.Bool(canComment)
			result.U32(commentReason)
			if canComment {
				u8u32Map(result, smm2MaxPlayerComms, smm2MaxPlayerComms)
			} else {
				result.EmptyList()
			}
		})
		return success(msg, w.Bytes()), true
	case 0x58, 0x59, 0x5A, 0x5B, 0x5C, 0x5D, 0x5E, 0x5F:
		return smm2CommentMethods(ctx, env, c, msg, r)
	case 0x60: // PostPlayResult
		return smm2PostResult(ctx, env, c, msg), true
	case 0x61: // 97 PostPlayResults
		return smm2PostResultsBatch(ctx, env, c, msg, false), true
	case 0x62: // 98 PostPlayResultsAccumulated
		return smm2PostResultsBatch(ctx, env, c, msg, true), true
	case 0x68: // PostRatingInfo: 0 = skip/none, 1 = like, 2 = boo.
		info, ok := readSMM2RatingInfo(r)
		if !ok || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if info.rating == 1 || info.rating == 2 {
			if c.PID == 0 {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			added, err := env.SMM2.Vote(ctx, info.courseID, c.PID, info.rating == 1)
			if err != nil && !errors.Is(err, ErrInvalidSMM2Result) {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if added && info.rating == 1 {
				smm2OnLikeRecorded(ctx, env, info.courseID, c.PID)
			}
		}
		return success(msg, nil), true
	case 0x69: // PostRatingInfos: batch of accumulated RatingInfo entries.
		n, err := r.ListHeader()
		if err != nil || n > 100 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		infos := make([]smm2RatingInfo, 0, n)
		for range n {
			info, ok := readSMM2RatingInfo(r)
			if !ok {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			infos = append(infos, info)
		}
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		for _, info := range infos {
			if info.rating != 1 && info.rating != 2 {
				continue
			}
			if c.PID == 0 {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			added, err := env.SMM2.Vote(ctx, info.courseID, c.PID, info.rating == 1)
			if err != nil && !errors.Is(err, ErrInvalidSMM2Result) {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if added && info.rating == 1 {
				smm2OnLikeRecorded(ctx, env, info.courseID, c.PID)
			}
		}
		return success(msg, nil), true
	case 0x67: // 103 GetDeathPositions(u64 courseId) -> List<DeathPositionInfo{u64, u16, u16, bool}>
		if r.Remaining() != 8 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, _ := r.U64()
		var deaths []SMM2DeathPosition
		if full, ok := env.SMM2.(SMM2FullBackend); ok && courseID != 0 {
			var err error
			deaths, err = full.GetDeaths(ctx, courseID, 200)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.List(len(deaths))
		for _, d := range deaths {
			w.StructOf(0, func(w *rmc.Writer) {
				w.U64(d.Course)
				w.U16(d.X)
				w.U16(d.Y)
				w.Bool(d.IsSubworld)
			})
		}
		return success(msg, w.Bytes()), true
	case 0x4B, 0x4C, 0x50, 0x51:
		return smm2History(ctx, env, c.PID, msg, r), true
	case 0x83: // GetUserOrCourse
		return lookupSMM2(ctx, env, c.PID, msg, r), true
	case 0x42: // PreparePostObjectCourse(PreparePostCourseParam) -> DataStoreReqPostInfo
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		n, err := env.SMM2.CountByOwner(ctx, c.PID)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if n >= SMM2MaxCourses {
			return errorResp(msg, rmc.ResultAccessDenied), true
		}
		pc := parsePreparePostCourse(p)
		id, err := env.SMM2.NewCourse(ctx, SMM2Course{
			Owner: c.PID, Name: pc.Name, Description: pc.Description, Style: pc.Style, Theme: pc.Theme,
			Tag1: pc.Tag1, Tag2: pc.Tag2, ClearCondition: pc.ClearCondition, ClearMagnitude: pc.ClearMagnitude,
			UploadTimeMS: pc.UploadTimeMS, Unk1: pc.Unk1, Unk2: pc.Unk2, MetaBlob: pc.MetaBlob, Raw: msg.Body,
		})
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		url, fields, err := env.SMM2Blobs.PostForm(SMM2BodyKey(id), smm2BodyMax, smm2URLTTL)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U64(id)
			w.String(url)
			w.EmptyList() // headers
			formList(w, fields)
			w.Buffer(nil) // root CA: none pinned
		})
		return success(msg, w.Bytes()), true

	case 0x44: // CompletePostObjectsCourse(CompletePostObjectsCourseParam) -> empty
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		for range 5 {
			if _, err := p.String(); err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
		}
		id, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, inner, err := p.Struct(); err == nil {
			pc := parsePreparePostCourse(inner)
			// A refreshed description: only overwrite what the parameter carries.
			if pc.Name != "" {
				env.SMM2.UpdateCourse(ctx, SMM2Course{DataID: id, Owner: c.PID, Name: pc.Name, Description: pc.Description,
					Style: pc.Style, Theme: pc.Theme, Tag1: pc.Tag1, Tag2: pc.Tag2,
					ClearCondition: pc.ClearCondition, ClearMagnitude: pc.ClearMagnitude,
					UploadTimeMS: pc.UploadTimeMS, Unk1: pc.Unk1, Unk2: pc.Unk2, MetaBlob: pc.MetaBlob})
			}
		}
		if ok := smm2Finish(ctx, env, c.PID, id); !ok {
			if latest, _ := env.SMM2.LatestPending(ctx, c.PID); latest != 0 {
				ok = smm2Finish(ctx, env, c.PID, latest)
			}
			if !ok {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
		}
		return success(msg, nil), true

	case 0x45: // 69 UpdateCourseTag(UpdateCourseTagParam{u64 dataId, u8 tag1, u8 tag2}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil || courseID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		tag1, err := p.U8()
		if err != nil || tag1 > 15 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		tag2, err := p.U8()
		if err != nil || tag2 > 15 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if full, ok := env.SMM2.(SMM2FullBackend); ok && c.PID != 0 {
			updated, err := full.UpdateCourseTags(ctx, c.PID, courseID, tag1, tag2)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if !updated {
				return errorResp(msg, rmc.ResultAccessDenied), true
			}
		}
		return success(msg, nil), true

	case 0x1A: // CompletePostObject(DataStoreCompletePostParam{dataId, success})
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		id, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ok, err := p.Bool()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if !ok {
			env.SMM2.DeleteCourse(ctx, c.PID, id)
			return success(msg, nil), true
		}
		if !smm2Finish(ctx, env, c.PID, id) {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		return success(msg, nil), true

	case 0x84: // PreparePostRelationObject(PreparePostRelationObjectParam) -> RelationObjectReqPostInfo
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ds, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var u [4]uint32
		for i := range u {
			if u[i], err = p.U32(); err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
		}
		if u[0] == 0 { // Step 2 of picture comment upload: auxiliary relation blob keyed by comment ID.
			commentID := strings.TrimSpace(ds)
			if !SMM2ValidCommentID(commentID) || c.PID == 0 || u[1] > smm2RelationMax {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			owned, err := env.SMM2.CommentOwnedBy(ctx, commentID, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if !owned {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
			relID := commentID + "_rel"
			url, fields, err := env.SMM2Blobs.PostForm(SMM2CommentRelKey(commentID), smm2RelationMax, smm2URLTTL)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			w := rmc.NewWriter()
			w.StructOf(0, func(w *rmc.Writer) {
				w.String(relID)
				w.String(url)
				w.EmptyList()
				formList(w, fields)
				w.Buffer(nil)
			})
			return success(msg, w.Bytes()), true
		}
		typ, ok := relationType(u)
		if !ok || u[1] > smm2RelationMax {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if typ == 40 { // Ninji Speedrun / Event course ghost replay upload.
			id, _ := strconv.ParseUint(strings.TrimSpace(ds), 10, 64)
			if id == 0 || c.PID == 0 {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			var rnd [8]byte
			_, _ = rand.Read(rnd[:])
			objID := fmt.Sprintf("ghost_%d_%s", id, hex.EncodeToString(rnd[:]))
			url, fields, err := env.SMM2Blobs.PostForm(SMM2EventGhostKey(id, objID), smm2RelationMax, smm2URLTTL)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			w := rmc.NewWriter()
			w.StructOf(0, func(w *rmc.Writer) {
				w.String(objID)
				w.String(url)
				w.EmptyList()
				formList(w, fields)
				w.Buffer(nil)
			})
			return success(msg, w.Bytes()), true
		}
		if typ == SMM2RelWorldThumbnail || typ >= 20 { // Super World thumbnail upload (v3.0.3 sends type 15 @ 0x14f5ab4).
			if c.PID == 0 {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			var rnd [8]byte
			_, _ = rand.Read(rnd[:])
			objID := "wm_" + hex.EncodeToString(rnd[:])
			url, fields, err := env.SMM2Blobs.PostForm(SMM2WorldThumbnailKey(objID), smm2RelationMax, smm2URLTTL)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			w := rmc.NewWriter()
			w.StructOf(0, func(w *rmc.Writer) {
				w.String(objID)
				w.String(url)
				w.EmptyList()
				formList(w, fields)
				w.Buffer(nil)
			})
			return success(msg, w.Bytes()), true
		}
		id, _ := strconv.ParseUint(strings.TrimSpace(ds), 10, 64)
		if typ >= 6 { // Player play/world-record replay upload (types 6..13).
			if id == 0 || c.PID == 0 {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			got, err := env.SMM2.GetCourses(ctx, []uint64{id})
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if cr, ok := got[id]; !ok || cr.Status != SMM2Complete {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
			var rnd [8]byte
			_, _ = rand.Read(rnd[:])
			objID := fmt.Sprintf("%d_%d_%s", id, typ, hex.EncodeToString(rnd[:]))
			url, fields, err := env.SMM2Blobs.PostForm(SMM2ReplayKey(id, typ, objID), smm2RelationMax, smm2URLTTL)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			w := rmc.NewWriter()
			w.StructOf(0, func(w *rmc.Writer) {
				w.String(objID)
				w.String(url)
				w.EmptyList()
				formList(w, fields)
				w.Buffer(nil)
			})
			return success(msg, w.Bytes()), true
		}
		if id == 0 {
			id, _ = env.SMM2.LatestPending(ctx, c.PID)
		}
		if id == 0 {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		url, fields, err := env.SMM2Blobs.PostForm(SMM2RelationKey(id, typ), smm2RelationMax, smm2URLTTL)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		env.SMM2.SetRelation(ctx, c.PID, id, typ, u[1])
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(strconv.FormatUint(id, 10))
			w.String(url)
			w.EmptyList()
			formList(w, fields)
			w.Buffer(nil)
		})
		return success(msg, w.Bytes()), true

	case 0x19: // PrepareGetObject(DataStorePrepareGetParam) -> DataStoreReqGetInfo
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		id, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		got, err := env.SMM2.GetCourses(ctx, []uint64{id})
		cr, ok := got[id]
		if err != nil || !ok || cr.Status != SMM2Complete {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		if cr.Owner != c.PID && c.PID != 0 {
			_ = env.SMM2.RecordFetch(ctx, id, c.PID)
			// Proxy: the console asked for the course body to play it. A clear is not
			// reported to the server, so this is the closest signal there is.
			env.Rewards.Event(emit.Event{ID: fmt.Sprintf("smm2:play:%d:%d", id, c.PID), Metric: "maker_courses_played",
				Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)}, Keys: []string{fmt.Sprint(id)}})
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(env.SMM2Blobs.GetURL(SMM2BodyKey(id), smm2URLTTL))
			w.EmptyList()
			w.U32(cr.BodySize)
			w.Buffer(nil)
			w.U64(id)
		})
		return success(msg, w.Bytes()), true

	case 0x04: // DeleteObject(DataStoreDeleteParam{dataId, password})
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		id, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if ok, _ := env.SMM2.DeleteCourse(ctx, c.PID, id); !ok {
			return errorResp(msg, rmc.ResultDataStoreNotFound), true
		}
		return success(msg, nil), true

	case 0x46: // GetCourses(GetCoursesParam{ids, option}) -> (List<CourseInfo>, List<Result>)
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ids, err := readPIDList(p) // List<u64> of data ids
		if err != nil || len(ids) > 200 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		got, err := env.SMM2.GetCourses(ctx, ids)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		foundIDs := make([]uint64, 0, len(got))
		for _, id := range ids {
			if cr, ok := got[id]; ok && cr.Status == SMM2Complete {
				foundIDs = append(foundIDs, id)
			}
		}
		var states map[uint64]SMM2PlayerCourseState
		if len(foundIDs) > 0 && c.PID != 0 {
			states, err = env.SMM2.PlayerCourseStates(ctx, c.PID, foundIDs)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(len(ids))
		n := 0
		for _, id := range ids {
			cr, ok := got[id]
			if !ok || cr.Status != SMM2Complete {
				results.U32(resultNotFoundInList)
				continue
			}
			writeSMM2CourseInfo(list, env, cr, states[cr.DataID])
			results.U32(resultSuccess)
			n++
		}
		w := rmc.NewWriter()
		w.List(n)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x4D, 0x4E: // 77 SearchCoursesBattleMode, 78 SearchCoursesBattleModeByDifficulty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil { // resultOption
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		count, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		q := SMM2Query{RequireBody: true, Random: true, Limit: int(min(max(count, 1), 100))}
		if msg.MethodID == 0x4E {
			diff, err := p.U8()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			if diff <= 3 {
				q.Difficulty = &diff
			}
		}
		var courses []SMM2Course
		if count > 0 {
			courses, _, err = env.SMM2.Search(ctx, q)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			// Fall back to any difficulty if a specific difficulty band is currently empty.
			if len(courses) == 0 && q.Difficulty != nil {
				q.Difficulty = nil
				courses, _, err = env.SMM2.Search(ctx, q)
				if err != nil {
					return errorResp(msg, rmc.ResultSystemError), true
				}
			}
		}
		states, err := smm2CourseStates(ctx, env, c.PID, courses)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		w := rmc.NewWriter()
		w.List(len(courses))
		for _, cr := range courses {
			writeSMM2CourseInfo(w, env, cr, states[cr.DataID])
		}
		return success(msg, w.Bytes()), true

	case 0x52: // 82 SearchCoursesFolloweePostedBy(struct{u32 option, ResultRange}) -> (List<CourseInfo>, bool)
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, rng, err := p.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		off, _ := rng.U32()
		size, _ := rng.U32()
		if c.PID == 0 {
			return smm2CourseList(ctx, env, c.PID, msg, nil, false), true
		}
		lim := int(min(max(size, 1), 100))
		found, total, err := env.SMM2.Search(ctx, SMM2Query{
			FollowerOf: c.PID, Offset: int(min(off, 10000)), Limit: lim, Sort: "newest",
		})
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		return smm2CourseListPaged(ctx, env, c.PID, msg, found, false, int(off), total), true

	case 0x53: // 83 SearchCoursesTermsRanking (Hot Courses) -> (List<CourseInfo>, List<u32>, bool)
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, rng, err := p.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		off, _ := rng.U32()
		size, _ := rng.U32()
		q := SMM2Query{Offset: int(min(off, 10000)), Limit: int(min(max(size, 1), 100)), Sort: "hot"}
		if diff, err := p.U8(); err == nil && diff <= 3 {
			q.Difficulty = &diff
		}
		if p.Remaining() > 0 {
			if rej, err := readU8List(p); err == nil {
				q.RejectRegions = rej
			}
		}
		found, total, err := env.SMM2.Search(ctx, q)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		return smm2CourseListPaged(ctx, env, c.PID, msg, found, true, int(off), total), true

	case 0x54: // 84 SearchCoursesPickUp(struct{u32 option, u32 count, u8 difficulty}) -> List<CourseInfo>
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		count, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		q := SMM2Query{Limit: int(min(max(count, 1), 100)), Sort: "hot"}
		if diff, err := p.U8(); err == nil && diff <= 3 {
			q.Difficulty = &diff
		}
		var courses []SMM2Course
		if count > 0 {
			courses, _, err = env.SMM2.Search(ctx, q)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		states, err := smm2CourseStates(ctx, env, c.PID, courses)
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		w := rmc.NewWriter()
		w.List(len(courses))
		for _, cr := range courses {
			writeSMM2CourseInfo(w, env, cr, states[cr.DataID])
		}
		return success(msg, w.Bytes()), true

	case 0x49, 0x48, 0x4A, 0x47: // Latest, Advanced, PostedBy, PointRanking
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil { // result option
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, rng, err := p.Struct() // ResultRange{offset, size}
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		off, _ := rng.U32()
		size, _ := rng.U32()
		q := SMM2Query{Offset: int(min(off, 10000)), Limit: int(min(max(size, 1), 100)), Sort: "newest"}
		switch msg.MethodID {
		case 0x4A: // PostedBy: owners follow the range
			owners, err := readPIDList(p)
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			q.Owners = owners
			if len(owners) == 0 {
				return smm2CourseList(ctx, env, c.PID, msg, nil, false), true
			}
		case 0x47: // PointRanking: difficulty, rejectRegions
			q.Sort = "popular"
			if diff, err := p.U8(); err == nil && diff <= 3 {
				q.Difficulty = &diff
			}
			if p.Remaining() > 0 {
				if rej, err := readU8List(p); err == nil {
					q.RejectRegions = rej
				}
			}
		case 0x48: // SearchCoursesAdvanced: difficulty, style, theme, tags, rejectRegions, sortType
			if diff, err := p.U8(); err == nil && diff <= 3 {
				q.Difficulty = &diff
			}
			if style, err := p.U8(); err == nil && style <= 4 {
				q.Style = &style
			}
			if theme, err := p.U8(); err == nil && theme <= 9 {
				q.Theme = &theme
			}
			if p.Remaining() > 0 {
				if tags, err := readU8List(p); err == nil {
					q.Tags = tags
				}
			}
			if p.Remaining() > 0 {
				if rej, err := readU8List(p); err == nil {
					q.RejectRegions = rej
				}
			}
			if sortType, err := p.U8(); err == nil {
				switch sortType {
				case 0:
					q.Sort = "popular"
				case 1:
					q.Sort = "newest"
				case 2:
					q.Sort = "clear_rate_asc"
				case 3:
					q.Sort = "clear_rate_desc"
				}
			}
		}
		found, total, err := env.SMM2.Search(ctx, q)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		return smm2CourseListPaged(ctx, env, c.PID, msg, found, msg.MethodID == 0x47, int(off), total), true
	}
	return nil, false
}

func smm2Finish(ctx context.Context, env *Env, owner, id uint64) bool {
	var size uint32
	if n, ok := env.SMM2Blobs.Size(SMM2BodyKey(id)); ok {
		size = uint32(n)
	}
	ok, err := env.SMM2.CompleteCourse(ctx, owner, id, size)
	if err == nil && ok {
		// One course uploaded; the id makes a repeated completion count once.
		env.Rewards.Event(emit.Event{ID: fmt.Sprintf("smm2:upload:%d", id), Metric: "maker_courses_uploaded",
			Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", owner)}, Keys: []string{fmt.Sprint(id)}})
	}
	return err == nil && ok
}

type smm2RatingInfo struct {
	courseID uint64
	rating   uint8
}

func readSMM2RatingInfo(r *rmc.Reader) (smm2RatingInfo, bool) {
	v, p, err := r.Struct()
	if err != nil || v != 0 || p.Remaining() != 11 {
		return smm2RatingInfo{}, false
	}
	courseID, _ := p.U64()
	rating, _ := p.U8()
	_, _ = p.U8() // play mode
	flag, _ := p.U8()
	if rating > 2 || flag > 1 || (rating != 0 && courseID == 0) {
		return smm2RatingInfo{}, false
	}
	return smm2RatingInfo{courseID: courseID, rating: rating}, true
}

// relationType extracts the relation type from PreparePostRelationObjectParam's
// four u32s: u[0] is the relation type (1..5 for course-upload assets, 6..13
// for player play/WR replay blobs, 15 [v3.0.3 @ 0x14f5ab4] and legacy 20..29
// for Super World thumbnails, 40 for Ninji ghosts) and u[1] is the blob size in bytes.
func relationType(u [4]uint32) (uint8, bool) {
	if (u[0] >= 1 && u[0] <= 13) || u[0] == SMM2RelWorldThumbnail || (u[0] >= 20 && u[0] <= 29) || u[0] == 40 {
		return uint8(u[0]), true
	}
	return 0, false
}

func smm2OnLikeRecorded(ctx context.Context, env *Env, courseID, voter uint64) {
	got, err := env.SMM2.GetCourses(ctx, []uint64{courseID})
	if err != nil {
		return
	}
	cr, ok := got[courseID]
	if !ok || cr.Owner == 0 || cr.Owner == voter {
		return
	}
	if env.Rewards != nil {
		env.Rewards.Event(emit.Event{
			ID:     fmt.Sprintf("smm2:like:%d:%d", courseID, voter),
			Metric: "smm2_likes_received",
			Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", cr.Owner)},
		})
	}
	if full, ok := env.SMM2.(SMM2FullBackend); ok {
		_ = full.AddNotification(ctx, SMM2Notification{
			Recipient: cr.Owner, Actor: voter, Course: courseID, Kind: 0,
		})
	}
}

func smm2CourseStates(ctx context.Context, env *Env, caller uint64, cs []SMM2Course) (map[uint64]SMM2PlayerCourseState, error) {
	if caller == 0 || len(cs) == 0 || env.SMM2 == nil {
		return nil, nil
	}
	ids := make([]uint64, 0, len(cs))
	for _, cr := range cs {
		if cr.DataID != 0 {
			ids = append(ids, cr.DataID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return env.SMM2.PlayerCourseStates(ctx, caller, ids)
}

// smm2CourseList answers (List<CourseInfo>, [List<u32> ranks,] Bool).
func smm2CourseList(ctx context.Context, env *Env, caller uint64, msg *rmc.RMCMessage, cs []SMM2Course, ranks bool) []byte {
	return smm2CourseListPaged(ctx, env, caller, msg, cs, ranks, 0, len(cs))
}

func smm2CourseListPaged(ctx context.Context, env *Env, caller uint64, msg *rmc.RMCMessage, cs []SMM2Course, ranks bool, offset, total int) []byte {
	states, err := smm2CourseStates(ctx, env, caller, cs)
	if err != nil {
		return errorResp(msg, rmc.ResultSystemError)
	}
	w := rmc.NewWriter()
	w.List(len(cs))
	for _, cr := range cs {
		writeSMM2CourseInfo(w, env, cr, states[cr.DataID])
	}
	if ranks {
		w.List(len(cs))
		for i := range cs {
			w.U32(uint32(offset + i + 1))
		}
	}
	w.Bool(offset+len(cs) >= total)
	return success(msg, w.Bytes())
}

// writeSMM2CourseInfo writes CourseInfo exactly as datastore_smm2 loads it. The
// result option only selects what a real server fills in; every field is present.
func writeSMM2CourseInfo(w *rmc.Writer, env *Env, cr SMM2Course, st SMM2PlayerCourseState) {
	rel := func(typ uint8, relType uint8, name string) func(w *rmc.Writer) {
		return func(w *rmc.Writer) {
			size, ok := cr.Rel[typ]
			url := ""
			if ok && env.SMM2Blobs != nil {
				url = env.SMM2Blobs.GetURL(SMM2RelationKey(cr.DataID, typ), smm2URLTTL)
			}
			w.String(url)
			w.U8(relType)
			w.U32(size)
			w.Buffer(nil)
			w.String(name)
		}
	}
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(cr.DataID)
		if cr.DataID == 0 {
			w.String("")
		} else {
			// The game inserts the two separators itself.
			w.String(strings.ReplaceAll(SMM2CourseCode(cr.DataID), "-", ""))
		}
		w.U64(cr.Owner)
		w.String(cr.Name)
		w.String(cr.Description)
		w.U8(cr.Style)
		w.U8(cr.Theme)
		w.U64(switchnex.MakeDateTime(cr.Created))
		w.U8(cr.Difficulty)
		w.U8(cr.Tag1)
		w.U8(cr.Tag2)
		w.U8(cr.Unk1)
		w.U32(cr.ClearCondition)
		w.U16(cr.ClearMagnitude)
		w.U16(cr.Unk2)
		w.QBuffer(cr.MetaBlob)
		// play stats: 0 plays, 1 attempts, 2 coop matches, 3 clears, 4 versus matches
		u8u32Map(w, cr.Plays, cr.Attempts, cr.CoopPlays, cr.Clears, cr.VersusPlays)
		u8u32Map(w, cr.Stars, 0, cr.Plays+cr.VersusPlays) // ratings: 0 hearts, 1 boos (kept 0/private), 2 unique+versus
		u8u32Map(w, cr.WeeklyLikes, cr.WeeklyPlays)       // weekly stats
		w.StructOf(0, func(w *rmc.Writer) {               // time stats
			w.U64(cr.FirstClear)
			w.U64(cr.Fastest)
			recordMS := cr.RecordMS
			if recordMS == 0 {
				// SMM2 v3.0.3 (0x1be47b0, 0x12ca110, 0x1b71e70) uses 0xFFFFFFFF for no WR;
				// 0 renders as 00:00.000 and breaks unsigned clear_ms < record_ms checks.
				recordMS = math.MaxUint32
			}
			w.U32(recordMS)
			w.U32(cr.UploadTimeMS)
		})
		u8u32Map(w, cr.Comments) // comment stats: 0 comments
		var playStatus, ratingStatus uint8
		if cr.DataID != 0 {
			switch {
			case st.Cleared:
				playStatus = 3
			case st.Played:
				playStatus = 2
			}
			switch {
			case st.Voted && st.Liked:
				ratingStatus = 3
			case st.Voted:
				ratingStatus = 4
			case st.Played:
				ratingStatus = 2
			default:
				ratingStatus = 1
			}
		}
		w.U8(playStatus)
		w.U8(ratingStatus)
		w.U8(playStatus)   // multiplayer play status (v3.0.3 0x14db118 takes max of solo & multiplayer)
		w.U8(ratingStatus) // multiplayer rating status (v3.0.3 0x1505ac0 requires 1 or 2 to enable Like/Boo)
		w.StructOf(0, rel(SMM2RelOneScreen, 2, fmt.Sprintf("%d_one_screen.jpg", cr.DataID)))
		w.StructOf(0, rel(SMM2RelEntire, 3, fmt.Sprintf("%d_entire.jpg", cr.DataID)))
	})
}

// GetUserOrCourse always returns UserInfo followed by CourseInfo. The
// non-matching structure has a zero ID. Confirm this convention on hardware.
func lookupSMM2(ctx context.Context, env *Env, caller uint64, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	_, p, err := r.Struct()
	if err != nil || r.Remaining() != 0 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	code, err := p.String()
	// Both option masks are u32. As in GetUsers and GetCourses we return all fields.
	if err != nil || p.Remaining() != 8 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	if len(code) == 11 && code[3] == '-' && code[7] == '-' {
		code = code[:3] + code[4:7] + code[8:]
	}
	if len(code) != 9 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	code = strings.ToUpper(code)
	for _, ch := range code {
		if !strings.ContainsRune(makerCodeAlphabet, ch) {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
	}
	w := rmc.NewWriter()
	// A random maker code can pass the course checksum. Prefer a published
	// course, then consult the maker index even on a checksum match.
	if id, valid := SMM2ParseCourseCode(code); valid && id != 0 {
		courses, err := env.SMM2.GetCourses(ctx, []uint64{id})
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError)
		}
		if cr, ok := courses[id]; ok && cr.Status == SMM2Complete {
			var st SMM2PlayerCourseState
			if caller != 0 {
				states, err := env.SMM2.PlayerCourseStates(ctx, caller, []uint64{id})
				if err != nil {
					return errorResp(msg, rmc.ResultSystemError)
				}
				st = states[id]
			}
			writeSMM2UserInfo(w, 0, &smm2User{}, 0)
			writeSMM2CourseInfo(w, env, cr, st)
			return success(msg, w.Bytes())
		}
	}
	maker, ok, err := env.SMM2.MakerByCode(ctx, code)
	if err != nil {
		return errorResp(msg, rmc.ResultSystemError)
	}
	if !ok {
		return errorResp(msg, rmc.ResultDataStoreNotFound)
	}
	u, ok, err := env.SMM2.GetUser(ctx, maker.PID)
	if err != nil {
		return errorResp(msg, rmc.ResultSystemError)
	}
	if !ok {
		return errorResp(msg, rmc.ResultDataStoreNotFound)
	}
	writeSMM2UserInfo(w, maker.PID, env.withAccountName(maker.PID, u), uint32(maker.Courses))
	writeSMM2CourseInfo(w, env, SMM2Course{}, SMM2PlayerCourseState{})
	return success(msg, w.Bytes())
}

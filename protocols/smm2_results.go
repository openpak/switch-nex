package protocols

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	emit "github.com/openpak/rewards-emit"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

type SMM2Result struct {
	Course, Player    uint64
	Key               [32]byte
	Attempts, ClearMS uint32
}

// SMM2PlayerCourseState is one caller's play and vote status for a course.
type SMM2PlayerCourseState struct {
	Played  bool
	Cleared bool
	Voted   bool
	Liked   bool
}

const smm2ReplayIDMax = 256

var ErrInvalidSMM2Result = errors.New("invalid or ineligible course result")

// Connection IDs restart with the server. Scope retry keys to this process
// so a new session can legitimately report the same course and time.
var smm2RunID = func() (id [16]byte) { rand.Read(id[:]); return }()

type parsedPlayResult struct {
	courseID   uint64
	attempts   uint32
	ms         uint32
	cleared    uint8
	hasDeath   bool
	deathX     uint16
	deathY     uint16
	isSubworld bool
}

func parseSMM2PlayResult(r *rmc.Reader) (parsedPlayResult, bool) {
	version, p, err := r.Struct()
	if err != nil || version > 1 {
		return parsedPlayResult{}, false
	}
	var out parsedPlayResult
	if out.courseID, err = p.U64(); err != nil {
		return parsedPlayResult{}, false
	}
	if out.attempts, err = p.U32(); err != nil {
		return parsedPlayResult{}, false
	}
	if out.ms, err = p.U32(); err != nil {
		return parsedPlayResult{}, false
	}
	if out.cleared, err = p.U8(); err != nil {
		return parsedPlayResult{}, false
	}
	// DeathPositionInfo (13 bytes): u64 data_id, u16 x, u16 y, bool is_subworld.
	v, pos, err := p.Struct()
	if err != nil || v != 0 || pos.Remaining() != 13 {
		return parsedPlayResult{}, false
	}
	other, _ := pos.U64()
	dx, _ := pos.U16()
	dy, _ := pos.U16()
	subw, _ := pos.Bool()
	if other != 0 && other != out.courseID {
		return parsedPlayResult{}, false
	}
	if other != 0 {
		out.hasDeath = true
		out.deathX, out.deathY, out.isSubworld = dx, dy, subw
	}
	replay1, err := p.String()
	if err != nil || len(replay1) > smm2ReplayIDMax {
		return parsedPlayResult{}, false
	}
	if _, err = p.U32(); err != nil {
		return parsedPlayResult{}, false
	}
	flag, err := p.U8()
	if err != nil || flag > 1 {
		return parsedPlayResult{}, false
	}
	if version >= 1 {
		replay2, err := p.String()
		if err != nil || len(replay2) > smm2ReplayIDMax {
			return parsedPlayResult{}, false
		}
	}
	if p.Remaining() != 0 || out.courseID == 0 || out.attempts > math.MaxUint16 {
		return parsedPlayResult{}, false
	}
	return out, true
}

func parseSMM2AccumulatedResult(r *rmc.Reader) (parsedPlayResult, bool) {
	version, p, err := r.Struct()
	if err != nil || version > 1 {
		return parsedPlayResult{}, false
	}
	var out parsedPlayResult
	if out.courseID, err = p.U64(); err != nil {
		return parsedPlayResult{}, false
	}
	if out.attempts, err = p.U32(); err != nil {
		return parsedPlayResult{}, false
	}
	if _, err = p.U32(); err != nil { // deaths/tries
		return parsedPlayResult{}, false
	}
	if out.ms, err = p.U32(); err != nil {
		return parsedPlayResult{}, false
	}
	if out.cleared, err = p.U8(); err != nil {
		return parsedPlayResult{}, false
	}
	v, pos, err := p.Struct()
	if err != nil || v != 0 || pos.Remaining() != 13 {
		return parsedPlayResult{}, false
	}
	other, _ := pos.U64()
	dx, _ := pos.U16()
	dy, _ := pos.U16()
	subw, _ := pos.Bool()
	if other != 0 && other != out.courseID {
		return parsedPlayResult{}, false
	}
	if other != 0 {
		out.hasDeath = true
		out.deathX, out.deathY, out.isSubworld = dx, dy, subw
	}
	replay1, err := p.String()
	if err != nil || len(replay1) > smm2ReplayIDMax {
		return parsedPlayResult{}, false
	}
	if _, err = p.U32(); err != nil {
		return parsedPlayResult{}, false
	}
	if _, err = p.Bool(); err != nil {
		return parsedPlayResult{}, false
	}
	if version >= 1 {
		if _, err = p.String(); err != nil {
			return parsedPlayResult{}, false
		}
	}
	if p.Remaining() != 0 || out.courseID == 0 || out.attempts > math.MaxUint16 {
		return parsedPlayResult{}, false
	}
	return out, true
}

func recordParsedPlayResult(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, pr parsedPlayResult, idx uint32) (bool, uint32) {
	if c.PID == 0 {
		return false, rmc.ResultInvalidArgument
	}
	ms := pr.ms
	switch {
	case (pr.cleared == 0 || pr.cleared == 2) && ms == math.MaxUint32:
		if pr.attempts == 0 {
			return true, 0
		}
		ms = 0
	case pr.cleared == 1 && pr.attempts > 0 && ms > 0 && ms < math.MaxInt32:
	default:
		return false, rmc.ResultInvalidArgument
	}
	var event [28]byte
	copy(event[:], smm2RunID[:])
	binary.LittleEndian.PutUint32(event[16:], c.ID)
	binary.LittleEndian.PutUint32(event[20:], msg.CallID)
	binary.LittleEndian.PutUint32(event[24:], idx)
	res := SMM2Result{Course: pr.courseID, Player: c.PID, Attempts: pr.attempts, ClearMS: ms, Key: sha256.Sum256(event[:])}

	if full, ok := env.SMM2.(SMM2FullBackend); ok {
		if pr.hasDeath {
			_ = full.RecordDeath(ctx, SMM2DeathPosition{
				Course: pr.courseID, X: pr.deathX, Y: pr.deathY, IsSubworld: pr.isSubworld,
			})
		}
		out, err := full.RecordResultDetailed(ctx, res)
		if err != nil && !errors.Is(err, ErrInvalidSMM2Result) {
			return false, rmc.ResultSystemError
		}
		if out.Recorded && ms > 0 {
			subj := fmt.Sprintf("%016x", c.PID)
			env.Rewards.Event(emit.Event{
				ID:     fmt.Sprintf("smm2:clear:%d:%d", pr.courseID, c.PID),
				Metric: "maker_courses_cleared",
				Player: &emit.Identity{Namespace: "switch", Subject: subj},
				Keys:   []string{fmt.Sprint(pr.courseID)},
			})
			if out.IsFirstClear {
				env.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smm2:fc:%d:%d", pr.courseID, c.PID),
					Metric: "smm2_first_clears",
					Player: &emit.Identity{Namespace: "switch", Subject: subj},
					Keys:   []string{fmt.Sprint(pr.courseID)},
				})
				_ = full.AddNotification(ctx, SMM2Notification{
					Recipient: out.CourseOwner, Actor: c.PID, Course: pr.courseID, Kind: 2,
				})
			}
			if out.IsWorldRecord {
				env.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smm2:wr:%d:%d:%d", pr.courseID, c.PID, ms),
					Metric: "smm2_world_records",
					Player: &emit.Identity{Namespace: "switch", Subject: subj},
				})
				_ = full.AddNotification(ctx, SMM2Notification{
					Recipient: out.CourseOwner, Actor: c.PID, Course: pr.courseID, Kind: 3,
				})
			}
		}
		return true, 0
	}

	_, err := env.SMM2.RecordResult(ctx, res)
	if err != nil && !errors.Is(err, ErrInvalidSMM2Result) {
		return false, rmc.ResultSystemError
	}
	return true, 0
}

func smm2PostResult(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	pr, ok := parseSMM2PlayResult(r)
	if !ok || r.Remaining() != 0 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	if ok, code := recordParsedPlayResult(ctx, env, c, msg, pr, 0); !ok {
		return errorResp(msg, code)
	}
	return success(msg, nil)
}

func smm2PostResultsBatch(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, accumulated bool) []byte {
	r := rmc.NewReader(msg.Body)
	n, err := r.ListHeader()
	if err != nil || n > 100 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	items := make([]parsedPlayResult, 0, n)
	for range n {
		var (
			pr parsedPlayResult
			ok bool
		)
		if accumulated {
			pr, ok = parseSMM2AccumulatedResult(r)
		} else {
			pr, ok = parseSMM2PlayResult(r)
		}
		if !ok {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		items = append(items, pr)
	}
	if r.Remaining() != 0 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	for i, pr := range items {
		if ok, code := recordParsedPlayResult(ctx, env, c, msg, pr, uint32(i)); !ok {
			return errorResp(msg, code)
		}
	}
	return success(msg, nil)
}

package protocols

import (
	"context"

	"github.com/openpak/switch-nex/rmc"
)

type SMM2History uint32

const (
	SMM2Liked      SMM2History = 0x4B
	SMM2Played     SMM2History = 0x4C
	SMM2FirstClear SMM2History = 0x50
	SMM2BestTime   SMM2History = 0x51
)

// Likes and plays use (option, count, PID) and a bare course list.
// Record lists use (PID, option, ResultRange) and a trailing boolean.
func smm2History(ctx context.Context, env *Env, caller uint64, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	invalid := func() []byte { return errorResp(msg, rmc.ResultInvalidArgument) }
	_, p, err := r.Struct()
	if err != nil || r.Remaining() != 0 {
		return invalid()
	}
	kind := SMM2History(msg.MethodID)
	personal := kind == SMM2Liked || kind == SMM2Played
	var pid uint64
	var offset, count uint32
	if personal {
		if p.Remaining() != 16 {
			return invalid()
		}
		_, _ = p.U32()
		count, _ = p.U32()
		pid, _ = p.U64()
	} else {
		pid, err = p.U64()
		if err != nil {
			return invalid()
		}
		if _, err = p.U32(); err != nil {
			return invalid()
		}
		_, rng, err := p.Struct()
		if err != nil || p.Remaining() != 0 || rng.Remaining() != 8 {
			return invalid()
		}
		offset, _ = rng.U32()
		count, _ = rng.U32()
	}
	if pid == 0 {
		pid = caller
	}
	var courses []SMM2Course
	// Do not publish another player's personal history through a profile lookup.
	if pid != 0 && count != 0 && (!personal || pid == caller) {
		courses, err = env.SMM2.History(ctx, kind, pid, int(offset), int(min(count, 100)))
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError)
		}
	}
	if !personal {
		return smm2CourseList(ctx, env, caller, msg, courses, false)
	}
	states, err := smm2CourseStates(ctx, env, caller, courses)
	if err != nil {
		return errorResp(msg, rmc.ResultSystemError)
	}
	w := rmc.NewWriter()
	w.List(len(courses))
	for _, course := range courses {
		writeSMM2CourseInfo(w, env, course, states[course.DataID])
	}
	return success(msg, w.Bytes())
}

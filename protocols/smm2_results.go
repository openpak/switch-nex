package protocols

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"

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

func smm2PostResult(ctx context.Context, store SMM2Backend, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	invalid := func() []byte { return errorResp(msg, rmc.ResultInvalidArgument) }
	r := rmc.NewReader(msg.Body)
	version, p, err := r.Struct()
	if err != nil || version > 1 || r.Remaining() != 0 {
		return invalid()
	}
	id, err := p.U64()
	if err != nil {
		return invalid()
	}
	attempts, err := p.U32()
	if err != nil {
		return invalid()
	}
	ms, err := p.U32()
	if err != nil {
		return invalid()
	}
	cleared, err := p.U8()
	if err != nil {
		return invalid()
	}
	// 3.0.3 may omit the position (zero ID) when no death is reported.
	v, pos, err := p.Struct()
	if err != nil || v != 0 || pos.Remaining() != 13 {
		return invalid()
	}
	other, _ := pos.U64()
	// Replay relation IDs uploaded via PreparePostRelationObject before
	// PostPlayResult (empty on ordinary runs, non-empty on WR/clear replays).
	replay1, err := p.String()
	if err != nil || len(replay1) > smm2ReplayIDMax {
		return invalid()
	}
	if _, err = p.U32(); err != nil {
		return invalid()
	}
	flag, err := p.U8()
	if err != nil || flag > 1 {
		return invalid()
	}
	if version >= 1 {
		replay2, err := p.String()
		if err != nil || len(replay2) > smm2ReplayIDMax {
			return invalid()
		}
	}
	if p.Remaining() != 0 || id == 0 || (other != 0 && id != other) || c.PID == 0 || attempts > math.MaxUint16 {
		return invalid()
	}
	switch {
	case (cleared == 0 || cleared == 2) && ms == math.MaxUint32:
		// Pause-menu rating before a death sends attempts=0, cleared=0 or 2.
		// Acknowledge without counting a play until the player exits or clears.
		if attempts == 0 {
			return success(msg, nil)
		}
		ms = 0
	case cleared == 1 && attempts > 0 && ms > 0 && ms < math.MaxInt32:
	default:
		return invalid()
	}
	var event [24]byte
	copy(event[:], smm2RunID[:])
	binary.LittleEndian.PutUint32(event[16:], c.ID)
	binary.LittleEndian.PutUint32(event[20:], msg.CallID)
	_, err = store.RecordResult(ctx, SMM2Result{Course: id, Player: c.PID, Attempts: attempts, ClearMS: ms, Key: sha256.Sum256(event[:])})
	// Playing one's own course or finishing after deletion must still allow exit.
	if err != nil && !errors.Is(err, ErrInvalidSMM2Result) {
		return errorResp(msg, rmc.ResultSystemError)
	}
	return success(msg, nil)
}

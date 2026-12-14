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

var ErrInvalidSMM2Result = errors.New("invalid or ineligible course result")

// Connection IDs restart with the server. Scope retry keys to this process
// so a new session can legitimately report the same course and time.
var smm2RunID = func() (id [16]byte) { rand.Read(id[:]); return }()

func smm2PostResult(ctx context.Context, store SMM2Backend, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	invalid := func() []byte { return errorResp(msg, rmc.ResultInvalidArgument) }
	r := rmc.NewReader(msg.Body)
	version, p, err := r.Struct()
	if err != nil || version != 1 || p.Remaining() != 46 || r.Remaining() != 0 {
		return invalid()
	}
	id, _ := p.U64()
	attempts, _ := p.U32()
	ms, _ := p.U32()
	cleared, _ := p.U8()
	// 3.0.3 may omit the position (zero ID) when no death is reported.
	v, pos, err := p.Struct()
	if err != nil || v != 0 || pos.Remaining() != 13 {
		return invalid()
	}
	other, _ := pos.U64()
	// The final 11 bytes are opaque flags and play metadata.
	if p.Remaining() != 11 || id == 0 || (other != 0 && id != other) || c.PID == 0 || attempts == 0 || attempts > math.MaxUint16 {
		return invalid()
	}
	switch {
	case cleared == 0 && ms == math.MaxUint32:
		ms = 0
	case cleared == 1 && ms > 0 && ms < math.MaxInt32:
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

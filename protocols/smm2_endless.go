package protocols

import (
	"context"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

var smm2InitialLives = [...]uint8{5, 5, 15, 30}

type smm2Run struct {
	difficulty, lives uint8
	score             uint32
	started           uint64
	course            uint64
}

func newSMM2Run(d uint8) smm2Run {
	return smm2Run{difficulty: d, lives: smm2InitialLives[d], started: switchnex.MakeDateTime(time.Now().UTC())}
}

// The game reads the starting life counter from the last byte of each
// status entry. A missing difficulty displays zero lives on the map.
func smm2Status(runs []smm2Run) []byte {
	now := switchnex.MakeDateTime(time.Now().UTC())
	w := rmc.NewWriter()
	w.StructOf(0, func(p *rmc.Writer) {
		p.List(len(runs))
		for _, run := range runs {
			p.U8(run.difficulty)
			p.StructOf(0, func(q *rmc.Writer) {
				q.U8(run.difficulty)
				q.U8(run.lives)
				q.U32(run.score)
				q.U64(run.started)
				q.U64(now)
				q.U8(0)
				q.U8(smm2InitialLives[run.difficulty])
			})
		}
		p.List(len(runs))
		for _, run := range runs {
			p.U8(run.difficulty)
			p.StructOf(0, func(q *rmc.Writer) { q.U8(run.difficulty); q.U32(run.score) })
		}
	})
	return w.Bytes()
}

// EndSMM2Run releases unranked state when the secure connection closes.
func (env *Env) EndSMM2Run(c *prudplite.Connection) {
	env.smm2.mu.Lock()
	defer env.smm2.mu.Unlock()
	delete(env.smm2.runs, c)
}

func smm2Endless(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	invalid := func() []byte { return errorResp(msg, rmc.ResultInvalidArgument) }
	if msg.MethodID == 108 {
		if r.Remaining() != 0 {
			return invalid()
		}
		runs := make([]smm2Run, len(smm2InitialLives))
		for d := range runs {
			runs[d] = newSMM2Run(uint8(d))
		}
		return success(msg, smm2Status(runs))
	}
	if msg.MethodID == 116 {
		d, err := r.U8()
		if err != nil || d > 3 || r.Remaining() != 0 {
			return invalid()
		}
		w := rmc.NewWriter()
		// Method 116 is a bare rank. A v0 header with length 16 displays as 4096.
		w.U32(0)
		return success(msg, w.Bytes())
	}
	v, p, err := r.Struct()
	if err != nil || v != 0 || r.Remaining() != 0 {
		return invalid()
	}
	d, err := p.U8()
	if err != nil || d > 3 {
		return invalid()
	}
	var id uint64
	var earned uint8
	switch msg.MethodID {
	case 109, 113, 114:
		if p.Remaining() != 0 {
			return invalid()
		}
	case 110, 111, 112:
		id, err = p.U64()
		if err != nil || id == 0 || p.Remaining() != map[uint32]int{110: 0, 111: 8, 112: 2}[msg.MethodID] {
			return invalid()
		}
		if msg.MethodID == 111 {
			earned, _ = p.U8()
			if earned > 3 {
				return invalid()
			}
		}
		if msg.MethodID == 110 {
			courses, err := env.SMM2.GetCourses(ctx, []uint64{id})
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			course, ok := courses[id]
			if !ok || course.Status != SMM2Complete || course.BodySize == 0 || course.Difficulty != d || course.Owner == c.PID {
				return errorResp(msg, rmc.ResultDataStoreNotFound)
			}
		}
	}
	s := &env.smm2
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs == nil {
		s.runs = make(map[*prudplite.Connection]*smm2Run)
	}
	run := s.runs[c]
	if msg.MethodID == 109 || msg.MethodID == 110 && (run == nil || run.difficulty != d) {
		fresh := newSMM2Run(d)
		run = &fresh
		s.runs[c] = run
	}
	if run == nil || run.difficulty != d {
		return invalid()
	}
	switch msg.MethodID {
	case 109:
		return success(msg, nil)
	case 110:
		// A death or Start Over repeats Start without a preceding skip or clear.
		if run.course == id && run.lives > 1 {
			run.lives--
		}
		run.course = id
	case 111, 112:
		if run.course != id {
			return invalid()
		}
		run.lives = min(uint8(99), run.lives+earned)
		run.course = 0
		if msg.MethodID == 111 {
			run.score++
		}
	case 113, 114:
		delete(s.runs, c)
	}
	// An active course receives a single play record, not the menu maps.
	w := rmc.NewWriter()
	w.StructOf(0, func(p *rmc.Writer) { p.U8(run.lives); p.U32(run.score) })
	return success(msg, w.Bytes())
}

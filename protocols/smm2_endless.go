package protocols

import (
	"context"
	"fmt"
	"time"

	emit "github.com/openpak/rewards-emit"
	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

var smm2InitialLives = [...]uint8{5, 5, 15, 30}

const smm2MaxEndlessPlayInfo = 48

type smm2Run struct {
	difficulty, lives uint8
	score             uint32
	started           uint64
	course            uint64
}

func newSMM2Run(d uint8) smm2Run {
	return smm2Run{difficulty: d, lives: smm2InitialLives[d], started: switchnex.MakeDateTime(time.Now().UTC())}
}

// smm2RunResumable reports whether run has saved progress SMM2's Endless menu
// (0x1a26850) can resume with Continue / Start Over.
func smm2RunResumable(run SMM2EndlessRun) bool {
	return (run.State == 1 || run.State == 2) && run.Lives > 0 && (run.Score > 0 || len(run.PlayHistory) > 0)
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
				q.U8(0) // modeState: 0=idle
				q.U8(0) // coins
				q.U32(0)
				q.U64(run.started)
				q.U64(now)
				q.U8(0)
				q.U8(smm2InitialLives[run.difficulty])
			})
		}
		p.EmptyList()
	})
	return w.Bytes()
}

func smm2StatusDurable(st SMM2EndlessStatus) []byte {
	// Verified from SMM2 v3.0.3 @ 0x5e7680 -> 0x5ec980 (0x5ecdf0) + 0x5ecb90 (0x5ed160),
	// unpacked at 0x14ec2d0 -> 0x1520fd0 and consumed by 0x1a26850 / 0x172fd20:
	// Struct(v0) {
	//   Map<u8 diff, Struct(v0){ u8 modeState, u8 coins, u32 points, u64 started, u64 updated, u8 activeLives, u8 initLives }>
	//   Map<u8 diff, Struct(v0){ u8 lives, u32 score }> // present only for active/suspended runs
	// }
	// modeState: 0=idle/none, 1=playing (client overwrites lives with activeLives), 2=suspended, 3=finished.
	resumable := make([]uint8, 0, 4)
	for d := range 4 {
		if smm2RunResumable(st.Runs[d]) {
			resumable = append(resumable, uint8(d))
		}
	}
	w := rmc.NewWriter()
	w.StructOf(0, func(p *rmc.Writer) {
		p.List(4)
		for d := range 4 {
			run := st.Runs[d]
			var modeState, coins, activeLives uint8
			var points uint32
			if smm2RunResumable(run) {
				modeState = run.State // 1=playing, 2=suspended
				coins = run.Coins
				points = run.Points
				activeLives = run.Lives
			}
			p.U8(uint8(d))
			p.StructOf(0, func(q *rmc.Writer) {
				q.U8(modeState)
				q.U8(coins)
				q.U32(points)
				q.U64(switchnex.MakeDateTime(run.Started))
				q.U64(switchnex.MakeDateTime(run.Updated))
				q.U8(activeLives)
				q.U8(smm2InitialLives[d])
			})
		}
		p.List(len(resumable))
		for _, d := range resumable {
			run := st.Runs[d]
			p.U8(d)
			p.StructOf(0, func(q *rmc.Writer) {
				q.U8(run.Lives)
				q.U32(run.Score)
			})
		}
	})
	return w.Bytes()
}

func smm2EndlessPlayInfo(ctx context.Context, env *Env, st SMM2EndlessStatus) ([]byte, error) {
	// Verified from SMM2 v3.0.3 @ 0x5ec430 -> 0x5ec580 -> 0x607bd0 -> 0x5ec1b0,
	// unpacked at 0x14ed750 -> 0x1521950, appended on clear at 0x1521760, and rendered at 0x1a26850:
	// Struct(v0) { Map<u8 difficulty, List<Struct(v0){ u64 courseID, u8 status, u32 courseIndex, u8 style, u8 theme }>> }
	// status: 0=cleared (verified @ 0x1521760); courseIndex is 1-based ((courseIndex - 1) % 32 on the map).
	// 0x1a26850 requires a non-empty list (last courseIndex > 0) for a difficulty to offer Continue.
	type diffEntries struct {
		difficulty uint8
		items      []SMM2EndlessPlayEntry
	}
	var fallbackIDs []uint64
	for d := range 4 {
		run := st.Runs[d]
		if !smm2RunResumable(run) || len(run.PlayHistory) > 0 {
			continue
		}
		for _, cid := range run.PlayedCourses {
			if cid != 0 {
				fallbackIDs = append(fallbackIDs, cid)
			}
		}
		if run.ActiveCourse != 0 {
			fallbackIDs = append(fallbackIDs, run.ActiveCourse)
		}
	}
	var fallbackCourses map[uint64]SMM2Course
	if len(fallbackIDs) > 0 && env.SMM2 != nil {
		var err error
		fallbackCourses, err = env.SMM2.GetCourses(ctx, fallbackIDs)
		if err != nil {
			return nil, err
		}
	}
	out := make([]diffEntries, 0, 4)
	for d := range 4 {
		run := st.Runs[d]
		if !smm2RunResumable(run) {
			continue
		}
		items := run.PlayHistory
		if len(items) == 0 && run.Score > 0 {
			// Synthesize a minimal trail from legacy played_courses so pre-migration runs can resume.
			n := min(int(run.Score), smm2MaxEndlessPlayInfo)
			startIdx := uint32(int(run.Score) - n + 1)
			items = make([]SMM2EndlessPlayEntry, 0, n)
			ids := run.PlayedCourses
			if len(ids) > n {
				ids = ids[len(ids)-n:]
			}
			for i := range n {
				var cid uint64
				if i < len(ids) {
					cid = ids[i]
				} else if run.ActiveCourse != 0 {
					cid = run.ActiveCourse
				}
				var style, theme uint8
				if cr, ok := fallbackCourses[cid]; ok {
					style, theme = cr.Style, cr.Theme
				}
				items = append(items, SMM2EndlessPlayEntry{
					CourseID:    cid,
					Status:      0,
					CourseIndex: startIdx + uint32(i),
					Style:       style,
					Theme:       theme,
				})
			}
		}
		if len(items) > smm2MaxEndlessPlayInfo {
			items = items[len(items)-smm2MaxEndlessPlayInfo:]
		}
		if len(items) > 0 {
			out = append(out, diffEntries{difficulty: uint8(d), items: items})
		}
	}
	w := rmc.NewWriter()
	w.StructOf(0, func(p *rmc.Writer) {
		p.List(len(out))
		for _, de := range out {
			p.U8(de.difficulty)
			p.List(len(de.items))
			for _, e := range de.items {
				p.StructOf(0, func(el *rmc.Writer) {
					el.U64(e.CourseID)
					el.U8(e.Status)
					el.U32(e.CourseIndex)
					el.U8(e.Style)
					el.U8(e.Theme)
				})
			}
		}
	})
	return w.Bytes(), nil
}

// EndSMM2Run releases connection-local state when the secure connection closes.
// Durable runs in Postgres remain preserved so players can resume them later.
func (env *Env) EndSMM2Run(c *prudplite.Connection) {
	env.smm2.mu.Lock()
	defer env.smm2.mu.Unlock()
	delete(env.smm2.runs, c)
}

func smm2Endless(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	invalid := func() []byte { return errorResp(msg, rmc.ResultInvalidArgument) }
	full, hasFull := env.SMM2.(SMM2FullBackend)

	if msg.MethodID == 108 { // GetEndlessModeStatus
		if r.Remaining() != 0 {
			return invalid()
		}
		if hasFull && c.PID != 0 {
			st, err := full.GetEndlessStatus(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			return success(msg, smm2StatusDurable(st))
		}
		runs := make([]smm2Run, len(smm2InitialLives))
		for d := range runs {
			runs[d] = newSMM2Run(uint8(d))
		}
		return success(msg, smm2Status(runs))
	}

	if msg.MethodID == 115 { // GetEndlessModePlayInfo
		if r.Remaining() != 0 {
			return invalid()
		}
		if hasFull && c.PID != 0 {
			st, err := full.GetEndlessStatus(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			body, err := smm2EndlessPlayInfo(ctx, env, st)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			return success(msg, body)
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) { p.EmptyList() })
		return success(msg, w.Bytes())
	}

	if msg.MethodID == 116 { // GetEndlessModeRank
		d, err := r.U8()
		if err != nil || d > 3 || r.Remaining() != 0 {
			return invalid()
		}
		var rank uint32
		if hasFull && c.PID != 0 {
			rank, err = full.GetEndlessRank(ctx, c.PID, d)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
		}
		w := rmc.NewWriter()
		// Method 116 is a bare u32 rank.
		w.U32(rank)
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
	var (
		id                    uint64
		earned, coins         uint8
		points                uint32
		courseStyle, crsTheme uint8
	)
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
			// DominateEndlessModeCourseParam (verified in SMM2 v3.0.3 @ 0x5ebdb0 / 0x12c7bf0):
			// u8 difficulty, u64 courseID, u8 livesEarned, u8 coins, u32 points, u8 style, u8 theme.
			earned, _ = p.U8()
			coins, _ = p.U8()
			points, _ = p.U32()
			courseStyle, _ = p.U8()
			crsTheme, _ = p.U8()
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
			// Do not reject on course.Difficulty != d: a course's auto-recalculated
			// difficulty can shift between SearchCoursesEndlessMode/SuspendEndless
			// and StartEndlessModeCourse.
			if !ok || course.Status != SMM2Complete || course.BodySize == 0 || course.Owner == c.PID {
				return errorResp(msg, rmc.ResultDataStoreNotFound)
			}
		}
	}

	if hasFull && c.PID != 0 {
		switch msg.MethodID {
		case 109: // InitEndlessMode
			if _, err := full.InitEndless(ctx, c.PID, d); err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			return success(msg, nil)
		case 110: // StartEndlessModeCourse -> EndlessModePlayRecord{u8 lives, u32 score}
			run, err := full.StartEndlessCourse(ctx, c.PID, d, id)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			w := rmc.NewWriter()
			w.StructOf(0, func(p *rmc.Writer) { p.U8(run.Lives); p.U32(run.Score) })
			return success(msg, w.Bytes())
		case 111: // DominateEndlessModeCourse -> EndlessModePlayRecord{u8 lives, u32 score}
			run, err := full.DominateEndlessCourse(ctx, c.PID, d, id, earned, coins, points, courseStyle, crsTheme)
			if err != nil {
				if err == ErrInvalidSMM2Result {
					return invalid()
				}
				return errorResp(msg, rmc.ResultSystemError)
			}
			env.Rewards.Event(emit.Event{
				ID:     fmt.Sprintf("smm2:endless:%d:%d:%d:%d", c.PID, d, id, run.Score),
				Metric: "smm2_endless_clears",
				Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)},
			})
			w := rmc.NewWriter()
			w.StructOf(0, func(p *rmc.Writer) { p.U8(run.Lives); p.U32(run.Score) })
			return success(msg, w.Bytes())
		case 112: // PassEndlessModeCourse -> empty
			if _, err := full.PassEndlessCourse(ctx, c.PID, d, id); err != nil {
				if err == ErrInvalidSMM2Result {
					return invalid()
				}
				return errorResp(msg, rmc.ResultSystemError)
			}
			return success(msg, nil)
		case 113: // SuspendEndlessMode -> empty (preserves durable run for resume)
			if err := full.SuspendEndless(ctx, c.PID, d); err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			return success(msg, nil)
		case 114: // FinishEndlessMode -> empty (saves high score, ends run)
			if err := full.FinishEndless(ctx, c.PID, d); err != nil {
				return errorResp(msg, rmc.ResultSystemError)
			}
			return success(msg, nil)
		}
	}

	// Fallback for non-durable test backends (memBackend).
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
	w := rmc.NewWriter()
	w.StructOf(0, func(p *rmc.Writer) { p.U8(run.lives); p.U32(run.score) })
	return success(msg, w.Bytes())
}

package protocols

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	emit "github.com/openpak/rewards-emit"
	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func writeEventThumbnail(w *rmc.Writer, env *Env, course uint64, typ uint8, size uint32) {
	w.StructOf(0, func(w *rmc.Writer) {
		url := ""
		fn := ""
		if size > 0 && env.SMM2Blobs != nil {
			url = env.SMM2Blobs.GetURL(SMM2EventThumbKey(course, typ), smm2URLTTL)
			fn = fmt.Sprintf("%d_thumb_%d.jpg", course, typ)
		}
		w.String(url)
		w.EmptyList() // headers
		w.U32(size)
		w.Buffer(nil) // root_ca_cert
		w.String(fn)
	})
}

func writeEventCourseInfo(w *rmc.Writer, env *Env, ec SMM2EventCourse) {
	w.StructOf(1, func(w *rmc.Writer) {
		w.U64(ec.DataID)
		w.String(ec.Name)
		w.String(ec.Description)
		w.U8(ec.Style)
		w.U8(ec.Theme)
		w.Bool(ec.PersonalBestMS > 0) // cleared flag
		w.Bool(ec.Active)
		w.U64(switchnex.MakeDateTime(ec.StartTime))
		// DataStoreReqGetInfo for event course body
		w.StructOf(0, func(g *rmc.Writer) {
			url := ""
			if env.SMM2Blobs != nil && ec.BodySize > 0 {
				url = env.SMM2Blobs.GetURL(SMM2EventBodyKey(ec.DataID), smm2URLTTL)
			}
			g.String(url)
			g.EmptyList()
			g.U32(ec.BodySize)
			g.Buffer(nil)
			g.U64(ec.DataID)
		})
		u8u32Map(w, ec.Plays, ec.Clears, 0)
		w.StructOf(0, func(u *rmc.Writer) { u.U64(0); u.U32(0) }) // UnknownStruct6
		w.U8(0)
		writeEventThumbnail(w, env, ec.DataID, 1, ec.OneScreenSize)
		writeEventThumbnail(w, env, ec.DataID, 2, ec.EntireSize)
		// Revision 1 fields (Ninji Speedruns)
		w.U64(switchnex.MakeDateTime(ec.EndTime))
		w.U8(0)
		w.U32(ec.ClearCondition)
		w.U16(ec.ClearMagnitude)
		w.U16(0)
		bestMS := ec.PersonalBestMS
		if bestMS == 0 {
			// SMM2 v3.0.3 (0x14f3140, 0x1ac1fe0, 0x1acd440, 0x1bbded0) treats 0xFFFFFFFF as
			// uncleared for both personal-best fields; 0 renders 00:00.000 and prevents new PBs.
			bestMS = math.MaxUint32
		}
		w.U32(bestMS)
		w.U32(bestMS)
		w.U32(ec.MedalGoldMS)
		w.StructOf(0, func(g *rmc.Writer) {
			url := ""
			fn := ""
			if ec.PersonalGhost != "" && env.SMM2Blobs != nil {
				url = env.SMM2Blobs.GetURL(SMM2EventGhostKey(ec.DataID, ec.PersonalGhost), smm2URLTTL)
				fn = ec.PersonalGhost
			}
			g.String(url)
			g.U8(40) // RelationDataType 40 = event_course_ghost
			g.U32(ec.GhostSize)
			g.Buffer(nil)
			g.String(fn)
		})
	})
}

func smm2EventMethods(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) ([]byte, bool) {
	full, hasFull := env.SMM2.(SMM2FullBackend)
	switch msg.MethodID {
	case 0x55: // 85 GetCoursesEvent(GetCoursesParam, GetCoursesEventParam) -> (List<EventCourseInfo>, List<Result>)
		_, p, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ids, err := readPIDList(p)
		if err != nil || len(ids) > 100 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var list []SMM2EventCourse
		if hasFull {
			list, err = full.ListEventCourses(ctx, c.PID, ids)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		byID := make(map[uint64]SMM2EventCourse, len(list))
		for _, ec := range list {
			byID[ec.DataID] = ec
		}
		ew, rw := rmc.NewWriter(), rmc.NewWriter()
		rw.List(len(ids))
		n := 0
		for _, id := range ids {
			ec, ok := byID[id]
			if !ok {
				rw.U32(resultNotFoundInList)
				continue
			}
			writeEventCourseInfo(ew, env, ec)
			rw.U32(resultSuccess)
			n++
		}
		w := rmc.NewWriter()
		w.List(n)
		w.Raw(ew.Bytes())
		w.Raw(rw.Bytes())
		return success(msg, w.Bytes()), true

	case 0x56: // 86 SearchCoursesEvent(SearchCoursesEventParam{u32 option}) -> List<EventCourseInfo>
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var list []SMM2EventCourse
		if hasFull {
			list, err = full.ListEventCourses(ctx, c.PID, nil)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.List(len(list))
		for _, ec := range list {
			writeEventCourseInfo(w, env, ec)
		}
		return success(msg, w.Bytes()), true

	case 0x57: // 87 ReadEventCourseList(ReadEventCourseListParam{datetime}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U64(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.MarkEventRead(ctx, c.PID, 0)
		}
		return success(msg, nil), true

	case 0x66: // 102 PostPlayResultEventCourse(base PostPlayResult + derived{string ghostID, u32 unk}) -> empty
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		pr, ok := parseSMM2PlayResult(r)
		if !ok {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var ghostID string
		if r.Remaining() > 0 {
			_, sub, err := r.Struct()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			if ghostID, err = sub.String(); err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
		}
		if hasFull && pr.cleared == 1 && pr.ms > 0 {
			var gSize uint32
			if ghostID != "" && env.SMM2Blobs != nil {
				if sz, ok := env.SMM2Blobs.Size(SMM2EventGhostKey(pr.courseID, ghostID)); ok && sz > 0 {
					gSize = uint32(sz)
				}
			}
			newlyCleared, err := full.RecordEventResult(ctx, c.PID, pr.courseID, pr.ms, ghostID, gSize)
			if err != nil && !errors.Is(err, ErrInvalidSMM2Result) {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if newlyCleared {
				env.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smm2:ninji:%d:%d", c.PID, pr.courseID),
					Metric: "smm2_ninji_clears",
					Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)},
					Keys:   []string{fmt.Sprint(pr.courseID)},
				})
			}
		}
		return success(msg, nil), true

	case 0x99: // 153 GetEventCourseStamp() -> u32 stamps
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var stamps uint32
		if hasFull && c.PID != 0 {
			var err error
			stamps, err = full.GetEventStamps(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.U32(stamps)
		return success(msg, w.Bytes()), true

	case 0x9A: // 154 GetEventCourseStatus() -> EventCourseStatusInfo{u64 activeId, bool active, datetime endTime}
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var activeID uint64
		active := false
		endTime := time.Now().UTC()
		if hasFull {
			list, err := full.ListEventCourses(ctx, c.PID, nil)
			if err == nil {
				now := time.Now().UTC()
				for _, ec := range list {
					if ec.Active && ec.EndTime.After(now) {
						activeID = ec.DataID
						active = true
						endTime = ec.EndTime
						break
					}
				}
			}
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U64(activeID)
			w.Bool(active)
			w.U64(switchnex.MakeDateTime(endTime))
		})
		return success(msg, w.Bytes()), true

	case 0x9B: // 155 ReadEventCourseResult(u64 courseId) -> empty
		courseID, err := r.U64()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.MarkEventRead(ctx, c.PID, courseID)
		}
		return success(msg, nil), true

	case 0x9C: // 156 GetEventCourseHistogram(GetEventCourseHistogramParam{u64 dataId}) -> EventCourseHistogram
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil || courseID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		h := SMM2EventHistogram{Course: courseID, StartMS: 0, EndMS: 60000, StepMS: 3000, Bins: make([]uint32, 20), MedalGoldMS: 20000, MedalSilverMS: 35000, MedalBronzeMS: 50000}
		if hasFull {
			got, err := full.GetEventHistogram(ctx, courseID)
			if err != nil {
				if errors.Is(err, ErrInvalidSMM2Result) {
					return errorResp(msg, rmc.ResultDataStoreNotFound), true
				}
				return errorResp(msg, rmc.ResultSystemError), true
			}
			h = got
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U64(h.Course)
			w.U32(h.StartMS)
			w.U32(h.EndMS)
			w.U32(h.StepMS)
			w.List(len(h.Bins))
			for _, v := range h.Bins {
				w.U32(v)
			}
			// Medal times map: 10=Gold, 30=Silver, 50=Bronze
			w.List(3)
			w.U8(10)
			w.U32(h.MedalGoldMS)
			w.U8(30)
			w.U32(h.MedalSilverMS)
			w.U8(50)
			w.U32(h.MedalBronzeMS)
			w.U32(h.TotalPlayers)
		})
		return success(msg, w.Bytes()), true

	case 0x9D: // 157 GetEventCourseGhost(GetEventCourseGhostParam{u64 dataId, u32 time, u8 count}) -> List<EventCourseGhostInfo>
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil || courseID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		approxMS, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		count, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var ghosts []SMM2EventGhost
		if hasFull && count > 0 {
			ghosts, err = full.GetEventGhosts(ctx, courseID, approxMS, int(min(count, 100)), nil)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		return success(msg, encodeEventGhosts(env, courseID, ghosts)), true

	case 0x9E: // 158 DebugUploadEventCourseGhost(struct{u64 courseId, u32 ms, string ghostId}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ms, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		gid, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 && courseID != 0 && ms > 0 {
			_, _ = full.RecordEventResult(ctx, c.PID, courseID, ms, gid, 0)
		}
		return success(msg, nil), true

	case 0xA9: // 169 GetEventCourseFriendGhost(struct{u64 courseId, list<pid> pids, u16 count}) -> List<EventCourseGhostInfo>
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil || courseID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		pids, err := readPIDList(p)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		count, err := p.U16()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if len(pids) == 0 && c.PID != 0 {
			pids = env.FriendPIDs(c.PID)
		}
		var ghosts []SMM2EventGhost
		if hasFull && len(pids) > 0 && count > 0 {
			ghosts, err = full.GetEventGhosts(ctx, courseID, 0, int(min(count, 100)), pids)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		return success(msg, encodeEventGhosts(env, courseID, ghosts)), true
	}
	return nil, false
}

func encodeEventGhosts(env *Env, courseID uint64, ghosts []SMM2EventGhost) []byte {
	w := rmc.NewWriter()
	w.List(len(ghosts))
	for _, g := range ghosts {
		w.StructOf(0, func(w *rmc.Writer) {
			w.StructOf(0, func(f *rmc.Writer) {
				url := ""
				if env.SMM2Blobs != nil && g.GhostID != "" {
					url = env.SMM2Blobs.GetURL(SMM2EventGhostKey(courseID, g.GhostID), smm2URLTTL)
				}
				f.String(url)
				f.U8(40) // RelationDataType 40 = event_course_ghost
				f.U32(g.Size)
				f.Buffer(nil)
				f.String(g.GhostID)
			})
			w.U32(g.TimeMS)
			w.U64(g.Player)
		})
	}
	return w.Bytes()
}

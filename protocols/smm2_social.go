package protocols

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func smm2WriteUserList(ctx context.Context, env *Env, pids []uint64) []byte {
	stats := env.smm2UserStats(ctx, pids)
	w := rmc.NewWriter()
	w.List(len(pids))
	for _, pid := range pids {
		u, ok := env.getSMM2User(pid)
		if !ok {
			u = &smm2User{Name: "Maker"}
		}
		st, hasSt := stats[pid]
		if hasSt {
			writeSMM2UserInfoWithStats(w, pid, u, st)
		} else {
			writeSMM2UserInfo(w, pid, u, env.smm2Posted(pid))
		}
	}
	return w.Bytes()
}

func smm2WriteRankedUsers(ctx context.Context, env *Env, entries []SMM2UserRankEntry, reachedEnd bool) []byte {
	pids := make([]uint64, len(entries))
	for i, e := range entries {
		pids[i] = e.PID
	}
	stats := env.smm2UserStats(ctx, pids)
	w := rmc.NewWriter()
	w.List(len(entries))
	for _, e := range entries {
		u, ok := env.getSMM2User(e.PID)
		if !ok {
			u = &smm2User{Name: "Maker"}
		}
		st, hasSt := stats[e.PID]
		if hasSt {
			writeSMM2UserInfoWithStats(w, e.PID, u, st)
		} else {
			writeSMM2UserInfo(w, e.PID, u, env.smm2Posted(e.PID))
		}
	}
	w.List(len(entries))
	for _, e := range entries {
		w.U32(e.Rank)
	}
	w.Bool(reachedEnd)
	return w.Bytes()
}

func readU8List(r *rmc.Reader) ([]uint8, error) {
	n, err := r.ListHeader()
	if err != nil || n > 64 {
		return nil, err
	}
	out := make([]uint8, n)
	for i := range n {
		b, err := r.U8()
		if err != nil {
			return nil, err
		}
		out[i] = b
	}
	return out, nil
}

// smm2AcceptToRejectRegions converts an accept_regions list (sent by SMM2 v3.0.3
// methods 0x32, 0x33, 0x34, 0x39 @ 0x14d18b4..0x14d1b9c: [0,1,2,3] for All, [2] for Europe)
// into the equivalent reject_regions complement over SMM2's four regions (0..3).
// An empty list is treated as unfiltered (all regions).
func smm2AcceptToRejectRegions(accept []uint8) []uint8 {
	if len(accept) == 0 {
		return nil
	}
	var allowed [4]bool
	for _, r := range accept {
		if r < 4 {
			allowed[r] = true
		}
	}
	var rej []uint8
	for r := uint8(0); r < 4; r++ {
		if !allowed[r] {
			rej = append(rej, r)
		}
	}
	return rej
}

func smm2SocialMethods(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) ([]byte, bool) {
	full, hasFull := env.SMM2.(SMM2FullBackend)
	switch msg.MethodID {
	case 0x32, 0x34: // 50 SearchUsersUserPoint, 52 SearchUsersBattleMode
		// Param: u32 option, list<u8> accept_regions, ResultRange
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		accept, err := readU8List(p)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, rng, err := p.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		off, _ := rng.U32()
		size, _ := rng.U32()
		board := "maker_points"
		if msg.MethodID == 0x34 {
			board = "battle"
		}
		if !hasFull {
			return success(msg, smm2WriteRankedUsers(ctx, env, nil, true)), true
		}
		entries, reachedEnd, err := full.RankUsers(ctx, board, 0, smm2AcceptToRejectRegions(accept), int(min(off, 10000)), int(min(max(size, 1), 100)))
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		return success(msg, smm2WriteRankedUsers(ctx, env, entries, reachedEnd)), true

	case 0x33, 0x39: // 51 SearchUsersEndlessMode, 57 SearchUsersClearRanking
		// Param: u8 difficulty/subboard, u32 option, list<u8> accept_regions, ResultRange
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		sub, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		accept, err := readU8List(p)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, rng, err := p.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		off, _ := rng.U32()
		size, _ := rng.U32()
		board := "endless"
		if msg.MethodID == 0x39 {
			switch sub {
			case 1:
				board = "first_clears"
			case 2:
				board = "world_records"
			default:
				board = "clears"
			}
		}
		if !hasFull {
			return success(msg, smm2WriteRankedUsers(ctx, env, nil, true)), true
		}
		entries, reachedEnd, err := full.RankUsers(ctx, board, sub, smm2AcceptToRejectRegions(accept), int(min(off, 10000)), int(min(max(size, 1), 100)))
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		return success(msg, smm2WriteRankedUsers(ctx, env, entries, reachedEnd)), true

	case 0x3A: // 58 SearchUsersTermsRanking (Weekly Maker Points)
		// Param: u32 option, ResultRange, list<u8> reject_regions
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
		rej, err := readU8List(p)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if !hasFull {
			return success(msg, smm2WriteRankedUsers(ctx, env, nil, true)), true
		}
		entries, reachedEnd, err := full.RankUsers(ctx, "weekly_maker_points", 0, rej, int(min(off, 10000)), int(min(max(size, 1), 100)))
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		return success(msg, smm2WriteRankedUsers(ctx, env, entries, reachedEnd)), true

	case 0x35, 0x36, 0x37: // 53 PlayedCourse, 54 ClearedCourse, 55 PositiveRatedCourse
		// Param: u64 dataId, u32 option, u32 count
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil || courseID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		count, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if !hasFull || count == 0 {
			return success(msg, smm2WriteUserList(ctx, env, nil)), true
		}
		kind := map[uint32]string{0x35: "played", 0x36: "cleared", 0x37: "liked"}[msg.MethodID]
		pids, err := full.ListCourseUsers(ctx, courseID, kind, int(min(count, 200)))
		if err != nil {
			return errorResp(msg, rmc.ResultSystemError), true
		}
		return success(msg, smm2WriteUserList(ctx, env, pids)), true

	case 0x38, 0xA8: // 56 SearchUsersFollowee, 168 SearchUsersFolloweeV2
		// Param: u32 option, ResultRange -> (List<UserInfo>, bool reachedEnd)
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
		var pids []uint64
		reachedEnd := true
		if hasFull && c.PID != 0 {
			pids, reachedEnd, err = full.ListFollowees(ctx, c.PID, int(min(off, 10000)), int(min(max(size, 1), 100)))
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.Raw(smm2WriteUserList(ctx, env, pids))
		w.Bool(reachedEnd)
		return success(msg, w.Bytes()), true

	case 0x93: // 147 SearchUsersOfficial -> (List<UserInfo>, bool reachedEnd)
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
		var pids []uint64
		reachedEnd := true
		if hasFull {
			pids, reachedEnd, err = full.ListOfficialUsers(ctx, int(min(off, 10000)), int(min(max(size, 1), 100)))
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.Raw(smm2WriteUserList(ctx, env, pids))
		w.Bool(reachedEnd)
		return success(msg, w.Bytes()), true

	case 0xA7: // 167 GetUsersFriend(GetUsersFriendParam{list<pid>, u32 option}) -> List<UserInfo>
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		pids, err := readPIDList(p)
		if err != nil || len(pids) > 300 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if len(pids) == 0 && c.PID != 0 {
			pids = env.FriendPIDs(c.PID)
		}
		// Keep only registered SMM2 makers.
		registered := make([]uint64, 0, len(pids))
		for _, pid := range pids {
			if _, ok := env.getSMM2User(pid); ok {
				registered = append(registered, pid)
			}
		}
		return success(msg, smm2WriteUserList(ctx, env, registered)), true

	case 0x3E: // 62 UpdateMiiClothes(List<UpdateMiiClothesParam{u16 category, u16 itemNumber, bool isNew}>) -> empty
		n, err := r.ListHeader()
		if err != nil || n > 500 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		items := make([]SMM2MiiClothes, 0, n)
		for range n {
			_, p, err := r.Struct()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			cat, err := p.U16()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			it, err := p.U16()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			isNew, err := p.Bool()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			items = append(items, SMM2MiiClothes{Category: cat, ItemID: it, IsNew: isNew})
		}
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			if err := full.UpdateMiiClothes(ctx, c.PID, items); err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		return success(msg, nil), true

	case 0x3F: // 63 GetMiiClothes() -> List<MiiClothes{u16 category, u16 itemNumber, bool isNew}>
		// Verified in SMM2 v3.0.3 @ 0x14d8360, 0x172e1b0, 0x140f140:
		// client buffers hold up to 0x190 (400) entries across 4 categories (0..3)
		// x 100 item slots (0..99). Entries matching MiiClothesDataList.byml unlock
		// in Dress Up; unused slots are skipped cleanly without error.
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		const (
			miiCategories  = 4
			miiPerCategory = 100
		)
		catalog := make([]SMM2MiiClothes, 0, miiCategories*miiPerCategory)
		for cat := uint16(0); cat < miiCategories; cat++ {
			for num := uint16(0); num < miiPerCategory; num++ {
				catalog = append(catalog, SMM2MiiClothes{Category: cat, ItemID: num, IsNew: false})
			}
		}
		if hasFull && c.PID != 0 {
			persisted, err := full.GetMiiClothes(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			for _, it := range persisted {
				if it.Category < miiCategories && it.ItemID < miiPerCategory {
					catalog[int(it.Category)*miiPerCategory+int(it.ItemID)].IsNew = it.IsNew
				}
			}
		}
		w := rmc.NewWriter()
		w.List(len(catalog))
		for _, it := range catalog {
			w.StructOf(0, func(w *rmc.Writer) {
				w.U16(it.Category)
				w.U16(it.ItemID)
				w.Bool(it.IsNew)
			})
		}
		return success(msg, w.Bytes()), true

	case 0x40: // 64 PostActivityQuest(List<u32>) -> empty
		n, err := r.ListHeader()
		if err != nil || n > 200 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		for range n {
			if _, err := r.U32(); err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
		}
		return success(msg, nil), true

	case 0x8F, 0x90: // 143 GetAdditionalMiiClothes, 144 GetAdditionalMiiClothesReqGetInfos -> empty list
		w := rmc.NewWriter()
		w.EmptyList()
		return success(msg, w.Bytes()), true

	case 0x7D: // 125 GetNewNotification() -> NewNotification{bool, bool, bool} (verified 3.0.3 @ 0x5ef890)
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var hasNotif, hasNews, hasEvent bool
		if hasFull && c.PID != 0 {
			var err error
			hasNotif, hasNews, hasEvent, err = full.HasUnreadNotifications(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.Bool(hasNotif)
			w.Bool(hasNews)
			w.Bool(hasEvent)
		})
		return success(msg, w.Bytes()), true

	case 0x7E: // 126 ReadNewNotification(struct{u32 mask}) -> empty
		// Verified 3.0.3 @ 0x1c44750: called BEFORE showing the "New notifications
		// received!" popup. Advance last_notif_read so 0x7D clears without flipping
		// individual notification is_read badges (cleared later by 0x80 ReadNotification).
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		mask, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.AckNewNotifications(ctx, c.PID, mask)
		}
		return success(msg, nil), true

	case 0x7F: // 127 GetNotification(struct{bool}) -> Notification{List<Item1>, List<Item2>, List<Item3>}
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.Bool(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var notifs []SMM2Notification
		if hasFull && c.PID != 0 {
			notifs, err = full.ListNotifications(ctx, c.PID, 50)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		courseIDSet := make(map[uint64]struct{})
		courseIDs := make([]uint64, 0)
		for _, n := range notifs {
			if n.Course != 0 {
				if _, seen := courseIDSet[n.Course]; !seen {
					courseIDSet[n.Course] = struct{}{}
					courseIDs = append(courseIDs, n.Course)
				}
			}
		}
		var courses map[uint64]SMM2Course
		if len(courseIDs) > 0 && env.SMM2 != nil {
			courses, err = env.SMM2.GetCourses(ctx, courseIDs)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		actorName := func(pid uint64) string {
			if pid != 0 {
				if u, ok := env.getSMM2User(pid); ok && u.Name != "" {
					return u.Name
				}
			}
			return "Maker"
		}
		type item1Entry struct {
			n          SMM2Notification
			courseName string
			actorName  string
		}
		type item3Entry struct {
			n   SMM2Notification
			msg string
		}
		var courseItems []item1Entry
		var newsItems []item3Entry
		for _, n := range notifs {
			if n.Course != 0 {
				cr, ok := courses[n.Course]
				if !ok || cr.Status != SMM2Complete {
					continue
				}
				courseItems = append(courseItems, item1Entry{
					n:          n,
					courseName: cr.Name,
					actorName:  actorName(n.Actor),
				})
				continue
			}
			// Item3 (NotificationOfficial.msbt) only supports Ninji Speedruns course
			// deliveries (kind=0: "A new Ninji Speedruns course, <name>, is now available.")
			// and moderation penalties (kind=1). SMM2 has no "followed you" notification
			// template, so skip legacy Kind=4 follow rows.
			if n.Kind == 4 || n.Message == "" {
				continue
			}
			newsItems = append(newsItems, item3Entry{n: n, msg: n.Message})
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			// Item1 (Course Info tab — verified 3.0.3 @ 0x5efcc0 / 0x13fbb00):
			// Struct(v0){ string id, u8 kind, bool isRead, u64 courseId, string courseName,
			//   u64 pid1, string name1, u32 count1,
			//   u64 pid2, string name2, u32 count2,
			//   u64 pid3, string name3, u32 count3,
			//   u64 pid4, string name4, u32 count4,
			//   datetime created }
			// kind: 0=played (slot 1), 1=liked (slot 2), 2=commented (slot 3),
			//       5=first clear / world record (slot 4).
			w.List(len(courseItems))
			for _, ci := range courseItems {
				n := ci.n
				w.StructOf(0, func(it *rmc.Writer) {
					var (
						wireKind                       uint8
						pid1, pid2, pid3, pid4         uint64
						name1, name2, name3, name4     string
						count1, count2, count3, count4 uint32
					)
					// RealTimeNotification.msbt (verified in v3.0.3 CommonMsg_USen.szs):
					//   0 -> "<name1> played your course <course>."
					//   1 -> "<name2> liked <course>."
					//   2 -> "<name3> commented on <course>."
					//   5 -> "<name4> claimed the world-record time for <course>."
					switch n.Kind {
					case 0: // Like
						wireKind = 1
						pid2, name2, count2 = n.Actor, ci.actorName, 1
					case 1: // Comment
						wireKind = 2
						pid3, name3, count3 = n.Actor, ci.actorName, 1
					case 3: // World Record
						wireKind = 5
						pid4, name4, count4 = n.Actor, ci.actorName, 1
					default: // Played / First Clear (Kind 2)
						wireKind = 0
						pid1, name1, count1 = n.Actor, ci.actorName, 1
					}
					it.String(n.ID)
					it.U8(wireKind)
					it.Bool(n.IsRead)
					it.U64(n.Course)
					it.String(ci.courseName)
					it.U64(pid1)
					it.String(name1)
					it.U32(count1)
					it.U64(pid2)
					it.String(name2)
					it.U32(count2)
					it.U64(pid3)
					it.String(name3)
					it.U32(count3)
					it.U64(pid4)
					it.String(name4)
					it.U32(count4)
					it.U64(switchnex.MakeDateTime(n.Created))
				})
			}
			// Item2 (Achievement Info tab — verified 3.0.3 @ 0x5efa10 / 0x13fc510)
			w.EmptyList()
			// Item3 (News tab — verified 3.0.3 @ 0x5f0f00 / 0x13fc800):
			// Struct(v0){ string id, u8 kind, bool isRead, u64 ref, u32 unk, string msg, u8 subkind, datetime created }
			// kind: 0=CourseDelivery_List (renders msg), 1=Penalty.
			w.List(len(newsItems))
			for _, ni := range newsItems {
				n := ni.n
				w.StructOf(0, func(it *rmc.Writer) {
					it.String(n.ID)
					it.U8(0)
					it.Bool(n.IsRead)
					it.U64(n.Actor)
					it.U32(0)
					it.String(ni.msg)
					it.U8(0)
					it.U64(switchnex.MakeDateTime(n.Created))
				})
			}
		})
		return success(msg, w.Bytes()), true

	case 0x80: // 128 ReadNotification(struct{string, string, string, string}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var ids []string
		for range 4 {
			s, err := p.String()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			if s != "" {
				ids = append(ids, s)
			}
		}
		if hasFull && c.PID != 0 {
			_ = full.MarkNotificationsRead(ctx, c.PID, ids)
		}
		return success(msg, nil), true

	case 0x81: // 129 GetNgCourseNotification() -> List<NgCourseNotification> (verified 3.0.3 @ 0x5f0d00)
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var notifs []SMM2Notification
		if hasFull && c.PID != 0 {
			var err error
			notifs, err = full.ListNgCourseNotifications(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.List(len(notifs))
		for _, n := range notifs {
			w.StructOf(0, func(it *rmc.Writer) {
				it.U64(n.Course)
				it.U32(0)
				it.String(n.ID)
				it.Bool(n.IsRead)
				it.String(n.Message)
			})
		}
		return success(msg, w.Bytes()), true

	case 0x82: // 130 GetOperatingInformation(struct{u32}) -> OperatingInformation (verified 3.0.3 @ 0x5f11f0)
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		id, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(o *rmc.Writer) {
			o.U32(id)
			o.String("OpenPak Course World")
			o.String("Welcome to OpenPak Course World!")
			o.Bool(false)
			o.U64(switchnex.MakeDateTime(time.Now().UTC()))
		})
		return success(msg, w.Bytes()), true

	case 0x87: // 135 CanReportFromCourseInfo(u64 courseId) -> u32 (0 = allowed)
		if _, err := r.U64(); err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		w := rmc.NewWriter()
		w.U32(0)
		return success(msg, w.Bytes()), true

	case 0x88: // 136 CanReportFromCommentInfo(string commentId) -> u32 (0 = allowed)
		if _, err := r.String(); err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		w := rmc.NewWriter()
		w.U32(0)
		return success(msg, w.Bytes()), true

	case 0x89: // 137 CanReportFromUserInfo(u64 pid, string worldOrCode) -> u32 (0 = allowed)
		if _, err := r.U64(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := r.String(); err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		w := rmc.NewWriter()
		w.U32(0)
		return success(msg, w.Bytes()), true

	case 0x8A: // 138 CanReportFromBugDetection(u64 courseId) -> u32 (0 = allowed)
		if _, err := r.U64(); err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		w := rmc.NewWriter()
		w.U32(0)
		return success(msg, w.Bytes()), true

	case 0x8B: // 139 ReportFromCourseInfo(struct{u64 course, u8 reason, string detail, u32 unk}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cid, err := p.U64()
		if err != nil || cid == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		reason, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		detail, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.CreateReport(ctx, SMM2Report{
				Reporter: c.PID, TargetKind: 0, TargetID: strconv.FormatUint(cid, 10),
				Reason: reason, Detail: strings.TrimSpace(detail),
			})
		}
		return success(msg, nil), true

	case 0x8C: // 140 ReportFromCommentInfo(struct{string commentId, u8 reason, string detail}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cid, err := p.String()
		if err != nil || cid == "" {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		reason, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		detail, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.CreateReport(ctx, SMM2Report{
				Reporter: c.PID, TargetKind: 1, TargetID: cid,
				Reason: reason, Detail: strings.TrimSpace(detail),
			})
		}
		return success(msg, nil), true

	case 0x8D: // 141 ReportFromUserInfo(struct{u64 pid, u8 reason, string detail, string worldId}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		pid, err := p.U64()
		if err != nil || pid == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		reason, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		detail, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.CreateReport(ctx, SMM2Report{
				Reporter: c.PID, TargetKind: 2, TargetID: fmt.Sprintf("%d", pid),
				Reason: reason, Detail: strings.TrimSpace(detail),
			})
		}
		return success(msg, nil), true

	case 0x8E: // 142 ReportFromBugDetection(struct{u64 course, u8 reason, string detail}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cid, err := p.U64()
		if err != nil || cid == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		reason, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		detail, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.CreateReport(ctx, SMM2Report{
				Reporter: c.PID, TargetKind: 3, TargetID: strconv.FormatUint(cid, 10),
				Reason: reason, Detail: strings.TrimSpace(detail),
			})
		}
		return success(msg, nil), true
	}
	return nil, false
}

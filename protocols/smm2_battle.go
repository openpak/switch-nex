package protocols

import (
	"context"
	"fmt"

	emit "github.com/openpak/rewards-emit"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func writeBattleRating(w *rmc.Writer, br SMM2BattleRating) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(br.Rating)
		rank := br.Rank
		if rank == 0 {
			rank = SMM2BattleRankForRating(br.Rating)
		}
		w.U8(rank)
	})
}

func smm2BattleMethods(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) ([]byte, bool) {
	full, hasFull := env.SMM2.(SMM2FullBackend)
	switch msg.MethodID {
	case 0x75: // 117 GetBattleModeRating -> (bool penaltyApplied, BattleModeRating prev, BattleModeRating cur)
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		prev := SMM2BattleRating{Rating: 0, Rank: 1}
		cur := prev
		penaltyApplied := false
		if hasFull && c.PID != 0 {
			var err error
			prev, cur, penaltyApplied, err = full.GetBattleRating(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.Bool(penaltyApplied)
		writeBattleRating(w, prev)
		writeBattleRating(w, cur)
		return success(msg, w.Bytes()), true

	case 0x76: // 118 StartBattleMode(StartBattleModeParam{dataId, gid, list<pid>}) -> empty
		v, p, err := r.Struct()
		if err != nil || v != 0 || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		gid, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := readPIDList(p); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			if err := full.StartBattle(ctx, c.PID, courseID, gid, false); err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		return success(msg, nil), true

	case 0x77: // 119 EndBattleMode(EndBattleModeParam) -> (BattleModeRating prev, BattleModeRating cur)
		v, p, err := r.Struct()
		if err != nil || v > 1 || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		n, err := p.ListHeader()
		if err != nil || n > 16 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		in := SMM2BattleEndInput{Results: make(map[uint64]uint8, n)}
		for range n {
			pid, err := p.U64()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			outcome, err := p.U8()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			in.Results[pid] = outcome
		}
		if in.KillCount, err = p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if in.KilledCount, err = p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if in.GlickoRate, err = p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if in.GlickoDeviation, err = p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if in.GlickoVolatility, err = p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		// Revision 1 carries an extra u32 (match result/bonus).
		if p.Remaining() >= 4 {
			_, _ = p.U32()
		}
		prev := SMM2BattleRating{Rating: 0, Rank: 1}
		cur := prev
		if hasFull && c.PID != 0 {
			var won bool
			prev, cur, won, err = full.EndBattle(ctx, c.PID, in)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if won {
				env.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smm2:vs-win:%d:%d:%d", c.PID, c.ID, msg.CallID),
					Metric: "smm2_versus_wins",
					Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)},
				})
			}
		}
		w := rmc.NewWriter()
		writeBattleRating(w, prev)
		writeBattleRating(w, cur)
		return success(msg, w.Bytes()), true

	case 0x78: // 120 ForceEndBattleMode(ForceEndBattleModeParam) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U64(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			if err := full.ForceEndBattle(ctx, c.PID); err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		return success(msg, nil), true

	case 0x79: // 121 StartMultiClear() -> empty
		if r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			_ = full.StartBattle(ctx, c.PID, 0, 0, true)
		}
		return success(msg, nil), true

	case 0x7A: // 122 EndMultiClear(EndMultiClearParam{u64 course, u8 result}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		res, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		cleared := res == 1 || res == 0
		if hasFull && c.PID != 0 {
			if err := full.EndCoop(ctx, c.PID, courseID, cleared); err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if cleared {
				env.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smm2:coop-clear:%d:%d:%d", c.PID, courseID, msg.CallID),
					Metric: "smm2_coop_clears",
					Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)},
				})
			}
		}
		return success(msg, nil), true

	case 0x63, 0x64, 0x65, 0x95, 0x96: // BattleModePersonal/Entire, MultiClear, FriendPersonal/FriendEntire
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		outcome, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && courseID != 0 && (msg.MethodID == 0x64 || msg.MethodID == 0x96 || msg.MethodID == 0x65) {
			isCoop := msg.MethodID == 0x65
			_ = full.RecordMultiplayerCoursePlay(ctx, courseID, c.PID, isCoop, outcome == 1)
		}
		return success(msg, nil), true

	case 0x94: // 148 PostPlayResultCoop(struct{u64 course, u8 outcome, bool flag, string replay}) -> empty
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		outcome, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.Bool(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull && c.PID != 0 {
			cleared := outcome == 1
			_ = full.EndCoop(ctx, c.PID, courseID, cleared)
			if cleared {
				env.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smm2:coop-clear:%d:%d:%d", c.PID, courseID, msg.CallID),
					Metric: "smm2_coop_clears",
					Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)},
				})
			}
		}
		return success(msg, nil), true

	case 0x6A, 0x6B: // 106/107 PostRatingInfoBattleModePersonal / Entire: struct{u64 course, u8 rating}
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseID, err := p.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		rating, err := p.U8()
		if err != nil || rating > 2 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		// Only 0x6A (Personal) carries the caller's own vote (0=Normal, 1=Like, 2=Boo).
		// 0x6B (Entire) is the host's aggregated room tally and must not overwrite the host's personal vote.
		if msg.MethodID == 0x6A && (rating == 1 || rating == 2) && courseID != 0 && c.PID != 0 && env.SMM2 != nil {
			_ = env.SMM2.RecordFetch(ctx, courseID, c.PID)
			_, _ = env.SMM2.Vote(ctx, courseID, c.PID, rating == 1)
		}
		return success(msg, nil), true
	}
	return nil, false
}

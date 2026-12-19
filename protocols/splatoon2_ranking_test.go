// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"testing"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func decodeSuccessBody(t *testing.T, raw []byte) []byte {
	t.Helper()
	m, err := rmc.Decode(raw)
	if err != nil {
		t.Fatalf("decode rmc: %v", err)
	}
	if !m.IsSuccess {
		t.Fatalf("expected success, got error %#x", m.ErrorCode)
	}
	return m.Body
}

func TestSplatoon2LeagueRanking(t *testing.T) {
	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	env.Ranking = true
	call := func(pid uint64, method uint32, body []byte) []byte {
		return rankingHandler(env, &prudplite.Connection{PID: pid}, &rmc.RMCMessage{
			Protocol: ProtoRanking, MethodID: method, CallID: 1, Body: body,
		})
	}

	upload := func(pid, tagID uint64, leagueID string, point uint32) {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U64(tagID)
			w.U8(0) // Pair
			w.String(leagueID)
			w.U32(point)
			w.List(2)
			for _, mpid := range []uint64{pid, pid + 1} {
				w.U64(mpid)
				w.StructOf(0, func(w *rmc.Writer) {
					w.U64(mpid)
					w.U32(40)
				})
			}
			w.QBuffer([]byte{1, 2, 3})
		})
		decodeSuccessBody(t, call(pid, methodRankingS2UploadLeaguePoint, w.Bytes()))
	}

	upload(100, 9001, "26121906P", 18505)
	upload(200, 9002, "26121906P", 21400)
	// Lower subsequent score keeps BestPoint.
	upload(200, 9002, "26121906P", 20900)

	req := rmc.NewWriter()
	req.String("26121906P")
	req.U64(9001)
	resp := decodeSuccessBody(t, call(100, methodRankingS2GetLeagueResult, req.Bytes()))
	r := rmc.NewReader(resp)
	_, in, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	_, rec, err := in.Struct()
	if err != nil {
		t.Fatal(err)
	}
	tagID, _ := rec.U64()
	_, _ = rec.U8()
	lid, _ := rec.String()
	pt, _ := rec.U32()
	mc, _ := rec.ListHeader()
	if tagID != 9001 || lid != "26121906P" || pt != 18505 || mc != 2 {
		t.Fatalf("league rec tag=%d lid=%q pt=%d members=%d", tagID, lid, pt, mc)
	}
	rank, _ := in.U32()
	total, _ := in.U32()
	best, _ := in.U32()
	if rank != 2 || total != 2 || best != 18505 {
		t.Fatalf("league result rank=%d total=%d best=%d, want 2/2/18505", rank, total, best)
	}

	views := env.LeagueViews(func(pid uint64) string {
		switch pid {
		case 100:
			return "Pearl"
		case 101:
			return "Marina"
		default:
			return ""
		}
	})
	if len(views) != 1 || len(views[0].Teams) != 2 || views[0].Teams[0].TagID != 9002 || views[0].Teams[0].BestPoint != 21400 {
		t.Fatalf("league views: %+v", views)
	}
	if len(views[0].Teams[1].Players) != 2 || views[0].Teams[1].Players[0] != "Pearl" || views[0].Teams[1].Players[1] != "Marina" {
		t.Fatalf("league team players: %+v", views[0].Teams[1].Players)
	}
}

func TestSplatoon2XPowerRanking(t *testing.T) {
	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	env.Ranking = true
	call := func(pid uint64, method uint32, body []byte) []byte {
		return rankingHandler(env, &prudplite.Connection{PID: pid}, &rmc.RMCMessage{
			Protocol: ProtoRanking, MethodID: method, CallID: 1, Body: body,
		})
	}

	upload := func(pid uint64, season, name string, rule uint8, power, weapon uint32) uint32 {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(season)
			w.String(name)
			w.U8(rule)
			w.U32(power)
			w.U32(weapon)
			w.U32(0)
			w.QBuffer([]byte{9, 8})
		})
		body := decodeSuccessBody(t, call(pid, methodRankingS2UploadXPower, w.Bytes()))
		_, in, err := rmc.NewReader(body).Struct()
		if err != nil {
			t.Fatal(err)
		}
		gotPID, _ := in.U64()
		_, _ = in.U64()
		rank, _ := in.U32()
		gotPower, _ := in.U32()
		gotName, _ := in.String()
		gotRule, _ := in.U8()
		gotWeapon, _ := in.U32()
		if gotPID != pid || gotPower != power || gotName != name || gotRule != rule || gotWeapon != weapon {
			t.Fatalf("upload xpower mismatch: pid=%d power=%d name=%q rule=%d weapon=%d", gotPID, gotPower, gotName, gotRule, gotWeapon)
		}
		return rank
	}

	if r1 := upload(10, "2612", "InklingA", 1, 22100, 40); r1 != 1 {
		t.Fatalf("first upload rank = %d, want 1", r1)
	}
	if r2 := upload(20, "2612", "OctolingB", 1, 24550, 50); r2 != 1 {
		t.Fatalf("higher upload rank = %d, want 1", r2)
	}

	// Fetch X Power leaderboard via 0x17 GetXPowerRanking (list<XPowerRankingParam>).
	req := rmc.NewWriter()
	req.List(1)
	req.StructOf(0, func(w *rmc.Writer) {
		w.String("2612")
		w.U8(1)
		w.U32(0)
		w.U32(10)
	})
	body := decodeSuccessBody(t, call(10, methodRankingS2GetXPowerRanking, req.Bytes()))
	rr := rmc.NewReader(body)
	n, err := rr.ListHeader()
	if err != nil || n != 1 {
		t.Fatalf("xpower list header n=%d err=%v", n, err)
	}
	_, item, err := rr.Struct()
	if err != nil {
		t.Fatal(err)
	}
	_, p, _ := item.Struct()
	ps, _ := p.String()
	pr, _ := p.U8()
	_, _ = p.U32()
	_, _ = p.U32()
	_, _ = item.U8()
	total, _ := item.U32()
	listN, _ := item.ListHeader()
	if ps != "2612" || pr != 1 || total != 2 || listN != 2 {
		t.Fatalf("xpower ranking header season=%q rule=%d total=%d listN=%d", ps, pr, total, listN)
	}
	// First entry must be PID 20 (rank 1, 24550).
	_, first, _ := item.Struct()
	firstPID, _ := first.U64()
	_, _ = first.U64()
	firstRank, _ := first.U32()
	if firstPID != 20 || firstRank != 1 {
		t.Fatalf("first xpower pid=%d rank=%d, want 20/1", firstPID, firstRank)
	}
	_, _, _ = item.Struct() // second entry
	_, myRank, _ := item.Struct()
	myPID, _ := myRank.U64()
	_, _ = myRank.U64()
	myPos, _ := myRank.U32()
	if myPID != 10 || myPos != 2 {
		t.Fatalf("my xpower pid=%d rank=%d, want 10/2", myPID, myPos)
	}
}

func TestSplatoon2EventMatchAndFestV1(t *testing.T) {
	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	env.Ranking = true
	call := func(pid uint64, method uint32, body []byte) []byte {
		return rankingHandler(env, &prudplite.Connection{PID: pid}, &rmc.RMCMessage{
			Protocol: ProtoRanking, MethodID: method, CallID: 1, Body: body,
		})
	}

	// 0x1A AcquireEventMatchRight
	right := rmc.NewWriter()
	right.StructOf(0, func(w *rmc.Writer) {
		w.U32(42)
		w.U8(1)
		w.List(2)
		w.U64(10)
		w.U64(20)
	})
	decodeSuccessBody(t, call(10, methodRankingS2AcquireEventMatchRight, right.Bytes()))

	// 0x18 UploadEventMatchResult
	up := rmc.NewWriter()
	up.StructOf(0, func(w *rmc.Writer) {
		w.U32(42)
		w.U8(1)
		w.List(1)
		w.StructOf(0, func(w *rmc.Writer) {
			w.String("TeamAlpha")
			w.QBuffer([]byte{0xAA, 0xBB})
		})
		w.U64(123456789)
		w.String("finals")
	})
	decodeSuccessBody(t, call(10, methodRankingS2UploadEventMatchResult, up.Bytes()))

	// 0x19 GetEventMatchResult
	getReq := rmc.NewWriter()
	getReq.U32(42)
	body := decodeSuccessBody(t, call(20, methodRankingS2GetEventMatchResult, getReq.Bytes()))
	rr := rmc.NewReader(body)
	n, err := rr.ListHeader()
	if err != nil || n != 1 {
		t.Fatalf("event results n=%d err=%v", n, err)
	}
	_, ev, err := rr.Struct()
	if err != nil {
		t.Fatal(err)
	}
	evID, _ := ev.U32()
	evFlag, _ := ev.U8()
	enN, _ := ev.ListHeader()
	_, en, _ := ev.Struct()
	enName, _ := en.String()
	enData, _ := en.QBuffer()
	evTS, _ := ev.U64()
	evLabel, _ := ev.String()
	if evID != 42 || evFlag != 1 || enN != 1 || enName != "TeamAlpha" || len(enData) != 2 || evTS != 123456789 || evLabel != "finals" {
		t.Fatalf("event result mismatch: id=%d flag=%d n=%d name=%q ts=%d label=%q", evID, evFlag, enN, enName, evTS, evLabel)
	}

	// 0x14 UploadFestivalScore v1 with clout fallback when score==0
	v1 := rmc.NewWriter()
	v1.StructOf(1, func(w *rmc.Writer) {
		w.U64(777)
		w.U8(0)
		w.U32(15)
		w.U8(0)
		w.U32(0) // score=0 -> should take v1 clout
		w.U32(1)
		w.U32(1)
		w.QBuffer(nil)
		w.U32(1250) // clout
		w.U8(1)     // pro mode
	})
	decodeSuccessBody(t, call(10, methodRankingS2UploadFestivalScore, v1.Bytes()))
	views := env.FestivalViews()
	if len(views) != 1 || views[0].ID != 15 || views[0].TeamScores[0] != 1250 {
		t.Fatalf("v1 clout fest view: %+v", views)
	}
}

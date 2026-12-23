package main

import (
	"strings"
	"testing"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/rmc"
)

func TestLethalLeagueBlazeProfile(t *testing.T) {
	authAddr, secureAddr, svc := start(t, "lethal-league-blaze")
	if svc.base != 23170 {
		t.Fatalf("port base = %d, want 23170", svc.base)
	}
	if svc.env.Pia != protocols.Pia519() {
		t.Fatalf("Pia = %+v, want Pia519", svc.env.Pia)
	}
	key := titleAccessKey(t, "lethal-league-blaze")

	// v196608 authenticates with TicketGranting method 0x06 (structured).
	auth := dial(t, authAddr, key)
	auth.login(randomName("llb"), true)
	if !strings.HasPrefix(auth.stationURL, "prudps:/") {
		t.Fatalf("secure station %q does not use prudps", auth.stationURL)
	}
	host := dial(t, secureAddr, key)
	host.pid, host.ticket, host.sessionKey = auth.pid, auth.ticket, auth.sessionKey
	host.handshake(host.secureConnectPayload(1))

	// RegisterEx (0x0B/0x04) must return Pia 5.19+ station shape (type=11 + Pa).
	stations := rmc.NewWriter()
	stations.List(1)
	stations.String("prudp:/address=192.168.1.30;port=50000;sid=1;natf=0")
	resp := host.call(ProtoSecureConnection, 0x04, stations.Bytes())
	if resp.IsError {
		t.Fatalf("RegisterEx: %#x", resp.ErrorCode)
	}
	r := rmc.NewReader(resp.Body)
	if res, err := r.U32(); err != nil || res != rmc.ResultSuccess {
		t.Fatalf("RegisterEx result=%#x err=%v", res, err)
	}
	if _, err := r.U32(); err != nil {
		t.Fatalf("RegisterEx cid: %v", err)
	}
	pubRaw, err := r.String()
	if err != nil {
		t.Fatalf("RegisterEx station: %v", err)
	}
	pub := switchnex.Parse(pubRaw)
	if pub.GetInt("type") != 11 || pub.Get("Pa") == "" {
		t.Fatalf("RegisterEx public station %q does not match Pia519 (type=11 + Pa)", pubRaw)
	}

	// Matchmaking create -> browse -> join.
	if resp := host.call(ProtoMatchmakeExt, 0x06, sessionHolderBytes(4, 3, 77)); resp.IsError {
		t.Fatalf("create session: %#x", resp.ErrorCode)
	}
	joiner := secureSession(t, authAddr, secureAddr, key, "llb-joiner")
	browse := joiner.call(ProtoMatchmakeExt, 0x34, nil)
	if browse.IsError {
		t.Fatalf("browse: %#x", browse.ErrorCode)
	}
	br := rmc.NewReader(browse.Body)
	n, err := br.ListHeader()
	if err != nil || n != 1 {
		t.Fatalf("browse count=%d err=%v", n, err)
	}
	_, gReader, err := br.Struct()
	if err != nil {
		t.Fatalf("browse gathering: %v", err)
	}
	gid, err := gReader.U32()
	if err != nil || gid == 0 {
		t.Fatalf("browse gid=%d err=%v", gid, err)
	}
	param := rmc.NewWriter()
	param.StructOf(0, func(w *rmc.Writer) { w.U32(gid) })
	join := joiner.call(ProtoMatchmakeExt, 0x27, param.Bytes())
	if join.IsError {
		t.Fatalf("join: %#x", join.ErrorCode)
	}
	participants, sessionKey, err := readJoinedSession(join.Body)
	if err != nil || participants != 1 || len(sessionKey) != 32 {
		t.Fatalf("join participants=%d key=%d err=%v", participants, len(sessionKey), err)
	}

	// Absent protocols must answer NotImplemented.
	for _, proto := range []uint16{protocols.ProtoDataStore, protocols.ProtoRanking, protocols.ProtoRanking2, protocols.ProtoMatchmakeReferee} {
		resp := host.call(proto, 0x01, nil)
		if !resp.IsError || resp.ErrorCode != rmc.ResultNotImplemented {
			t.Fatalf("proto 0x%X: isError=%v code=%#x, want NotImplemented", proto, resp.IsError, resp.ErrorCode)
		}
	}
}

func TestRivalsOfAetherProfile(t *testing.T) {
	authAddr, secureAddr, svc := start(t, "rivals-of-aether")
	if svc.base != 23160 {
		t.Fatalf("port base = %d, want 23160", svc.base)
	}
	if !svc.env.Ranking2 || svc.env.MatchmakeReferee || svc.env.Ranking {
		t.Fatalf("flags ranking2=%v referee=%v ranking=%v", svc.env.Ranking2, svc.env.MatchmakeReferee, svc.env.Ranking)
	}
	key := titleAccessKey(t, "rivals-of-aether")
	c := secureSession(t, authAddr, secureAddr, key, "roa")

	// Ranking2 PutCommonData (0x7A/0x03).
	common := rmc.NewWriter()
	common.StructOf(1, func(w *rmc.Writer) {
		w.String("Zetterburn")
		w.QBuffer(nil)
		w.QBuffer(nil)
	})
	common.U64(0)
	if resp := c.call(protocols.ProtoRanking2, 0x03, common.Bytes()); resp.IsError {
		t.Fatalf("Ranking2 PutCommonData: %#x", resp.ErrorCode)
	}

	// Ranking2 PutScore (0x7A/0x01).
	put := rmc.NewWriter()
	put.List(1)
	put.StructOf(0, func(w *rmc.Writer) {
		w.U32(1)    // category
		w.U32(1500) // score
		w.U64(0)    // misc
	})
	put.U64(0)
	if resp := c.call(protocols.ProtoRanking2, 0x01, put.Bytes()); resp.IsError {
		t.Fatalf("Ranking2 PutScore: %#x", resp.ErrorCode)
	}

	// Ranking2 GetRanking (0x7A/0x05).
	get := rmc.NewWriter()
	get.StructOf(0, func(w *rmc.Writer) {
		w.U32(1)  // category
		w.U32(0)  // offset
		w.U32(10) // length
	})
	resp := c.call(protocols.ProtoRanking2, 0x05, get.Bytes())
	if resp.IsError {
		t.Fatalf("Ranking2 GetRanking: %#x", resp.ErrorCode)
	}
	r := rmc.NewReader(resp.Body)
	_, info, err := r.Struct()
	if err != nil {
		t.Fatalf("Ranking2Info struct: %v", err)
	}
	count, err := info.ListHeader()
	if err != nil || count != 1 {
		t.Fatalf("Ranking2Info count=%d err=%v", count, err)
	}
	_, row, err := info.Struct()
	if err != nil {
		t.Fatalf("Ranking2RankData: %v", err)
	}
	_, _ = row.U64() // misc
	_, _ = row.U64() // uniqueID
	pid, _ := row.U64()
	rank, _ := row.U32()
	score, _ := row.U32()
	_, rc, err := row.Struct()
	if err != nil {
		t.Fatalf("Ranking2CommonData: %v", err)
	}
	name, _ := rc.String()
	if pid != c.pid || rank != 1 || score != 1500 || name != "Zetterburn" {
		t.Fatalf("got pid=%d rank=%d score=%d name=%q", pid, rank, score, name)
	}

	// MatchmakeReferee (0x78) and Ranking v1 (0x70) are absent.
	for _, proto := range []uint16{protocols.ProtoMatchmakeReferee, protocols.ProtoRanking} {
		resp := c.call(proto, 0x01, nil)
		if !resp.IsError || resp.ErrorCode != rmc.ResultNotImplemented {
			t.Fatalf("proto 0x%X: isError=%v code=%#x, want NotImplemented", proto, resp.IsError, resp.ErrorCode)
		}
	}
}

func TestSpeedRunnersProfile(t *testing.T) {
	authAddr, secureAddr, svc := start(t, "speedrunners")
	if svc.base != 22360 {
		t.Fatalf("port base = %d, want 22360", svc.base)
	}
	if !svc.env.Ranking || svc.env.Ranking2 || svc.env.DataStore != protocols.DSOff || svc.env.MatchmakeReferee {
		t.Fatalf("flags ranking=%v ranking2=%v ds=%v referee=%v", svc.env.Ranking, svc.env.Ranking2, svc.env.DataStore, svc.env.MatchmakeReferee)
	}
	if svc.env.Pia != protocols.LegacyPia() {
		t.Fatalf("Pia = %+v, want LegacyPia", svc.env.Pia)
	}
	key := titleAccessKey(t, "speedrunners")
	c := secureSession(t, authAddr, secureAddr, key, "sr")

	// Ranking v1 UploadScore (0x70/0x01) + UploadCommonData (0x70/0x04) + GetRanking (0x70/0x09).
	up := rmc.NewWriter()
	up.StructOf(0, func(w *rmc.Writer) {
		w.U32(0)         // category 0
		w.U32(3_000_250) // leagueTier=3 + score=250
		w.U8(1)          // ORDER_BY_DESC
		w.U8(1)          // UPDATE_MODE_DELETE_OLD
		w.List(1)
		w.U8(3) // group0 = leagueTier
		w.U64(0)
	})
	up.U64(0)
	resp := c.call(protocols.ProtoRanking, 0x01, up.Bytes())
	if resp.IsError || len(resp.Body) != 1 || resp.Body[0] != 1 {
		t.Fatalf("UploadScore: err=%#x body=%x", resp.ErrorCode, resp.Body)
	}

	cd := rmc.NewWriter()
	cd.Buffer([]byte("Falcon"))
	cd.U64(0)
	if resp := c.call(protocols.ProtoRanking, 0x04, cd.Bytes()); resp.IsError {
		t.Fatalf("UploadCommonData: %#x", resp.ErrorCode)
	}

	get := rmc.NewWriter()
	get.U8(0)  // RANKING_MODE_RANGE
	get.U32(0) // category 0
	get.StructOf(0, func(w *rmc.Writer) {
		w.U8(1)    // ORDER_CALCULATION_123
		w.U8(0xFF) // no group filter
		w.U8(0)
		w.U8(2) // TIME_SCOPE_ALL
		w.U32(0)
		w.U8(100)
	})
	get.U64(0)
	get.U64(0)
	resp = c.call(protocols.ProtoRanking, 0x09, get.Bytes())
	if resp.IsError {
		t.Fatalf("GetRanking: %#x", resp.ErrorCode)
	}
	r := rmc.NewReader(resp.Body)
	_, res, err := r.Struct()
	if err != nil {
		t.Fatalf("RankingResult: %v", err)
	}
	count, err := res.ListHeader()
	if err != nil || count != 1 {
		t.Fatalf("RankingResult count=%d err=%v", count, err)
	}
	_, row, err := res.Struct()
	if err != nil {
		t.Fatalf("RankingRankData: %v", err)
	}
	pid, _ := row.U64()
	_, _ = row.U64() // uniqueID
	order, _ := row.U32()
	cat, _ := row.U32()
	score, _ := row.U32()
	gn, _ := row.ListHeader()
	var g0 uint8
	if gn > 0 {
		g0, _ = row.U8()
	}
	_, _ = row.U64() // param
	name, _ := row.Buffer()
	if pid != c.pid || order != 1 || cat != 0 || score != 3_000_250 || g0 != 3 || string(name) != "Falcon" {
		t.Fatalf("row pid=%d order=%d cat=%d score=%d g0=%d name=%q", pid, order, cat, score, g0, string(name))
	}

	// Unused SDK protocols remain disabled.
	for _, proto := range []uint16{protocols.ProtoDataStore, protocols.ProtoRanking2, protocols.ProtoMatchmakeReferee} {
		resp := c.call(proto, 0x01, nil)
		if !resp.IsError || resp.ErrorCode != rmc.ResultNotImplemented {
			t.Fatalf("proto 0x%X: isError=%v code=%#x, want NotImplemented", proto, resp.IsError, resp.ErrorCode)
		}
	}
}

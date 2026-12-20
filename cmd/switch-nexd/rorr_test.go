// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"strings"
	"testing"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/rmc"
)

func TestRiskOfRainReturnsEndToEndLobbyFlow(t *testing.T) {
	const name = "risk-of-rain-returns"
	authAddr, secureAddr, svc := start(t, name)
	key := titleAccessKey(t, name)

	host := secureSession(t, authAddr, secureAddr, key, "rorr-host")
	joiner := secureSession(t, authAddr, secureAddr, key, "rorr-joiner")

	// Pia 5.19 Register shape (type=11 with Pa).
	stations := rmc.NewWriter()
	stations.List(1)
	stations.String("prudp:/address=192.168.1.30;port=51000;sid=1;natf=0")
	resp := host.call(ProtoSecureConnection, 0x04, stations.Bytes())
	if resp.IsError {
		t.Fatalf("registerEx: %#x", resp.ErrorCode)
	}
	r := rmc.NewReader(resp.Body)
	if res, err := r.U32(); err != nil || res != rmc.ResultSuccess {
		t.Fatalf("register result=%#x err=%v", res, err)
	}
	_, _ = r.U32() // connection ID
	pubStation, err := r.String()
	if err != nil {
		t.Fatalf("register station: %v", err)
	}
	if u := switchnex.Parse(pubStation); u.Get("type") != "11" || u.Get("Pa") == "" {
		t.Fatalf("expected Pia 5.19 station shape, got %q", pubStation)
	}

	// Create lobby via 0x6D/0x26 (CreateMatchmakeSessionWithParam, GameMode=1, SystemType=1, Policy=95, closed at create).
	createParam := rmc.NewWriter()
	createParam.StructOf(0, func(w *rmc.Writer) {
		// Inherited structures travel as siblings: Gathering then MatchmakeSession.
		w.StructOf(0, func(w *rmc.Writer) { // Gathering
			w.U32(0)           // gid
			w.U64(0)           // owner
			w.U64(0)           // host
			w.U16(1)           // min
			w.U16(4)           // max
			w.U32(95)          // participation policy (Global)
			w.U32(0)           // policy arg
			w.U32(0x800)       // flags
			w.U32(0)           // state
			w.String("Lobby1") // description
		})
		w.StructOf(0, func(w *rmc.Writer) { // MatchmakeSession
			w.U32(1)     // gameMode
			w.EmptyList() // attributes
			w.Bool(false) // openParticipation (opened separately)
			w.U32(1)     // matchmakeSystemType (Global)
			w.Buffer(nil) // appBuffer
			w.U32(0)     // participationCount
			w.U8(0)      // progressScore
			w.Buffer(nil) // sessionKey
			w.U32(0)     // option0
			w.StructOf(0, func(w *rmc.Writer) { w.EmptyList() }) // matchmakeParam
			w.U64(0)     // startedTime
			w.String("") // userPassword
			w.U32(0)     // referGID
			w.Bool(false) // userPasswordEnabled
			w.Bool(false) // systemPasswordEnabled
			w.String("") // codeWord
		})
	})
	resp = host.call(ProtoMatchmakeExt, 0x26, createParam.Bytes())
	if resp.IsError {
		t.Fatalf("create: %#x", resp.ErrorCode)
	}
	_, baseReader, err := rmc.NewReader(resp.Body).Struct()
	if err != nil {
		t.Fatalf("create base read: %v", err)
	}
	gid, err := baseReader.U32()
	if err != nil || gid == 0 {
		t.Fatalf("gid=%d err=%v", gid, err)
	}

	// OpenParticipation (0x6D/0x02).
	if resp := host.call(ProtoMatchmakeExt, 0x02, u32le(gid)); resp.IsError {
		t.Fatalf("open participation: %#x", resp.ErrorCode)
	}

	// Browse (0x6D/0x34) with matching GameMode=1, SystemType=1 finds the lobby.
	crit := rmc.NewWriter()
	crit.StructOf(0, func(w *rmc.Writer) {
		w.EmptyList()
		w.String("1") // GameMode
		w.String("")  // Min
		w.String("")  // Max
		w.String("1") // MatchmakeSystemType
		w.Bool(true)  // VacantOnly
		w.Bool(true)  // ExcludeLocked
		w.Bool(false) // ExcludeNonHostPID
		w.U32(0)      // SelectionMethod
		w.U16(1)      // VacantParticipants
		w.StructOf(0, func(w *rmc.Writer) { w.EmptyList() })
		w.Bool(false) // ExcludeUserPassword
		w.Bool(false) // ExcludeSystemPassword
		w.U32(0)      // ReferGID
		w.String("")  // CodeWord
	})
	resp = joiner.call(ProtoMatchmakeExt, 0x34, crit.Bytes())
	if resp.IsError {
		t.Fatalf("browse: %#x", resp.ErrorCode)
	}
	if n, err := rmc.NewReader(resp.Body).ListHeader(); err != nil || n != 1 {
		t.Fatalf("browse count=%d err=%v, want 1", n, err)
	}

	// Join (0x6D/0x27) echoes full session with pre-join count=1 and 32-byte SessionKey.
	joinParam := rmc.NewWriter()
	joinParam.StructOf(0, func(w *rmc.Writer) { w.U32(gid) })
	resp = joiner.call(ProtoMatchmakeExt, 0x27, joinParam.Bytes())
	if resp.IsError {
		t.Fatalf("join: %#x", resp.ErrorCode)
	}
	participants, sessionKey, err := readJoinedSession(resp.Body)
	if err != nil || participants != 1 || len(sessionKey) != 32 {
		t.Fatalf("join participants=%d key=%dB err=%v", participants, len(sessionKey), err)
	}

	// GetSessionURLs (0x15/0x29) returns host LAN + public stations.
	resp = joiner.call(ProtoMatchMaking, 0x29, u32le(gid))
	if resp.IsError {
		t.Fatalf("GetSessionURLs: %#x", resp.ErrorCode)
	}
	ur := rmc.NewReader(resp.Body)
	uc, err := ur.ListHeader()
	if err != nil || uc != 2 {
		t.Fatalf("host stations count=%d err=%v, want 2", uc, err)
	}
	lan, _ := ur.String()
	if !strings.Contains(lan, "192.168.1.30") {
		t.Fatalf("unexpected host LAN station: %q", lan)
	}

	// Leave (0x32/0x01 EndParticipation).
	leave := rmc.NewWriter()
	leave.U32(gid)
	leave.String("")
	if resp := joiner.call(ProtoMatchMakingExt, 0x01, leave.Bytes()); resp.IsError {
		t.Fatalf("EndParticipation: %#x", resp.ErrorCode)
	}
	_ = svc
}

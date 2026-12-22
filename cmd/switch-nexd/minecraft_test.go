package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func TestMinecraftResolvesAFriendsWorldBeforeJoining(t *testing.T) {
	const name = "minecraft"
	authAddr, secureAddr, _ := start(t, name)
	key := titleAccessKey(t, name)
	host := secureSession(t, authAddr, secureAddr, key, "host")
	joiner := secureSession(t, authAddr, secureAddr, key, "joiner")

	// Minecraft creates with 0x6D/0x26, then resolves the world advertised
	// in friend presence with 0x15/0x15 (observed on 2026-10-12).
	holder := rmc.NewReader(sessionHolderBytes(8, 0, 0))
	holder.String()
	holder.U32()
	session, err := holder.Buffer()
	if err != nil {
		t.Fatal(err)
	}
	param := rmc.NewWriter()
	param.StructOf(0, func(w *rmc.Writer) { w.Raw(session) })
	resp := host.call(ProtoMatchmakeExt, 0x26, param.Bytes())
	if resp.IsError {
		t.Fatalf("create: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	gid := le32(resp.Body[5:])
	resp = joiner.call(ProtoMatchMaking, 0x15, u32le(gid))
	if resp.IsError {
		t.Fatalf("find existing world: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	r := rmc.NewReader(resp.Body)
	found, err := r.Bool()
	if err != nil || !found {
		t.Fatalf("lookup result: %v, %v", found, err)
	}
	class, err := r.String()
	if err != nil || class != "MatchmakeSession" {
		t.Fatalf("holder class: %q, %v", class, err)
	}
	size, err := r.U32()
	if err != nil || int(size) != r.Remaining() {
		t.Fatalf("holder size: %d, remaining=%d, %v", size, r.Remaining(), err)
	}
	session, err = r.Buffer()
	if err != nil || len(session) < 9 || le32(session[5:]) != gid {
		t.Fatalf("lookup did not return the hosted gathering: %v", err)
	}
	count, sessionKey, err := readJoinedSession(session)
	if err != nil || count != 1 || len(sessionKey) != 32 {
		t.Fatalf("lookup session: count=%d key=%dB err=%v", count, len(sessionKey), err)
	}
	resp = joiner.call(ProtoMatchMaking, 0x15, u32le(0))
	if !resp.IsError || resp.ErrorCode != rmc.ResultSessionVoid {
		t.Fatal("a missing world must still answer SessionVoid")
	}
}

func TestMinecraftWorldSnapshot(t *testing.T) {
	a, b, svc := start(t, "minecraft")
	host := secureSession(t, a, b, titleAccessKey(t, "minecraft"), "host")
	ids := newIdentity("http://nx-baas.invalid", "test-key")
	mux := svc.healthMux(&voiceIndex{ids: ids})
	ask := func(key string, status int) []map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", "/internal/minecraft/gatherings", nil)
		r.Header.Set("X-Internal-Key", key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d", w.Code)
		}
		var rows []map[string]any
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
		}
		return rows
	}
	ask("", 401)
	ask("wrong", 401)
	if host.call(ProtoMatchmakeExt, 6, sessionHolderWithAccess(8, 0, 0, "invite", "private")).IsError {
		t.Fatal("create")
	}
	if len(ask("test-key", 200)) != 0 {
		t.Fatal("unverified account")
	}
	ids.members.Store(host.pid, member{AccountID: "acct"})
	rows := ask("test-key", 200)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	gid := uint32(rows[0]["gathering"].(float64))
	update := rmc.NewWriter()
	update.U32(gid)
	update.Buffer([]byte{0xab, 0, 0xcd})
	if host.call(ProtoMatchmakeExt, 11, update.Bytes()).IsError {
		t.Fatal("update")
	}
	row := ask("test-key", 200)[0]
	if len(row) != 9 || row["host_account"] != "acct" || row["application_buffer"] != "ab00cd" || row["restricted"] != true || row["players"] != float64(1) || row["max_participants"] != float64(8) {
		t.Fatal(row)
	}
	svc.env.Disconnected(host.pid)
	if len(ask("test-key", 200)) != 0 {
		t.Fatal("stale world")
	}
}

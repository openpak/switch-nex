package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

// A real create-and-join over the wire, then the website's question: which
// gathering is this account in, and who is in it with them.
func TestVoiceLookupFindsTheAccountsGathering(t *testing.T) {
	authAddr, secureAddr, svc := start(t, "mario-kart-8-deluxe")
	key := titleAccessKey(t, "mario-kart-8-deluxe")
	host := secureSession(t, authAddr, secureAddr, key, "host")
	joiner := secureSession(t, authAddr, secureAddr, key, "joiner")
	stranger := secureSession(t, authAddr, secureAddr, key, "stranger")

	if resp := host.call(ProtoMatchmakeExt, 0x06, sessionHolderBytes(4, 3, 77)); resp.IsError {
		t.Fatalf("create: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	req := rmc.NewWriter()
	req.List(1)
	req.U64(host.pid)
	req.Bool(false)
	r := rmc.NewReader(joiner.call(ProtoMatchmakeExt, 0x3C, req.Bytes()).Body)
	r.ListHeader()
	r.StructHeader()
	r.U64()
	gid, _ := r.U32()
	if resp := joiner.call(ProtoMatchmakeExt, 0x07, u32le(gid)); resp.IsError {
		t.Fatalf("join: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}

	// What a proven login records (identity.resolve); the joiner is proven,
	// the host too, the stranger is in no gathering.
	ids := newIdentity("http://nx-baas.invalid", "internal-key")
	ids.members.Store(host.pid, member{AccountID: "acct-host", Nickname: "Host"})
	ids.members.Store(joiner.pid, member{AccountID: "acct-joiner", Nickname: "Joiner"})
	ids.members.Store(stranger.pid, member{AccountID: "acct-stranger", Nickname: "Stranger"})
	voice := &voiceIndex{ids: ids}
	voice.add(svc.env)

	ask := func(account, key string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/internal/voice/gathering?account_id="+account, nil)
		req.Header.Set("X-Internal-Key", key)
		rec := httptest.NewRecorder()
		voice.gathering(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, _ := ask("acct-joiner", "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("wrong key answered %d", code)
	}
	code, out := ask("acct-joiner", "internal-key")
	if code != http.StatusOK || out["title"] != "mario-kart-8-deluxe" || uint32(out["gid"].(float64)) != gid {
		t.Fatalf("lookup = %d %v, want gid %d", code, out, gid)
	}
	var accounts []string
	for _, p := range out["participants"].([]any) {
		accounts = append(accounts, p.(map[string]any)["account_id"].(string))
	}
	slices.Sort(accounts)
	if !slices.Equal(accounts, []string{"acct-host", "acct-joiner"}) {
		t.Fatalf("participants = %v", accounts)
	}
	if code, _ := ask("acct-stranger", "internal-key"); code != http.StatusNotFound {
		t.Fatalf("an account in no gathering answered %d", code)
	}

	// Leaving the game leaves the room.
	svc.env.Disconnected(joiner.pid)
	if code, _ := ask("acct-joiner", "internal-key"); code != http.StatusNotFound {
		t.Fatalf("after disconnect: %d", code)
	}
}

func TestLobbyScopes(t *testing.T) {
	const title = "mario-kart-8-deluxe"
	auth, secure, svc := start(t, title)
	host := secureSession(t, auth, secure, titleAccessKey(t, title), "host")
	if resp := host.call(ProtoMatchmakeExt, 0x06, sessionHolderWithAccess(4, 3, 77, "invite", "secret")); resp.IsError {
		t.Fatalf("create: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	g, ok := svc.env.GatheringOf(host.pid)
	if !ok {
		t.Fatal("missing gathering")
	}
	v := &voiceIndex{ids: newIdentity("http://nx-baas.invalid", "internal-key")}
	v.add(svc.env)
	v.ids.members.Store(host.pid, member{AccountID: "acct-host", Nickname: "excluded"})
	ask := func(scope, key string, status int) []map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/internal/community/lobbies", nil)
		req.Header.Set("X-Internal-Key", key)
		req.Header.Set("X-Community-Scope", scope)
		rec := httptest.NewRecorder()
		v.lobbies(rec, req)
		if rec.Code != status || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%q: status %d, headers %v", scope, rec.Code, rec.Header())
		}
		if status != http.StatusOK {
			return nil
		}
		var games map[string][]map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &games); err != nil {
			t.Fatal(err)
		}
		if len(games) != 1 || games[title] == nil {
			t.Fatal(games)
		}
		return games[title]
	}
	ask("staff-inspect", "wrong", http.StatusUnauthorized)
	check := func(scope string, want ...map[string]any) {
		t.Helper()
		got := ask(scope, "internal-key", http.StatusOK)
		if len(got) != len(want) || len(got) > 0 && !reflect.DeepEqual(got, want) {
			t.Fatalf("%q: got %v, want %v", scope, got, want)
		}
	}
	staff := map[string]any{
		"private": true, "capacity": float64(4), "players": []any{"acct-host"},
		"gid": float64(g.GID), "host": "acct-host", "open": true, "code": "invite",
		"has_password": true, "password": "secret", "game_mode": float64(3), "description": "harness",
	}
	check("staff-inspect", staff)
	check("")
	check("staff-inspect-extra")
	check("pilot-counts", map[string]any{"private": true, "capacity": float64(4), "players": []any{""}})
	fallback := fmt.Sprintf("pid:%d", host.pid)
	staff["host"], staff["players"] = fallback, []any{fallback}
	v.ids.members.Store(host.pid, member{})
	check("staff-inspect", staff)
	v.ids.members.Delete(host.pid)
	check("staff-inspect", staff)
}

func publicAutoMatchmakeBody(maxP uint16) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.StructOf(0, func(w *rmc.Writer) { // Gathering base
			w.U32(0)
			w.U64(0)
			w.U64(0)
			w.U16(1)
			w.U16(maxP)
			w.U32(0) // ParticipationPolicy = 0 (public)
			w.U32(0)
			w.U32(0)
			w.U32(0)
			w.String("")
		})
		w.StructOf(0, func(w *rmc.Writer) { // MatchmakeSession sibling
			w.U32(1)
			w.List(6)
			for range 6 {
				w.U32(0)
			}
			w.Bool(true) // open participation
			w.U32(0)
			w.Buffer(nil)
			w.U32(0)
			w.U8(100)
			w.Buffer(nil)
			w.U32(0)
			w.StructOf(0, func(w *rmc.Writer) { w.List(0) })
			w.U64(0)
			w.String("")
			w.U32(0)
			w.Bool(false)
			w.Bool(false)
			w.String("")
		})
		w.EmptyList() // additional participants
		w.U32(0)      // check gid
		w.U32(0)      // option
		w.String("")  // join message
		w.U16(1)      // count
		w.EmptyList() // search criteria
	})
	return w.Bytes()
}

func TestLobbyPublicOpaqueID(t *testing.T) {
	const title = "mario-kart-8-deluxe"
	auth, secure, svc := start(t, title)
	key := titleAccessKey(t, title)
	host := secureSession(t, auth, secure, key, "pub-host")
	if resp := host.call(ProtoMatchmakeExt, 0x28, publicAutoMatchmakeBody(12)); resp.IsError {
		t.Fatalf("auto-matchmake: %#08x", resp.ErrorCode|rmc.ErrorCodeBit)
	}
	g, ok := svc.env.GatheringOf(host.pid)
	if !ok {
		t.Fatal("missing public gathering")
	}

	v := &voiceIndex{ids: newIdentity("http://nx-baas.invalid", "internal-key")}
	v.add(svc.env)
	v.ids.members.Store(host.pid, member{AccountID: "acct-pub", Nickname: "Hidden"})

	fetch := func(vi *voiceIndex) []map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/internal/community/lobbies", nil)
		req.Header.Set("X-Internal-Key", "internal-key")
		rec := httptest.NewRecorder()
		vi.lobbies(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var games map[string][]map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &games); err != nil {
			t.Fatal(err)
		}
		return games[title]
	}

	first := fetch(v)
	if len(first) != 1 {
		t.Fatalf("got %v, want 1 public room", first)
	}
	id, _ := first[0]["id"].(string)
	if len(id) != 24 || id == fmt.Sprintf("%d", g.GID) {
		t.Fatalf("unexpected opaque id: %q (gid %d)", id, g.GID)
	}
	if first[0]["mode"] != "Worldwide Race" {
		t.Fatalf("unexpected public mode: %v", first[0]["mode"])
	}
	if _, leaked := first[0]["gid"]; leaked {
		t.Fatalf("raw gid leaked on default scope: %v", first[0])
	}
	if _, leaked := first[0]["host"]; leaked {
		t.Fatalf("host leaked on default scope: %v", first[0])
	}
	// Stable across polls within the same process.
	second := fetch(v)
	if second[0]["id"] != id {
		t.Fatalf("opaque id changed across polls: %v vs %v", second[0]["id"], id)
	}
	// Distinct after a fresh process boot nonce.
	restarted := &voiceIndex{ids: v.ids}
	restarted.add(svc.env)
	after := fetch(restarted)
	if after[0]["id"] == id || len(after[0]["id"].(string)) != 24 {
		t.Fatalf("expected fresh boot nonce id, got %v (old %q)", after[0]["id"], id)
	}
}

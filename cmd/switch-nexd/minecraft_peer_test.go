package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/rmc"
)

type minecraftRoundTrip func(*http.Request) (*http.Response, error)

func (f minecraftRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMinecraftPeerLease(t *testing.T) {
	t.Run("standard", func(t *testing.T) { testMinecraftPeerLease(t, false) })
	t.Run("isolated", func(t *testing.T) { testMinecraftPeerLease(t, true) })
}

func testMinecraftPeerLease(t *testing.T, isolated bool) {
	t.Setenv("MINECRAFT_SERVICE_STATION", "203.0.113.5:22960")
	t.Setenv("MINECRAFT_INTERNAL_KEY", "bridge")
	a, b, svc := start(t, "minecraft")
	h := secureSession(t, a, b, titleAccessKey(t, "minecraft"), "host")
	household{lan: "192.168.3.2", mapped: 50912}.register(t, h)
	svc.env.SetAppVersion(h.pid, "00110000")
	const guestPID = uint64(0xabcd000012345678)
	if isolated {
		if err := configureMinecraftPair(svc.env, fmt.Sprintf("%016x:%016x", h.pid, guestPID), true); err != nil {
			t.Fatal(err)
		}
	}
	// Gathering header, id, owner, host and two u16 sizes precede the policy.
	holder := sessionHolderBytes(8, 0, 0)
	holder[len("MatchmakeSession")+3+8+5+4+8+8+4] = 95
	if h.call(ProtoMatchmakeExt, 6, holder).IsError {
		t.Fatal("create")
	}
	gid := svc.env.MinecraftWorlds()[0].Gathering
	update := rmc.NewWriter()
	update.U32(gid)
	buf := make([]byte, 356)
	buf[0], buf[1], buf[336], buf[346], buf[347] = 128, 7, 0x89, 1, 1
	update.Buffer(buf)
	if h.call(ProtoMatchmakeExt, 11, update.Bytes()).IsError {
		t.Fatal("update")
	}

	if isolated {
		if _, err := svc.env.AdmitMinecraftPeer(protocols.MinecraftPeer{GID: gid, Host: h.pid, Guest: guestPID + 1, Lease: "other", CID: 89, Address: netip.MustParseAddrPort("203.0.113.5:22970")}); err == nil {
			t.Fatal("unpaired bridge guest admitted")
		}
	}
	var blocked atomic.Bool
	var lookupCount, failHost atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Internal-Key") != "identity" {
			t.Error("wrong credentials")
			w.WriteHeader(401)
			return
		}
		host := player{PID: 7, BaasUserID: fmt.Sprintf("%016x", h.pid), AccountID: "host", Blocks: []string{}}
		guest := player{PID: 8, BaasUserID: fmt.Sprintf("%016x", guestPID), AccountID: "guest", Blocks: []string{}}
		enc := json.NewEncoder(w)
		if r.URL.Path == "/internal/switch/player" && r.URL.Query().Get("account_id") == "guest" {
			lookupCount.Add(1)
			enc.Encode(guest)
			return
		}
		var query player
		if json.NewDecoder(r.Body).Decode(&query) != nil {
			w.WriteHeader(400)
			return
		}
		switch {
		case query.PID == 7:
			if status := failHost.Swap(0); status != 0 {
				w.WriteHeader(int(status))
				return
			}
			host.Friends = []player{guest}
			enc.Encode(host)
		case query.BaasUserID == guest.BaasUserID:
			guest.Friends = []player{host}
			if blocked.Load() {
				guest.Blocks = []string{host.BaasUserID}
			}
			enc.Encode(guest)
		default:
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	ids := newIdentity(api.URL, "identity")
	ids.accounts.Store(h.pid, uint64(7))
	ids.members.Store(h.pid, member{AccountID: "host"})
	mux := svc.healthMux(&voiceIndex{ids: ids})
	q := minecraftPeerRequest{Gathering: gid, Host: "host", Guest: "guest", Lease: strings.Repeat("ab", 16), CID: 88, Port: 22970}
	ask := func(method, key string, status int) {
		t.Helper()
		data, _ := json.Marshal(q)
		r := httptest.NewRequest(method, "/internal/minecraft/peer", bytes.NewReader(data))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d want %d", w.Code, status)
		}
		if status == 200 {
			var leg protocols.MinecraftConnection
			if json.Unmarshal(w.Body.Bytes(), &leg) != nil || leg.Host != h.pid || leg.Guest != guestPID || len(leg.SessionKey) != 32 {
				t.Fatal("bad admission")
			}
		} else if strings.Contains(w.Body.String(), "session_key") {
			t.Fatal("unexpected session material")
		}
	}
	ask("PUT", "identity", 401)
	q.Port = 1234
	ask("PUT", "bridge", 400)
	q.Port = 22970
	blocked.Store(true)
	ask("PUT", "bridge", 409)
	blocked.Store(false)
	q.Host = "wrong"
	ask("PUT", "bridge", 409)
	q.Host = "host"
	ask("PUT", "bridge", 200)
	ask("PUT", "bridge", 200)
	// A temporary failure must recheck both players without creating a
	// second seat. Explicit denials are final even if a retry would pass.
	for _, tc := range []struct {
		failure, want int
		attempts      int32
		blocked       bool
	}{
		{502, 200, 2, false}, {503, 200, 2, false}, {504, 409, 2, true}, {403, 409, 1, false}, {404, 409, 1, false},
	} {
		blocked.Store(tc.blocked)
		lookupCount.Store(0)
		failHost.Store(int32(tc.failure))
		ask("PUT", "bridge", tc.want)
		if got := lookupCount.Load(); got != tc.attempts {
			t.Fatalf("status %d: %d attempts", tc.failure, got)
		}
	}
	blocked.Store(false)
	for _, recoverOnRetry := range []bool{false, true} {
		var attempts atomic.Int32
		ids.client.Transport = minecraftRoundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodGet && (attempts.Add(1) == 1 || !recoverOnRetry) {
				return nil, context.DeadlineExceeded
			}
			return http.DefaultTransport.RoundTrip(r)
		})
		if recoverOnRetry {
			ask("PUT", "bridge", 200)
		} else {
			ask("PUT", "bridge", 409)
		}
		if attempts.Load() != 2 {
			t.Fatal("expected exactly one retry")
		}
	}
	ids.client.Transport = nil
	h.call(ProtoUtility, 1, nil)
	var joined, probed int
	for _, p := range h.pushes {
		if p.Protocol == ProtoNotification {
			typ, about := pushTypeAbout(t, p)
			if typ == 3001 && about == guestPID {
				joined++
			}
		}
		if p.Protocol == protoNAT && p.MethodID == 2 {
			station, err := rmc.NewReader(p.Body).String()
			if err != nil || !strings.Contains(station, "address=203.0.113.5;port=22970;PID="+itoa(guestPID)+";") {
				t.Fatal("wrong bridge station")
			}
			probed++
		}
	}
	if joined != 1 || probed != 1 || svc.env.MinecraftWorlds()[0].Players != 2 {
		t.Fatalf("joined %d probed %d", joined, probed)
	}
	old := q.Lease
	q.Lease = strings.Repeat("cd", 16)
	ask("PUT", "bridge", 409)
	ask("DELETE", "bridge", 204)
	if svc.env.MinecraftWorlds()[0].Players != 2 {
		t.Fatal("stale release removed guest")
	}
	q.Lease = old
	ask("DELETE", "bridge", 204)
	if svc.env.MinecraftWorlds()[0].Players != 1 {
		t.Fatal("seat not released")
	}
	q.Lease = strings.Repeat("ef", 16)
	ask("PUT", "bridge", 200)
	svc.env.MinecraftNativeConnected(guestPID)
	if svc.env.MinecraftWorlds()[0].Players != 1 {
		t.Fatal("native reconnect did not release seat")
	}
	q.Lease = strings.Repeat("12", 16)
	ask("PUT", "bridge", 200)
	svc.env.Disconnected(h.pid)
	if len(svc.env.MinecraftWorlds()) != 0 {
		t.Fatal("guest inherited host")
	}
}

func TestMinecraftHostLease(t *testing.T) {
	t.Setenv("MINECRAFT_SERVICE_STATION", "192.0.2.1:22960")
	t.Setenv("MINECRAFT_INTERNAL_KEY", "bridge")
	_, _, svc := start(t, "minecraft")
	var denied atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := player{PID: 7, BaasUserID: "abcde00000000001", AccountID: "a", Blocks: []string{}}
		guest := player{PID: 8, BaasUserID: "abcde00000000002", AccountID: "b", Blocks: []string{}}
		host.Friends = []player{guest}
		guest.Friends = []player{host}
		if denied.Load() {
			guest.Blocks = []string{host.BaasUserID}
		}
		var query player
		if r.Method == "POST" {
			_ = json.NewDecoder(r.Body).Decode(&query)
		}
		switch {
		case query.PID == 7 || r.URL.Query().Get("account_id") == "a":
			json.NewEncoder(w).Encode(host)
		case query.BaasUserID == guest.BaasUserID || r.URL.Query().Get("account_id") == "b":
			json.NewEncoder(w).Encode(guest)
		default:
			w.WriteHeader(404)
		}
	}))
	defer api.Close()
	mux := svc.healthMux(&voiceIndex{ids: newIdentity(api.URL, "identity")})
	q := minecraftPeerRequest{Host: "a", Guest: "b", Gathering: 100, CID: 9, Lease: strings.Repeat("12", 16), Port: 22970}
	ask := func(method, key string, want int) uint32 {
		t.Helper()
		data, _ := json.Marshal(q)
		r := httptest.NewRequest(method, "/internal/minecraft/host", bytes.NewReader(data))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d want %d", w.Code, want)
		}
		var listing protocols.MinecraftListing
		if want == 200 {
			if json.Unmarshal(w.Body.Bytes(), &listing) != nil || listing.Host != 0xabcde00000000001 || listing.Guest != 0xabcde00000000002 || listing.Gathering == 0 || len(listing.SessionKey) != 32 {
				t.Fatal("listing")
			}
		} else if strings.Contains(w.Body.String(), "session_key") {
			t.Fatal("session material")
		}
		return listing.Gathering
	}
	ask("PUT", "wrong", 401)
	q.Port = 80
	ask("PUT", "bridge", 400)
	q.Port = 22970
	first := ask("PUT", "bridge", 200)
	if ask("PUT", "bridge", 200) != first {
		t.Fatal("renewal changed gathering")
	}
	denied.Store(true)
	ask("PUT", "bridge", 409)
	ask("DELETE", "bridge", 204)
	denied.Store(false)
	if ask("PUT", "bridge", 200) == first {
		t.Fatal("reused gathering")
	}
	ask("DELETE", "bridge", 204)
}

func TestMinecraftPairConfiguration(t *testing.T) {
	e := protocols.NewEnv("minecraft", "127.0.0.1", 22310)
	e.Match = protocols.NewMatchmakingStore()
	const host = "0000000000000001"
	const good = host + ":0000000000000002"
	for _, input := range []string{"", host, host + ":" + host, host + ":0000000000000000", host + ":000000000000000x", host + ":2", good + ":3"} {
		if configureMinecraftPair(e, input, true) == nil {
			t.Fatal("accepted invalid pair")
		}
	}
	if configureMinecraftPair(e, good, false) == nil {
		t.Fatal("accepted unverified identities")
	}
	if err := configureMinecraftPair(e, good, true); err != nil {
		t.Fatal(err)
	}
	if configureMinecraftPair(e, good, true) == nil {
		t.Fatal("replaced existing configuration")
	}
}

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/internal/connectivity"
	"github.com/openpak/switch-nex/rmc"
)

// relayBackend is a fake shared-connectivity service with endpoint leases
// and pair relays, so the full TLS flow can prove the relay leg without a
// production deployment.
type relayBackend struct {
	mu        sync.Mutex
	leases    map[string]connectivity.Participant
	relays    map[string]connectivity.Relay
	allocated int
	released  []string
}

func startRelayBackend(t *testing.T) (*relayBackend, *connectivity.Client) {
	t.Helper()
	b := &relayBackend{leases: map[string]connectivity.Participant{}, relays: map[string]connectivity.Relay{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/participants", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Key        connectivity.Key         `json:"key"`
			Candidates []connectivity.Candidate `json:"candidates"`
			TTL        int                      `json:"ttl_seconds"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(400)
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		p := connectivity.Participant{ID: "lease-" + req.Key.Player + "-" + req.Key.Generation, Key: req.Key, Candidates: req.Candidates, ExpiresAt: time.Now().Add(time.Hour)}
		b.leases[p.ID] = p
		json.NewEncoder(w).Encode(p)
	})
	mux.HandleFunc("DELETE /v1/participants/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /v1/relays/bound", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		var pair [2]string
		if len(b.leases) != 2 {
			t.Error("expected two leases")
			w.WriteHeader(400)
			return
		}
		i := 0
		for id := range b.leases {
			pair[i] = id
			i++
		}
		b.allocated++
		relay := connectivity.Relay{Bound: true, ID: "relay", Endpoint: "203.0.113.7:22901", Participants: pair, ExpiresAt: time.Now().Add(time.Hour)}
		b.relays[relay.ID] = relay
		json.NewEncoder(w).Encode([]connectivity.Relay{relay})
	})
	mux.HandleFunc("POST /v1/relays/{id}/bind", func(w http.ResponseWriter, r *http.Request) {
		t.Error("reported stations must never be submitted as verified mappings")
		w.WriteHeader(http.StatusBadRequest)
	})
	mux.HandleFunc("DELETE /v1/relays/{id}", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.released = append(b.released, r.PathValue("id"))
		delete(b.relays, r.PathValue("id"))
		w.WriteHeader(204)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	client, err := connectivity.New(server.URL, strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	return b, client
}

func relayStations(t *testing.T, body []byte) []string {
	t.Helper()
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil {
		t.Fatalf("station list: %v", err)
	}
	out := make([]string, 0, n)
	for range n {
		s, err := r.String()
		if err != nil {
			t.Fatalf("station entry: %v", err)
		}
		out = append(out, s)
	}
	if r.Remaining() != 0 {
		t.Fatalf("trailing bytes %d", r.Remaining())
	}
	return out
}

// TestRelayPairFlowsThroughTLS: with the shared backend attached, a
// host and joiner allocate exactly one bound pair relay on join; both
// GetSessionURLs and GetParticipantsURLs carry the relay station alongside
// the direct ones; leaving releases it. Direct play never depends on it.
func TestRelayPairFlowsThroughTLS(t *testing.T) {
	for _, name := range []string{"duck-game", "mario-kart-8-deluxe"} {
		t.Run(name, func(t *testing.T) { testRelayPair(t, name) })
	}
}

func testRelayPair(t *testing.T, name string) {
	t.Setenv("SWITCH_NEX_RELAY_PROBE_ONLY", "")
	t.Setenv("SWITCH_NEX_RELAY_PROBE_TITLES", "")
	t.Setenv("SWITCH_NEX_RELAY_TITLES", name)
	authAddr, secureAddr, svc := start(t, name)
	backend, connClient := startRelayBackend(t)
	svc.env.Connectivity = connClient
	if !svc.env.UseRelay {
		t.Fatal("relay profile not applied")
	}
	key := titleAccessKey(t, name)
	host := secureSession(t, authAddr, secureAddr, key, "host")
	joiner := secureSession(t, authAddr, secureAddr, key, "joiner")

	register := func(c *client) {
		stations := rmc.NewWriter()
		stations.List(1)
		stations.String("prudp:/address=192.168.1.20;port=50000;sid=1;natf=0")
		if resp := c.call(ProtoSecureConnection, 0x01, stations.Bytes()); resp.IsError {
			t.Fatalf("register: %#x", resp.ErrorCode)
		}
	}
	register(host)
	register(joiner)
	svc.env.RefreshVerifiedRelays()

	if resp := host.call(ProtoMatchmakeExt, 0x06, sessionHolderBytes(4, 3, 77)); resp.IsError {
		t.Fatalf("create: %#x", resp.ErrorCode)
	}
	resp := joiner.call(ProtoMatchmakeExt, 0x34, nil)
	if resp.IsError {
		t.Fatalf("browse: %#x", resp.ErrorCode)
	}
	r := rmc.NewReader(resp.Body)
	count, err := r.ListHeader()
	if err != nil || count != 1 {
		t.Fatalf("browse found %d sessions: %v", count, err)
	}
	_, gathering, err := r.Struct()
	if err != nil {
		t.Fatalf("browse gathering: %v", err)
	}
	gid, err := gathering.U32()
	if err != nil || gid == 0 {
		t.Fatalf("browse gathering ID %d: %v", gid, err)
	}
	param := rmc.NewWriter()
	param.StructOf(0, func(w *rmc.Writer) { w.U32(gid) })
	if resp := joiner.call(ProtoMatchmakeExt, 0x27, param.Bytes()); resp.IsError {
		t.Fatalf("join: %#x", resp.ErrorCode)
	}

	backend.mu.Lock()
	allocated := backend.allocated
	bound := 0
	for _, r := range backend.relays {
		if r.Bound {
			bound++
		}
	}
	backend.mu.Unlock()
	if allocated != 1 || bound != 1 {
		t.Fatalf("allocated=%d bound=%d, want exactly one bound pair", allocated, bound)
	}

	sessionURLs := relayStations(t, mustCall(t, joiner, ProtoMatchMaking, 0x29, u32le(gid)).Body)
	foundRelay, foundDirect := false, false
	for _, s := range sessionURLs {
		u := switchnex.Parse(s)
		if u.Get("address") == "203.0.113.7" && u.Get("port") == "22901" {
			foundRelay = true
			if u.Get("PID") != itoa(host.pid) {
				t.Fatalf("relay station names PID %s, want host %d", u.Get("PID"), host.pid)
			}
		}
		if u.Get("address") == "192.168.1.20" {
			foundDirect = true
		}
	}
	if !foundRelay || !foundDirect {
		t.Fatalf("session URLs relay=%v direct=%v: %q", foundRelay, foundDirect, sessionURLs)
	}

	partURLs := relayStations(t, mustCall(t, joiner, ProtoMatchMaking, 0x10, u32le(gid)).Body)
	foundRelay = false
	for _, s := range partURLs {
		if switchnex.Parse(s).Get("port") == "22901" {
			foundRelay = true
		}
	}
	if !foundRelay {
		t.Fatalf("participants URLs carry no relay station: %q", partURLs)
	}

	list := rmc.NewWriter()
	list.List(1)
	list.U32(gid)
	ext := rmc.NewReader(mustCall(t, joiner, 0x32, 0x04, list.Bytes()).Body)
	if n, err := ext.ListHeader(); err != nil || n != 1 {
		t.Fatal("extended URL list")
	}
	_, group, err := ext.Struct()
	if err != nil {
		t.Fatal(err)
	}
	if id, err := group.U32(); err != nil || id != gid {
		t.Fatal("extended group")
	}
	n, err := group.ListHeader()
	if err != nil {
		t.Fatal(err)
	}
	relays := 0
	for range n {
		url, err := group.String()
		if err != nil {
			t.Fatal(err)
		}
		if switchnex.Parse(url).Get("port") == "22901" {
			relays++
		}
	}
	if relays != 1 {
		t.Fatalf("extended list has %d relay stations", relays)
	}
	if resp := joiner.call(ProtoMatchMakingExt, 0x01, u32le(gid)); resp.IsError {
		t.Fatalf("leave: %#x", resp.ErrorCode)
	}
	backend.mu.Lock()
	released := len(backend.released)
	backend.mu.Unlock()
	if released != 1 {
		t.Fatalf("released=%d, want the pair relay back", released)
	}
}

func mustCall(t *testing.T, c *client, proto uint16, method uint32, body []byte) *rmc.RMCMessage {
	t.Helper()
	resp := c.call(proto, method, body)
	if resp.IsError {
		t.Fatalf("call %#x/%#x: %#x", proto, method, resp.ErrorCode)
	}
	return resp
}

func TestPairRelayProfiles(t *testing.T) {
	t.Setenv("SWITCH_NEX_RELAY_PROBE_ONLY", "")
	t.Setenv("SWITCH_NEX_RELAY_PROBE_TITLES", "")
	t.Setenv("SWITCH_NEX_RELAY_TITLES", "")
	count := 0
	for _, spec := range titles {
		t.Run(spec.name, func(t *testing.T) {
			e := newService(spec, "127.0.0.1", nil, nil).env
			if e.UseRelay || e.RelayProbeOnly {
				t.Fatal("unexpected default relay")
			}
			t.Setenv("SWITCH_NEX_RELAY_TITLES", "unknown, "+spec.name)
			configurePairRelay(e)
			_, eagle := eagleTitles[spec.name]
			if e.UseRelay == eagle || e.RelayProbeOnly {
				t.Fatal("incorrect relay policy")
			}
			t.Setenv("SWITCH_NEX_RELAY_PROBE_TITLES", spec.name)
			configurePairRelay(e)
			if e.UseRelay == eagle || e.RelayProbeOnly == eagle {
				t.Fatal("incorrect probe policy")
			}
			if !eagle {
				count++
			}
		})
	}
	t.Logf("%d peer profiles, %d Eagle profiles", count, len(eagleTitles))
}

func TestNativeDescriptorPrivateOnly(t *testing.T) {
	_, _, svc := start(t, "mario-kart-8-deluxe")
	cfg := `{"title":"mario-kart-8-deluxe","mode":7,"address":"127.0.0.1","port":24000,"address_type":2,"game_server_id":1234}`
	if configureNativeProbe(svc.env, strings.Replace(cfg, "127.0.0.1", "203.0.113.1", 1)) == nil {
		t.Fatal("public measurement accepted")
	}
	if err := configureNativeProbe(svc.env, cfg); err != nil {
		t.Fatal(err)
	}
	if svc.env.NativeProbe.GameServerID != 1234 {
		t.Fatal("probe not configured")
	}
}

func TestNativeRelayPortsAndConfiguration(t *testing.T) {
	// Verify nativeRelayPortOffset (base+4) collides with no title's ports.
	used := map[int]string{}
	for _, tt := range titles {
		for _, off := range []int{0, 1, 2, 3, rankingsPortOffset} {
			used[tt.base+off] = tt.name
		}
	}
	for _, tt := range titles {
		if o, clash := used[tt.base+nativeRelayPortOffset]; clash {
			t.Errorf("%s native relay port %d collides with %s", tt.name, tt.base+nativeRelayPortOffset, o)
		}
	}

	// Disabled by default.
	t.Setenv("SWITCH_NEX_NATIVE_RELAY_TITLES", "")
	_, _, svc := start(t, "super-smash-bros-ultimate")
	if err := configureNativeRelay(svc.env, 22350, "127.0.0.1"); err != nil {
		t.Fatal(err)
	}

	// Mutual exclusion with Eagle.
	t.Setenv("SWITCH_NEX_NATIVE_RELAY_TITLES", "tetris-99")
	_, _, eagleSvc := start(t, "tetris-99")
	if err := configureNativeRelay(eagleSvc.env, 23150, "127.0.0.1"); err == nil {
		t.Fatal("native relay accepted on Eagle title")
	}

	// Enabled explicitly on SSBU with an ephemeral UDP port on loopback.
	t.Setenv("SWITCH_NEX_NATIVE_RELAY_TITLES", "super-smash-bros-ultimate")
	t.Setenv("SWITCH_NEX_NATIVE_RELAY_BIND", "127.0.0.1")
	t.Setenv("SWITCH_NEX_NATIVE_RELAY_PORT", "22354")
	if err := configureNativeRelay(svc.env, 22350, "127.0.0.1"); err != nil {
		t.Fatalf("configureNativeRelay: %v", err)
	}
	t.Cleanup(func() { _ = svc.env.CloseNativeRelay() })
}

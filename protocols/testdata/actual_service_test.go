package protocols

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	real "github.com/openpak/connectivity"
	"github.com/openpak/switch-nex/internal/connectivity"
)

// TestActualServiceRelay supplies local observations explicitly. It tests the
// shared service contract, not native Pia handshake verification.
func TestActualServiceRelay(t *testing.T) {
	socket := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	probe := socket()
	port := probe.LocalAddr().(*net.UDPAddr).Port
	probe.Close()
	token := strings.Repeat("x", 32)
	s, err := real.New(real.Config{BackendTokens: map[string]string{"nex": token}, RelayBindIP: "127.0.0.1", RelayPublicIP: "127.0.0.1", RelayPortMin: port, RelayPortMax: port, AllowPrivateEndpoints: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	c, err := connectivity.New(ts.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	e := relayEnv(nil, c)
	e.Name = "mario-kart-8-deluxe"
	leaseFor(t, e, 101, "192.168.1.1:1234")
	leaseFor(t, e, 202, "192.168.1.2:1234")
	e.RefreshVerifiedRelays()
	e.ensurePairRelay(77, 101, 202)
	if len(e.relayLinks) != 0 {
		t.Fatal("unverified relay advertised")
	}
	ids := []string{}
	keys := map[string]real.ParticipantKey{}
	for _, p := range e.connectivityLeases {
		ids = append(ids, p.ID)
		keys[p.ID] = real.ParticipantKey(p.Key)
	}
	slices.Sort(ids)
	r, err := s.AllocateRelay("nex", real.RelayRequest{Participants: [2]string(ids), TTLSeconds: 120})
	if err != nil {
		t.Fatal(err)
	}
	sockets := []*net.UDPConn{socket(), socket()}
	var endpoints [2]string
	for i, id := range ids {
		endpoints[i] = sockets[i].LocalAddr().String()
		_, err = s.Register("nex", real.RegisterRequest{Key: keys[id], TTLSeconds: 120, Candidates: []real.Candidate{{Endpoint: endpoints[i], Kind: "observed", Destination: r.Endpoint}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = s.BindRelay("nex", r.ID, real.BindRequest{Endpoints: endpoints})
	if err != nil {
		t.Fatal(err)
	}
	e.RefreshVerifiedRelays()
	e.ensurePairRelay(77, 202, 101)
	if len(e.relayLinks[77]) != 1 {
		t.Fatal("missing verified relay")
	}
	addr, _ := net.ResolveUDPAddr("udp4", r.Endpoint)
	for i, c := range sockets {
		_, err = c.WriteToUDP([]byte("test"), addr)
		if err != nil {
			t.Fatal(err)
		}
		other := sockets[1-i]
		other.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 16)
		n, _, err := other.ReadFromUDP(buf)
		if err != nil || string(buf[:n]) != "test" {
			t.Fatal(err)
		}
	}
	e.dropGatheringRelays(77)
}

// Exercise the Harbor socket proof instead of injecting destination observations.
// The local harness stands in for authenticated per-account grant delivery.
func TestActualHarborAdmission(t *testing.T) {
	bin := os.Getenv("HARBOR_RELAY_TEST_CLIENT")
	if bin == "" && os.Getenv("HARBOR_ROUTE_CLIENT") == "" {
		t.Skip("set HARBOR_RELAY_TEST_CLIENT for the cross-client test")
	}
	probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := probe.LocalAddr().(*net.UDPAddr).Port
	probe.Close()
	ip := os.Getenv("LAB_RELAY_IP")
	if ip == "" {
		ip = "127.0.0.1"
	}
	token := strings.Repeat("x", 32)
	s, err := real.New(real.Config{BackendTokens: map[string]string{"nex": token}, RelayBindIP: ip, RelayPublicIP: ip, RelayPortMin: port, RelayPortMax: port, AllowPrivateEndpoints: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	c, err := connectivity.New(ts.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	e := relayEnv(nil, c)
	e.Name = "mario-kart-8-deluxe"
	leaseFor(t, e, 101, "192.168.1.1:1234")
	leaseFor(t, e, 202, "192.168.1.2:1234")
	e.nat.put(101, natStrict)
	e.nat.put(202, natStrict)
	gid := e.Match.create(&Session{OwnerPID: 101, HostPID: 101, MaxParticipants: 4, ParticipationCount: 1})
	g, _ := e.Match.get(gid)
	g.participants[101] = true
	if route := os.Getenv("HARBOR_ROUTE_CLIENT"); route != "" {
		testAutomatic(t, e, g, route, port, ip)
		return
	}
	a, _ := e.relayLeaseID(101)
	b, _ := e.relayLeaseID(202)
	relay, err := c.AllocateRelay(a, b, 120)
	if err != nil {
		t.Fatal(err)
	}
	e.RefreshVerifiedRelays()
	if e.canSeat(g, conn(202)) {
		t.Fatal("unverified pair admitted")
	}
	var procs [2]*exec.Cmd
	for i, id := range relay.Participants {
		grant, err := s.IssueProof("nex", relay.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		procs[i] = exec.Command(bin)
		procs[i].Stdin = strings.NewReader(fmt.Sprintf("%s %s %d\n", grant.Endpoint, grant.Key, i))
		if err := procs[i].Start(); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range procs {
		if err := p.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	e.RefreshVerifiedRelays()
	if !e.canSeat(g, conn(202)) {
		t.Fatal("verified pair rejected")
	}
	e.ensurePairRelays(gid, 202)
	if len(e.relayLinks[gid]) != 1 || e.NetworkSnapshot()["forwarded_bytes"] < 2 {
		t.Fatal("missing verified traffic")
	}
	e.dropGatheringRelays(gid)
	e.RefreshVerifiedRelays()
	if e.canSeat(g, conn(202)) {
		t.Fatal("released pair still eligible")
	}
}

// No relay keys or lease IDs are injected into the clients. The synthetic
// login token stands in for the already validated BAAS token on each side.
func testAutomatic(t *testing.T, e *Env, g *gathering, bin string, port int, ip string) {
	e.HarborLab = true
	e.Match.setOpen(g, true)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/harbor/routes", e.HarborPoll)
	broker := httptest.NewUnstartedServer(mux)
	if ip != "127.0.0.1" {
		broker.Listener.Close()
		ln, err := net.Listen("tcp4", ip+":0")
		if err != nil {
			t.Fatal(err)
		}
		broker.Listener = ln
	}
	broker.Start()
	defer broker.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	var procs []*exec.Cmd
	for i, pid := range []uint64{101, 202} {
		token := strings.Repeat(fmt.Sprint(pid), 16)
		e.RegisterHarborLogin(pid, token)
		cmd := exec.CommandContext(ctx, bin)
		if ip != "127.0.0.1" {
			ns := os.Getenv(fmt.Sprintf("LAB_CLIENT_%d", i+1))
			proxy := exec.CommandContext(ctx, "nsenter", "-t", ns, "-n", "socat", fmt.Sprintf("TCP4-LISTEN:%d,bind=127.0.0.1,reuseaddr,fork", broker.Listener.Addr().(*net.TCPAddr).Port), "TCP4:"+broker.Listener.Addr().String())
			proxy.Stderr = os.Stderr
			if err := proxy.Start(); err != nil {
				t.Fatal(err)
			}
			go proxy.Wait()
			cmd = exec.CommandContext(ctx, "nsenter", "-t", ns, "-n", bin)
		}
		cmd.Env = append(os.Environ(), "HARBOR_RELAY_LAB_IP="+ip, "HARBOR_RELAY_LAB_TITLE="+e.Name, fmt.Sprintf("HARBOR_RELAY_LAB_PORT=%d", broker.Listener.Addr().(*net.TCPAddr).Port))
		cmd.Stdin = strings.NewReader(fmt.Sprintf("%s %d %c\n", token, port, 'A'+i))
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		procs = append(procs, cmd)
	}
	for {
		e.mu.Lock()
		seen := !e.harborUsers[101].seen.IsZero() && !e.harborUsers[202].seen.IsZero()
		e.mu.Unlock()
		if seen {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("clients did not authenticate")
		case <-time.After(25 * time.Millisecond):
		}
	}
	if e.canSeat(g, conn(202)) {
		t.Fatal("admitted before proof")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(100 * time.Millisecond):
				e.RefreshVerifiedRelays()
			}
		}
	}()
	autoMatchmakeWithDispatchLock(e, conn(202), request(ProtoMatchmakeExt, 0x28, nil), &Session{MaxParticipants: 4}, nil, true)
	for _, cmd := range procs {
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}
	cancel()
	<-done
	e.RefreshVerifiedRelays()
	if !g.participants[202] || e.Network.RelayAdmitted.Load() != 1 || e.NetworkSnapshot()["forwarded_bytes"] < 2 {
		t.Fatalf("automatic fallback failed: %v", e.NetworkSnapshot())
	}
	e.dropGatheringRelays(g.sess.GID)
	if e.canSeat(g, conn(202)) || len(e.harborPairs) != 0 {
		t.Fatal("stale snapshot after teardown")
	}
	e.RefreshVerifiedRelays()
	if e.canSeat(g, conn(202)) {
		t.Fatal("release retained admission")
	}
}

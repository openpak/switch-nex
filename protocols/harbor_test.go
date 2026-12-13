package protocols

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/connectivity"
)

func TestHarborGrantScope(t *testing.T) {
	f, c := sharedRelayFixture(t)
	e := relayEnv(f, c)
	e.HarborLab = true
	tokenA, tokenB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for id, token := range map[uint64]string{101: tokenA, 202: tokenB} {
		leaseFor(t, e, id, "192.168.1.1:5000")
		e.RegisterHarborLogin(id, token)
	}
	a, _ := e.relayLeaseID(101)
	b, _ := e.relayLeaseID(202)
	until := time.Now().Add(time.Minute)
	p := &harborPair{players: [2]uint64{101, 202}, leases: [2]string{a, b}, until: until, relay: connectivity.Relay{ID: "pair", ExpiresAt: until}}
	for i, key := range []string{"grant-a", "grant-b"} {
		p.grants[i] = connectivity.ProofGrant{Key: key, ExpiresAt: until}
	}
	k := orderedLeases(a, b)
	e.harborPairs = map[[2]string]*harborPair{k: p}
	poll := func(auth string, code int) string {
		req := httptest.NewRequest("POST", "/v1/harbor/routes?pid=202", nil)
		req.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		e.HarborPoll(w, req)
		if w.Code != code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d", w.Code)
		}
		return w.Body.String()
	}
	authA, authB := relayCredential(e.Name, tokenA), relayCredential(e.Name, tokenB)
	poll(tokenA, 404)
	poll(relayCredential("wrong-title", tokenA), 404)
	for auth, key := range map[string]string{authA: "grant-a", authB: "grant-b"} {
		body := poll(auth, 200)
		if !strings.Contains(body, key) || strings.Count(body, "grant-") != 1 {
			t.Fatal("grant scope")
		}
	}
	e.verified.Store(&relaySnapshot{until: until, pairs: map[[2]string]connectivity.Relay{k: {ID: "pair", Bound: true, ExpiresAt: until}}})
	if body := poll(authB, 200); strings.Contains(body, "grant-") || !strings.Contains(body, `"bound":true`) {
		t.Fatal("bound path leaked its key")
	}
	e.RegisterHarborLogin(101, strings.Repeat("c", 40))
	poll(authA, 404)
	delete(e.connectivityLeases, 202)
	if strings.TrimSpace(poll(authB, 200)) != "[]" {
		t.Fatal("stale lease exposed a route")
	}
}

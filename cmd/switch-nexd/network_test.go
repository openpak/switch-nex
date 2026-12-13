// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"github.com/openpak/switch-nex/protocols"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNetworkStatsAccess(t *testing.T) {
	key := strings.Repeat("x", 32)
	t.Setenv("SWITCH_NEX_DIAGNOSTICS_KEY", key)
	s := service{env: protocols.NewEnv("mario-kart-8-deluxe", "127.0.0.1", 22150)}
	s.env.Network.PunchFailed.Add(3)
	for _, tok := range []string{"", "wrong", key} {
		r := httptest.NewRequest("GET", "/internal/network", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		s.networkStats(w, r)
		if tok != key {
			if w.Code != 404 {
				t.Fatal(w.Code)
			}
			continue
		}
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"punch_failed":3`) || strings.Contains(w.Body.String(), "127.0.0.1") {
			t.Fatal(w.Body.String())
		}
	}
}

// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openpak/switch-nex/protocols"
)

func TestSMB35BoardNames(t *testing.T) {
	cases := []struct {
		board string
		want  string
	}{
		{"r2-100", "35-Player Battle — All-Time Coin Ranking"},
		{"r2-100-s0", "35-Player Battle — Coin Ranking (Week of 2020-07-13)"},
		{"r2-100-s1", "35-Player Battle — Coin Ranking (Week of 2020-07-20)"},
		{"r2-201", "Special Battle #201 — Coin Ranking"},
		{"other", ""},
	}
	for _, tc := range cases {
		if got := boardName("super-mario-bros-35", tc.board); got != tc.want {
			t.Errorf("boardName(%q) = %q, want %q", tc.board, got, tc.want)
		}
	}
}

func TestSMB35EventHTTPEndpoint(t *testing.T) {
	noKey := (&service{env: protocols.NewEnv("super-mario-bros-35", "127.0.0.1", 22160)}).healthMux(nil)
	rec503 := httptest.NewRecorder()
	noKey.ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/internal/v1/events/201/participants", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("unset NX_INTERNAL_KEY: want 503, got %d", rec503.Code)
	}

	h := (&service{env: protocols.NewEnv("super-mario-bros-35", "127.0.0.1", 22160), ids: &identity{key: "nx-secret"}}).healthMux(nil)

	badKey := httptest.NewRequest(http.MethodGet, "/internal/v1/events/201/participants", nil)
	badKey.Header.Set("X-Internal-Key", "wrong")
	rec401 := httptest.NewRecorder()
	h.ServeHTTP(rec401, badKey)
	if rec401.Code != http.StatusUnauthorized || rec401.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("wrong key: %d cc=%q", rec401.Code, rec401.Header().Get("Cache-Control"))
	}

	badID := httptest.NewRequest(http.MethodGet, "/internal/v1/events/0/participants", nil)
	badID.Header.Set("X-Internal-Key", "nx-secret")
	rec400 := httptest.NewRecorder()
	h.ServeHTTP(rec400, badID)
	if rec400.Code != http.StatusBadRequest {
		t.Fatalf("zero id: want 400, got %d", rec400.Code)
	}

	okReq := httptest.NewRequest(http.MethodGet, "/internal/v1/events/201/participants", nil)
	okReq.Header.Set("X-Internal-Key", "nx-secret")
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, okReq)
	if recOK.Code != http.StatusOK || recOK.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("SMB35 participants: %d cc=%q", recOK.Code, recOK.Header().Get("Cache-Control"))
	}
	var body struct {
		Game         string                            `json:"game"`
		EventID      uint32                            `json:"event_id"`
		Namespace    string                            `json:"namespace"`
		Participants []protocols.SMB35EventParticipant `json:"participants"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &body); err != nil || body.Game != "super-mario-bros-35" || body.EventID != 201 || body.Namespace != "switch" {
		t.Fatalf("body: err=%v raw=%s", err, recOK.Body.String())
	}
}

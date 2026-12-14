// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openpak/switch-nex/protocols"
)

func TestArmsAndT99EventHTTPEndpoints(t *testing.T) {
	arms := &service{env: protocols.NewEnv("arms", "127.0.0.1", 22140)}
	hUnset := arms.healthMux(nil)

	rec := httptest.NewRecorder()
	hUnset.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/v1/fests/validate", strings.NewReader(`{}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unset ARMS_FESTA_ADMIN_KEY: want 404, got %d", rec.Code)
	}
	recList := httptest.NewRecorder()
	hUnset.ServeHTTP(recList, httptest.NewRequest(http.MethodGet, "/api/v1/fests.json", nil))
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), `"game":"arms"`) {
		t.Fatalf("GET /api/v1/fests.json: %d %s", recList.Code, recList.Body.String())
	}

	t.Setenv("ARMS_FESTA_ADMIN_KEY", "arms-secret")
	badKey := httptest.NewRequest(http.MethodPost, "/internal/v1/fests/validate", strings.NewReader(`{}`))
	badKey.Header.Set("X-Internal-Key", "wrong")
	rec401 := httptest.NewRecorder()
	hUnset.ServeHTTP(rec401, badKey)
	if rec401.Code != http.StatusUnauthorized || rec401.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("wrong key: %d cc=%q", rec401.Code, rec401.Header().Get("Cache-Control"))
	}

	goodVal := httptest.NewRequest(http.MethodPost, "/internal/v1/fests/validate",
		strings.NewReader(`{"id":12,"title":"Ninjara vs Min Min","start":"2026-12-19T12:00:00Z","duration_minutes":720,"fighter_a":2,"fighter_b":5}`))
	goodVal.Header.Set("X-Internal-Key", "arms-secret")
	recOK := httptest.NewRecorder()
	hUnset.ServeHTTP(recOK, goodVal)
	if recOK.Code != http.StatusOK || !strings.Contains(recOK.Body.String(), `"ok":true`) {
		t.Fatalf("validate failed: %d %s", recOK.Code, recOK.Body.String())
	}

	// Put, list, participants, delete cycle.
	putReq := httptest.NewRequest(http.MethodPut, "/internal/v1/fests",
		strings.NewReader(`{"id":12,"title":"Ninjara vs Min Min","start":"2026-12-19T12:00:00Z","duration_minutes":720,"fighter_a":2,"fighter_b":5}`))
	putReq.Header.Set("X-Internal-Key", "arms-secret")
	recPut := httptest.NewRecorder()
	hUnset.ServeHTTP(recPut, putReq)
	if recPut.Code != http.StatusOK {
		t.Fatalf("PUT failed: %d %s", recPut.Code, recPut.Body.String())
	}

	partReq := httptest.NewRequest(http.MethodGet, "/internal/v1/fests/12/participants", nil)
	partReq.Header.Set("X-Internal-Key", "arms-secret")
	recPart := httptest.NewRecorder()
	hUnset.ServeHTTP(recPart, partReq)
	if recPart.Code != http.StatusOK || !strings.Contains(recPart.Body.String(), `"fest_id":12`) {
		t.Fatalf("participants: %d %s", recPart.Code, recPart.Body.String())
	}

	delReq := httptest.NewRequest(http.MethodDelete, "/internal/v1/fests/12", nil)
	delReq.Header.Set("X-Internal-Key", "arms-secret")
	recDel := httptest.NewRecorder()
	hUnset.ServeHTTP(recDel, delReq)
	if recDel.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", recDel.Code, recDel.Body.String())
	}

	// Tetris 99 participant endpoint gated by NX_INTERNAL_KEY.
	t99NoKey := (&service{env: protocols.NewEnv("tetris-99", "127.0.0.1", 23150)}).healthMux(nil)
	rec503 := httptest.NewRecorder()
	t99NoKey.ServeHTTP(rec503, httptest.NewRequest(http.MethodGet, "/internal/v1/events/99/participants", nil))
	if rec503.Code != http.StatusServiceUnavailable {
		t.Fatalf("unset NX_INTERNAL_KEY: want 503, got %d", rec503.Code)
	}

	t99 := (&service{env: protocols.NewEnv("tetris-99", "127.0.0.1", 23150), ids: &identity{key: "nx-secret"}}).healthMux(nil)
	t99Req := httptest.NewRequest(http.MethodGet, "/internal/v1/events/99/participants", nil)
	t99Req.Header.Set("X-Internal-Key", "nx-secret")
	recT99 := httptest.NewRecorder()
	t99.ServeHTTP(recT99, t99Req)
	if recT99.Code != http.StatusOK || recT99.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("T99 participants: %d cc=%q", recT99.Code, recT99.Header().Get("Cache-Control"))
	}
	var tb struct {
		Game         string                          `json:"game"`
		EventID      uint32                          `json:"event_id"`
		Namespace    string                          `json:"namespace"`
		Participants []protocols.T99EventParticipant `json:"participants"`
	}
	if err := json.Unmarshal(recT99.Body.Bytes(), &tb); err != nil || tb.Game != "tetris-99" || tb.EventID != 99 || tb.Namespace != "switch" {
		t.Fatalf("T99 body: err=%v body=%s", err, recT99.Body.String())
	}
}

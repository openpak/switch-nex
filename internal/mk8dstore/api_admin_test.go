package mk8dstore

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMK8DAdminAuthAndValidation(t *testing.T) {
	unset := (&API{}).Handler()
	rec := httptest.NewRecorder()
	unset.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/v1/tournaments/validate", strings.NewReader(`{}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unset AdminKey status=%d, want 404", rec.Code)
	}

	h := (&API{AdminKey: "top-secret"}).Handler()
	recUnauth := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/tournaments/validate", strings.NewReader(`{}`))
	req.Header.Set("X-Internal-Key", "wrong")
	h.ServeHTTP(recUnauth, req)
	if recUnauth.Code != http.StatusUnauthorized || recUnauth.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("wrong key: code=%d cc=%q", recUnauth.Code, recUnauth.Header().Get("Cache-Control"))
	}

	// Valid request succeeds with synthesized 12-digit code and default attributes.
	validReq := httptest.NewRequest(http.MethodPost, "/internal/v1/tournaments/validate",
		strings.NewReader(`{"name":"Weekend Cup DX","description":"150cc teams","red_team":"Red","blue_team":"Blue","repeat_type":1,"gameset_num":12,"start":"2026-12-19T00:00:00Z","end":"2026-12-21T00:00:00Z"}`))
	validReq.Header.Set("X-Internal-Key", "top-secret")
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, validReq)
	if recOK.Code != http.StatusOK {
		t.Fatalf("valid validate failed: %d %s", recOK.Code, recOK.Body.String())
	}
	var out struct {
		OK  bool               `json:"ok"`
		Cup OfficialCupRequest `json:"cup"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || !is12Digits(out.Cup.CommunityCode) || len(out.Cup.Attributes) != 20 || out.Cup.Attributes[4] != 2 {
		t.Fatalf("unexpected cup validate output: %+v", out)
	}

	// Bad time window fails with 400.
	badReq := httptest.NewRequest(http.MethodPost, "/internal/v1/tournaments/validate",
		strings.NewReader(`{"name":"Bad","start":"2026-12-21T00:00:00Z","end":"2026-12-19T00:00:00Z"}`))
	badReq.Header.Set("X-Internal-Key", "top-secret")
	recBad := httptest.NewRecorder()
	h.ServeHTTP(recBad, badReq)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("reversed dates: want 400, got %d", recBad.Code)
	}

	// Encoded ChunkData exceeding 0x200 (512) bytes fails with 400 even when rune count <= 512.
	tooBigDesc := strings.Repeat("a", 250)
	bigReq := httptest.NewRequest(http.MethodPost, "/internal/v1/tournaments/validate",
		strings.NewReader(`{"name":"Cup","description":"`+tooBigDesc+`","start":"2026-12-19T00:00:00Z","end":"2026-12-21T00:00:00Z"}`))
	bigReq.Header.Set("X-Internal-Key", "top-secret")
	recBig := httptest.NewRecorder()
	h.ServeHTTP(recBig, bigReq)
	if recBig.Code != http.StatusBadRequest || !strings.Contains(recBig.Body.String(), "metadata exceeds 512 bytes") {
		t.Fatalf("oversized metadata: code=%d body=%s", recBig.Code, recBig.Body.String())
	}

	// Encoded ChunkData exactly within 512 bytes passes.
	fitDesc := strings.Repeat("a", 200)
	fitReq := httptest.NewRequest(http.MethodPost, "/internal/v1/tournaments/validate",
		strings.NewReader(`{"name":"Cup","description":"`+fitDesc+`","start":"2026-12-19T00:00:00Z","end":"2026-12-21T00:00:00Z"}`))
	fitReq.Header.Set("X-Internal-Key", "top-secret")
	recFit := httptest.NewRecorder()
	h.ServeHTTP(recFit, fitReq)
	if recFit.Code != http.StatusOK {
		t.Fatalf("fitting metadata: code=%d body=%s", recFit.Code, recFit.Body.String())
	}
}

package mk8dstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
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
	if !out.OK || !is12Digits(out.Cup.CommunityCode) || len(out.Cup.Attributes) != 20 || out.Cup.Attributes[3] != 2 || out.Cup.Attributes[4] != 1 {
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

func TestMK8DOfficialCupDefaultsAndLimits(t *testing.T) {
	start := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	wantAttrs := []int64{1, 3, 1, 1, 1, 1, 1, 1, 3, 1, 1, 0xffffffff, 0xffffffff, 0, 0, 0, 0, 0, 0, 0}

	req := OfficialCupRequest{Name: "Weekend Cup", Start: &start, End: &end}
	d, err := req.normalizeAndValidate()
	if err != nil {
		t.Fatalf("normalize failed: %v", err)
	}
	if !slices.Equal(req.Attributes, wantAttrs) || !slices.Equal(d.Attributes, wantAttrs) {
		t.Fatalf("default attrs = %v, want %v", d.Attributes, wantAttrs)
	}
	if req.RepeatType != 3 || d.RepeatType != 3 ||
		req.GamesetNum != 5 || d.GamesetNum != 5 ||
		req.BattleTime != 4 || d.BattleTime != 4 ||
		req.EndDaytime != 395616 || d.EndDaytime != 395616 ||
		req.EndTime != 4800 || d.EndTime != 4800 {
		t.Fatalf("unexpected Fixed Period defaults: req=%+v d=%+v", req, d)
	}
	if d.Revision != 0x6a || d.Version != 0 {
		t.Fatalf("revision=%#x version=%d, want 0x6a and 0", d.Revision, d.Version)
	}
	meta := EncodeTournamentMetadata(d)
	if !bytes.Equal(meta[2:6], []byte{0x00, 0x01, 0x00, 0x6a}) {
		t.Fatalf("chunk 0 = %x, want 0001006a", meta[2:6])
	}
	// Chunk 1 (version) is emitted last, right before 0xff.
	if !bytes.Equal(meta[len(meta)-8:len(meta)-1], []byte{0x01, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00}) {
		t.Fatalf("chunk 1 = %x, want 01040000000000", meta[len(meta)-8:len(meta)-1])
	}
	if d.CommunityID != 0 {
		t.Fatalf("default community_id = %d, want 0", d.CommunityID)
	}

	// Team cup sets attribute[3]=2 (Team Game) and leaves attribute[4]=1 (Vehicles).
	teamReq := OfficialCupRequest{
		Name:       "Team Cup",
		RedTeam:    "Fire",
		BlueTeam:   "Snow",
		RepeatType: 1,
		Start:      &start,
		End:        &end,
	}
	td, err := teamReq.normalizeAndValidate()
	if err != nil {
		t.Fatalf("team normalize failed: %v", err)
	}
	if td.Attributes[3] != 2 || td.Attributes[4] != 1 {
		t.Fatalf("team attrs[3]=%d attrs[4]=%d, want 2 and 1", td.Attributes[3], td.Attributes[4])
	}
	if td.EndDaytime != 0 || td.EndTime != 0 {
		t.Fatalf("weekly cup should not get Fixed Period end defaults: %d %d", td.EndDaytime, td.EndTime)
	}

	// Rune-length limits: name <= 20 runes, red_team / blue_team <= 12 runes.
	exact := OfficialCupRequest{
		Name:     strings.Repeat("★", 20),
		RedTeam:  strings.Repeat("赤", 12),
		BlueTeam: strings.Repeat("青", 12),
		Start:    &start,
		End:      &end,
	}
	if _, err := exact.normalizeAndValidate(); err != nil {
		t.Fatalf("exact rune limits rejected: %v", err)
	}
	for _, tc := range []struct {
		label string
		mut   func(*OfficialCupRequest)
	}{
		{"name 21 runes", func(r *OfficialCupRequest) { r.Name = strings.Repeat("a", 21) }},
		{"red_team 13 runes", func(r *OfficialCupRequest) { r.RedTeam = strings.Repeat("r", 13) }},
		{"blue_team 13 runes", func(r *OfficialCupRequest) { r.BlueTeam = strings.Repeat("b", 13) }},
	} {
		r := OfficialCupRequest{Name: "OK", Start: &start, End: &end}
		tc.mut(&r)
		if _, err := r.normalizeAndValidate(); !errors.Is(err, ErrBadCup) {
			t.Fatalf("%s: err=%v, want ErrBadCup", tc.label, err)
		}
	}
}

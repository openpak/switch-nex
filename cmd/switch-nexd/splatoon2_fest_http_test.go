// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestSplatoon2FestsEndpoint(t *testing.T) {
	s2 := &service{env: protocols.NewEnv("splatoon-2", "127.0.0.1", 22320), ids: &identity{key: "secret"}}
	s2.env.Ranking = true
	rec := httptest.NewRecorder()
	s2.healthMux(nil).ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/fests.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("splatoon-2 fests: status %d", rec.Code)
	}
	var body struct {
		Game  string                   `json:"game"`
		Fests []protocols.FestivalView `json:"fests"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Game != "s2" || len(body.Fests) != 0 {
		t.Fatalf("unexpected body: %+v", body)
	}

	// Internal participants endpoint: auth + validation + payload.
	noKeySvc := &service{env: protocols.NewEnv("splatoon-2", "127.0.0.1", 22320)}
	recNoKey := httptest.NewRecorder()
	noKeySvc.healthMux(nil).ServeHTTP(recNoKey, httptest.NewRequest("GET", "/internal/v1/fests/9/participants", nil))
	if recNoKey.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing key: want 503, got %d", recNoKey.Code)
	}

	mux := s2.healthMux(nil)
	recUnauth := httptest.NewRecorder()
	mux.ServeHTTP(recUnauth, httptest.NewRequest("GET", "/internal/v1/fests/9/participants", nil))
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("missing header: want 401, got %d", recUnauth.Code)
	}

	badReq := httptest.NewRequest("GET", "/internal/v1/fests/notanumber/participants", nil)
	badReq.Header.Set("X-Internal-Key", "secret")
	recBad := httptest.NewRecorder()
	mux.ServeHTTP(recBad, badReq)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("bad id: want 400, got %d", recBad.Code)
	}

	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) { w.U32(9); w.U8(1) })
	protocols.Dispatch(s2.env, &prudplite.Connection{PID: 0xab}, &rmc.RMCMessage{Protocol: 0x70, MethodID: 0x13, Body: w.Bytes()})

	okReq := httptest.NewRequest("GET", "/internal/v1/fests/9/participants", nil)
	okReq.Header.Set("X-Internal-Key", "secret")
	recOK := httptest.NewRecorder()
	mux.ServeHTTP(recOK, okReq)
	if recOK.Code != http.StatusOK {
		t.Fatalf("participants: want 200, got %d (%s)", recOK.Code, recOK.Body.String())
	}
	if recOK.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control: %q", recOK.Header().Get("Cache-Control"))
	}
	var pbody struct {
		Game         string                          `json:"game"`
		FestID       uint32                          `json:"fest_id"`
		Namespace    string                          `json:"namespace"`
		Participants []protocols.FestivalParticipant `json:"participants"`
	}
	if err := json.Unmarshal(recOK.Body.Bytes(), &pbody); err != nil {
		t.Fatal(err)
	}
	if pbody.Game != "s2" || pbody.FestID != 9 || pbody.Namespace != "switch" || len(pbody.Participants) != 1 || pbody.Participants[0].Subject != "00000000000000ab" {
		t.Fatalf("unexpected participants body: %+v", pbody)
	}

	other := &service{env: protocols.NewEnv("mario-kart-8-deluxe", "127.0.0.1", 22150)}
	rec2 := httptest.NewRecorder()
	other.healthMux(nil).ServeHTTP(rec2, httptest.NewRequest("GET", "/api/v1/fests.json", nil))
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("non-splatoon-2 fests: want 404, got %d", rec2.Code)
	}

	// League & X Power read-only HTTP views.
	for _, ep := range []string{"/api/v1/league.json", "/api/v1/xpower.json"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", ep, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("splatoon-2 %s: status %d", ep, rec.Code)
		}
		recOther := httptest.NewRecorder()
		other.healthMux(nil).ServeHTTP(recOther, httptest.NewRequest("GET", ep, nil))
		if recOther.Code != http.StatusNotFound {
			t.Fatalf("non-splatoon-2 %s: want 404, got %d", ep, recOther.Code)
		}
	}

	// Internal Anemo gear order & PlayLog history endpoints.
	reqPut := httptest.NewRequest("PUT", "/internal/v1/s2/anemo/171", strings.NewReader(`{"gear_kind":2,"gear_id":3000,"main_skill":201,"price":0,"source":"rewards","item_id":"s2-h-1","label":"Studio Headphones"}`))
	reqPut.Header.Set("X-Internal-Key", "secret")
	recPut := httptest.NewRecorder()
	mux.ServeHTTP(recPut, reqPut)
	if recPut.Code != http.StatusOK || !strings.Contains(recPut.Body.String(), `"gear_id":3000`) {
		t.Fatalf("anemo put: status=%d body=%s", recPut.Code, recPut.Body.String())
	}

	// Second PUT queues behind the active order rather than replacing it.
	reqPut2 := httptest.NewRequest("PUT", "/internal/v1/s2/anemo/171", strings.NewReader(`{"gear_kind":1,"gear_id":5006,"main_skill":104,"price":0,"source":"rewards","item_id":"s2-c-1","label":"Black Inky Rider"}`))
	reqPut2.Header.Set("X-Internal-Key", "secret")
	recPut2 := httptest.NewRecorder()
	mux.ServeHTTP(recPut2, reqPut2)
	if recPut2.Code != http.StatusOK || !strings.Contains(recPut2.Body.String(), `"gear_id":3000`) || !strings.Contains(recPut2.Body.String(), `"queue":[`) || !strings.Contains(recPut2.Body.String(), `"gear_id":5006`) {
		t.Fatalf("anemo second put should queue: status=%d body=%s", recPut2.Code, recPut2.Body.String())
	}

	// Bad queue index returns 400.
	reqBadIdx := httptest.NewRequest("DELETE", "/internal/v1/s2/anemo/171?index=5", nil)
	reqBadIdx.Header.Set("X-Internal-Key", "secret")
	recBadIdx := httptest.NewRecorder()
	mux.ServeHTTP(recBadIdx, reqBadIdx)
	if recBadIdx.Code != http.StatusBadRequest {
		t.Fatalf("anemo bad index: want 400, got %d", recBadIdx.Code)
	}

	// Cancelling active order promotes queued 5006; cancelling again leaves pending:null.
	reqDel := httptest.NewRequest("DELETE", "/internal/v1/s2/anemo/171", nil)
	reqDel.Header.Set("X-Internal-Key", "secret")
	recDel := httptest.NewRecorder()
	mux.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK || !strings.Contains(recDel.Body.String(), `"gear_id":5006`) {
		t.Fatalf("anemo delete should promote 5006: status=%d body=%s", recDel.Code, recDel.Body.String())
	}

	reqDel2 := httptest.NewRequest("DELETE", "/internal/v1/s2/anemo/171", nil)
	reqDel2.Header.Set("X-Internal-Key", "secret")
	recDel2 := httptest.NewRecorder()
	mux.ServeHTTP(recDel2, reqDel2)
	if recDel2.Code != http.StatusOK || !strings.Contains(recDel2.Body.String(), `"pending":null`) {
		t.Fatalf("anemo final delete: status=%d body=%s", recDel2.Code, recDel2.Body.String())
	}

	reqPL := httptest.NewRequest("GET", "/internal/v1/s2/playlogs/171", nil)
	reqPL.Header.Set("X-Internal-Key", "secret")
	recPL := httptest.NewRecorder()
	mux.ServeHTTP(recPL, reqPL)
	if recPL.Code != http.StatusOK || !strings.Contains(recPL.Body.String(), `"entries":[]`) {
		t.Fatalf("playlogs get: status=%d body=%s", recPL.Code, recPL.Body.String())
	}
}

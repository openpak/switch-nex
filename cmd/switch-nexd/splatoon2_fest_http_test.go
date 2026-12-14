// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openpak/switch-nex/protocols"
)

func TestSplatoon2FestsEndpoint(t *testing.T) {
	s2 := &service{env: protocols.NewEnv("splatoon-2", "127.0.0.1", 22320)}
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

	other := &service{env: protocols.NewEnv("mario-kart-8-deluxe", "127.0.0.1", 22150)}
	rec2 := httptest.NewRecorder()
	other.healthMux(nil).ServeHTTP(rec2, httptest.NewRequest("GET", "/api/v1/fests.json", nil))
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("non-splatoon-2 fests: want 404, got %d", rec2.Code)
	}
}

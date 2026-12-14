// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/openpak/switch-nex/protocols"
)

func (s *service) registerArmsFestaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/fests.json", s.armsFests)
	mux.HandleFunc("POST /internal/v1/fests/validate", s.armsAdminAuth(s.armsValidateFest))
	mux.HandleFunc("PUT /internal/v1/fests", s.armsAdminAuth(s.armsUpsertFest))
	mux.HandleFunc("DELETE /internal/v1/fests/{id}", s.armsAdminAuth(s.armsDeleteFest))
	mux.HandleFunc("GET /internal/v1/fests/{id}/participants", s.armsAdminAuth(s.armsFestParticipants))
}

func (s *service) armsAdminAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		want := strings.TrimSpace(os.Getenv("ARMS_FESTA_ADMIN_KEY"))
		if want == "" {
			http.NotFound(w, r)
			return
		}
		got := strings.TrimSpace(r.Header.Get("X-Internal-Key"))
		wh := sha256.Sum256([]byte(want))
		gh := sha256.Sum256([]byte(got))
		if subtle.ConstantTimeCompare(wh[:], gh[:]) != 1 {
			writeNoStoreJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		h(w, r)
	}
}

func writeNoStoreJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *service) armsFests(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=15")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"game":  "arms",
		"fests": s.env.ArmsFestaViews(),
	})
}

func (s *service) armsValidateFest(w http.ResponseWriter, r *http.Request) {
	var def protocols.ArmsFestaDef
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&def); err != nil {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json: " + err.Error()})
		return
	}
	if err := def.Validate(); err != nil {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"fest":             def,
		"integer_settings": def.IntegerSettings(),
	})
}

func (s *service) armsUpsertFest(w http.ResponseWriter, r *http.Request) {
	var def protocols.ArmsFestaDef
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&def); err != nil {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json: " + err.Error()})
		return
	}
	view, err := s.env.UpsertArmsFesta(def)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, protocols.ErrBadArmsFesta) {
			status = http.StatusBadRequest
		}
		writeNoStoreJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, map[string]any{"ok": true, "fest": view})
}

func (s *service) armsDeleteFest(w http.ResponseWriter, r *http.Request) {
	id64, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id64 == 0 {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "bad festa id"})
		return
	}
	if !s.env.DeleteArmsFesta(uint32(id64)) {
		writeNoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *service) armsFestParticipants(w http.ResponseWriter, r *http.Request) {
	id64, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id64 == 0 {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "bad festa id"})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, map[string]any{
		"game":         "arms",
		"fest_id":      uint32(id64),
		"namespace":    "switch",
		"participants": s.env.ArmsFestaParticipants(uint32(id64)),
	})
}

// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strconv"
)

func (s *service) registerSMB35EventRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /internal/v1/events/{id}/participants", s.smb35EventParticipants)
}

func (s *service) smb35EventParticipants(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := ""
	if s.ids != nil {
		key = s.ids.key
	}
	if key == "" {
		http.Error(w, "internal key is not configured", http.StatusServiceUnavailable)
		return
	}
	wh := sha256.Sum256([]byte(key))
	gh := sha256.Sum256([]byte(r.Header.Get("X-Internal-Key")))
	if subtle.ConstantTimeCompare(wh[:], gh[:]) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id64, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil || id64 == 0 {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "bad event id"})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, map[string]any{
		"game":         "super-mario-bros-35",
		"event_id":     uint32(id64),
		"namespace":    "switch",
		"participants": s.env.SMB35EventParticipants(uint32(id64)),
	})
}

// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/openpak/switch-nex/protocols"
)

func (s *service) splatoon2FestParticipants(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := ""
	if s.ids != nil {
		key = s.ids.key
	}
	if key == "" {
		http.Error(w, "internal key is not configured", http.StatusServiceUnavailable)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Key")), []byte(key)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id64, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil {
		http.Error(w, "bad festival id", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Game         string                          `json:"game"`
		FestID       uint32                          `json:"fest_id"`
		Namespace    string                          `json:"namespace"`
		Participants []protocols.FestivalParticipant `json:"participants"`
	}{
		Game:         "s2",
		FestID:       uint32(id64),
		Namespace:    "switch",
		Participants: s.env.FestivalParticipants(uint32(id64)),
	})
}

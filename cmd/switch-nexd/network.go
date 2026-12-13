// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os"
)

func (s *service) networkStats(w http.ResponseWriter, r *http.Request) {
	key := os.Getenv("SWITCH_NEX_DIAGNOSTICS_KEY")
	if len(key) < 32 || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(map[string]any{"title": s.env.Name, "transport": "switch-nex", "counters": s.env.NetworkSnapshot()})
}

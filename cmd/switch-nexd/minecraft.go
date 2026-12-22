package main

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"

	"github.com/openpak/switch-nex/protocols"
)

func (s *service) minecraftGatherings(ids *identity) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !ids.enabled() || ids.key == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Key")), []byte(ids.key)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		type world struct {
			protocols.MinecraftWorld
			Account string `json:"host_account"`
		}
		out := []world{}
		for _, g := range s.env.MinecraftWorlds() {
			value, _ := ids.members.Load(g.HostPID)
			who, _ := value.(member)
			if who.AccountID != "" {
				out = append(out, world{g, who.AccountID})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}
}

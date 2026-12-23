package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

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

// The option is absent by default. An explicitly empty or malformed pair
// must not silently open the test host to native joins.
func configureMinecraftPair(env *protocols.Env, raw string, authenticated bool) error {
	host, guest, ok := strings.Cut(raw, ":")
	if !authenticated || !ok || !validMinecraftID(host) || !validMinecraftID(guest) {
		return errors.New("MINECRAFT_BRIDGE_PAIR requires enforced identities, tickets and two distinct 16-digit hexadecimal Switch IDs")
	}
	h, _ := strconv.ParseUint(host, 16, 64)
	g, _ := strconv.ParseUint(guest, 16, 64)
	return env.SetMinecraftPair(h, g)
}

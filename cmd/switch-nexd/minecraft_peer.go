package main

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/openpak/switch-nex/protocols"
)

// The Minecraft service authenticates the Wii U side. Resolve the guest's
// Switch identity from the core account, never a caller-selected Switch PID.
func (ids *identity) minecraftFriend(ctx context.Context, hostPID uint64, hostAcct, guestAcct string) uint64 {
	if guestAcct == "" || hostAcct == guestAcct || hostAcct == "" {
		return 0
	}
	account, ok := ids.accounts.Load(hostPID)
	if !ok {
		return 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ids.url+"/internal/switch/player?account_id="+url.QueryEscape(guestAcct), nil)
	if err != nil {
		return 0
	}
	req.Header.Set("X-Internal-Key", ids.key)
	resp, err := ids.client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	var link player
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&link) != nil || link.AccountID != guestAcct || link.PID == 0 {
		return 0
	}
	host, err := ids.post(map[string]any{"pid": account})
	if err != nil || host.AccountID != hostAcct || host.nexPID() != hostPID || host.Blocks == nil {
		return 0
	}
	for _, f := range host.Friends {
		if f.PID != link.PID || f.BaasUserID == "" {
			continue
		}
		guest, err := ids.post(map[string]any{"baas_user_id": f.BaasUserID})
		if err != nil || guest.AccountID != guestAcct || guest.PID != link.PID || guest.nexPID() != f.nexPID() || guest.Blocks == nil {
			return 0
		}
		if slices.ContainsFunc(guest.Blocks, func(id string) bool { return strings.EqualFold(id, host.BaasUserID) }) ||
			slices.ContainsFunc(host.Blocks, func(id string) bool { return strings.EqualFold(id, guest.BaasUserID) }) ||
			!slices.Contains(guest.friendPIDs(), hostPID) {
			return 0
		}
		return guest.nexPID()
	}
	return 0
}

type minecraftPeerRequest struct {
	Gathering uint32 `json:"gathering"`
	Host      string `json:"host_account"`
	Guest     string `json:"guest_account"`
	Lease     string `json:"lease"`
	CID       uint32 `json:"cid"`
	Port      uint16 `json:"port"`
}

func (s *service) minecraftPeer(ids *identity) http.HandlerFunc {
	key := os.Getenv("MINECRAFT_INTERNAL_KEY")
	station, err := netip.ParseAddrPort(os.Getenv("MINECRAFT_SERVICE_STATION"))
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if !ids.enabled() || ids.key == "" || key == "" || err != nil || !station.Addr().Is4() || station.Addr().IsUnspecified() ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
			http.Error(w, "unauthorized", 401)
			return
		}
		var q minecraftPeerRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&q) != nil || q.Gathering == 0 {
			http.Error(w, "bad request", 400)
			return
		}
		if b, err := hex.DecodeString(q.Lease); err != nil || len(b) != 16 {
			http.Error(w, "bad lease", 400)
			return
		}
		if r.Method == http.MethodDelete {
			s.env.ReleaseMinecraftPeer(q.Gathering, q.Lease)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// The caller can select one of the bridge sockets, never a target address.
		if q.Port < 22970 || q.Port > 22979 || q.CID == 0 {
			http.Error(w, "bad station", 400)
			return
		}
		for _, g := range s.env.MinecraftWorlds() {
			if g.Gathering != q.Gathering {
				continue
			}
			memberValue, _ := ids.members.Load(g.HostPID)
			host, ok := memberValue.(member)
			if !ok || host.AccountID != q.Host {
				break
			}
			guest := ids.minecraftFriend(r.Context(), g.HostPID, q.Host, q.Guest)
			if guest == 0 || r.Context().Err() != nil {
				break
			}
			leg, err := s.env.AdmitMinecraftPeer(protocols.MinecraftPeer{GID: q.Gathering, Host: g.HostPID, Guest: guest, CID: q.CID, Lease: q.Lease, Address: netip.AddrPortFrom(station.Addr(), q.Port)})
			if err != nil {
				break
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(leg)
			return
		}
		http.Error(w, "world unavailable", http.StatusConflict)
	}
}

package main

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/openpak/switch-nex/protocols"
)

// The Minecraft service authenticates the Wii U side. Resolve the guest's
// Switch identity from the core account, never a caller-selected Switch PID.
func (ids *identity) minecraftFriend(ctx context.Context, hostPID uint64, hostAcct, guestAcct string) uint64 {
	// Retry one temporary lookup failure inside the relay's 16s request
	// budget. Always resolve the complete pair again before renewing.
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	guest, err := ids.lookupMinecraftFriend(ctx, hostPID, hostAcct, guestAcct)
	if ctx.Err() == nil && temporaryMinecraftLookup(err) {
		guest, err = ids.lookupMinecraftFriend(ctx, hostPID, hostAcct, guestAcct)
	}
	if err != nil || ctx.Err() != nil {
		return 0
	}
	return guest
}

func temporaryMinecraftLookup(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var status *identityHTTPError
	if !errors.As(err, &status) {
		return false
	}
	switch status.code {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

func (ids *identity) lookupMinecraftFriend(ctx context.Context, hostPID uint64, hostAcct, guestAcct string) (uint64, error) {
	if guestAcct == "" || hostAcct == guestAcct || hostAcct == "" {
		return 0, nil
	}
	account, ok := ids.accounts.Load(hostPID)
	if !ok {
		return 0, nil
	}
	link, err := ids.minecraftLink(ctx, guestAcct)
	if err != nil || link.PID == 0 {
		return 0, err
	}
	host, err := ids.postContext(ctx, map[string]any{"pid": account})
	if err != nil {
		return 0, err
	}
	if host.AccountID != hostAcct || host.nexPID() != hostPID || host.Blocks == nil {
		return 0, nil
	}
	return ids.verifyMinecraftFriend(ctx, host, link)
}

func (ids *identity) minecraftLink(ctx context.Context, guestAcct string) (player, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ids.url+"/internal/switch/player?account_id="+url.QueryEscape(guestAcct), nil)
	if err != nil {
		return player{}, nil
	}
	req.Header.Set("X-Internal-Key", ids.key)
	resp, err := ids.client.Do(req)
	if err != nil {
		return player{}, err
	}
	defer resp.Body.Close()
	var link player
	if resp.StatusCode != 200 {
		return player{}, &identityHTTPError{resp.StatusCode, resp.Status}
	}
	if err := json.NewDecoder(resp.Body).Decode(&link); err != nil {
		return player{}, err
	}
	if link.AccountID != guestAcct || link.PID == 0 {
		return player{}, nil
	}
	return link, nil
}

func (ids *identity) verifyMinecraftFriend(ctx context.Context, host *player, link player) (uint64, error) {
	guestAcct := link.AccountID
	hostPID := host.nexPID()
	for _, f := range host.Friends {
		if f.PID != link.PID || !validMinecraftID(f.BaasUserID) {
			continue
		}
		guest, err := ids.postContext(ctx, map[string]any{"baas_user_id": f.BaasUserID})
		if err != nil {
			return 0, err
		}
		if guest.AccountID != guestAcct || guest.PID != link.PID || !strings.EqualFold(guest.BaasUserID, f.BaasUserID) || guest.Blocks == nil {
			return 0, nil
		}
		if slices.ContainsFunc(guest.Blocks, func(id string) bool { return strings.EqualFold(id, host.BaasUserID) }) ||
			slices.ContainsFunc(host.Blocks, func(id string) bool { return strings.EqualFold(id, guest.BaasUserID) }) ||
			!slices.Contains(guest.friendPIDs(), hostPID) {
			return 0, nil
		}
		return guest.nexPID(), nil
	}
	return 0, nil
}

// A Wii U host has no native Switch connection. Resolve both accounts
// independently and require actual NSA IDs on both sides.
func (ids *identity) minecraftHostPair(ctx context.Context, q minecraftPeerRequest) (uint64, uint64) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if q.Host == "" || q.Guest == "" || q.Host == q.Guest {
		return 0, 0
	}
	link, err := ids.minecraftLink(ctx, q.Host)
	if err != nil || link.PID == 0 {
		return 0, 0
	}
	host, err := ids.postContext(ctx, map[string]any{"pid": link.PID})
	if err != nil || host.PID != link.PID || host.AccountID != q.Host || host.Blocks == nil || !validMinecraftID(host.BaasUserID) {
		return 0, 0
	}
	guest, err := ids.minecraftLink(ctx, q.Guest)
	if err != nil || guest.PID == 0 || guest.PID == host.PID {
		return 0, 0
	}
	pid, err := ids.verifyMinecraftFriend(ctx, host, guest)
	if err != nil || ctx.Err() != nil {
		return 0, 0
	}
	return host.nexPID(), pid
}

func validMinecraftID(id string) bool {
	b, err := hex.DecodeString(id)
	return err == nil && len(b) == 8 && id != "0000000000000000"
}

type minecraftPeerRequest struct {
	Gathering uint32 `json:"gathering"`
	Host      string `json:"host_account"`
	Guest     string `json:"guest_account"`
	Lease     string `json:"lease"`
	CID       uint32 `json:"cid"`
	Port      uint16 `json:"port"`
}

func (s *service) minecraftPeer(ids *identity, reverse bool) http.HandlerFunc {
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
			if reverse {
				s.env.ReleaseMinecraftHost(q.Gathering, q.Lease)
			} else {
				s.env.ReleaseMinecraftPeer(q.Gathering, q.Lease)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// The caller can select one of the bridge sockets, never a target address.
		if q.Port < 22970 || q.Port > 22979 || q.CID == 0 {
			http.Error(w, "bad station", 400)
			return
		}
		if reverse {
			host, guest := ids.minecraftHostPair(r.Context(), q)
			if host != 0 && guest != 0 && r.Context().Err() == nil {
				listing, ok := s.env.ReserveMinecraftHost(protocols.MinecraftPeer{GID: q.Gathering, Host: host, Guest: guest, CID: q.CID, Lease: q.Lease, Address: netip.AddrPortFrom(station.Addr(), q.Port)})
				if ok {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(listing)
					return
				}
			}
			http.Error(w, "world unavailable", http.StatusConflict)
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

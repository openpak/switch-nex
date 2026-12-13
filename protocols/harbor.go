// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/openpak/switch-nex/internal/connectivity"
)

// Only populated after the normal NEX identity and title policy checks.
// State is per title, owned by Env.mu. The login token is never retained.
type harborLogin struct {
	credential    string
	expires, seen time.Time
}
type harborPair struct {
	players [2]uint64
	leases  [2]string
	relay   connectivity.Relay
	grants  [2]connectivity.ProofGrant
	until   time.Time
}
type harborRoute struct {
	ID       string `json:"id"`
	Endpoint string `json:"endpoint"`
	Key      string `json:"key,omitempty"`
	Bound    bool   `json:"bound"`
}

func relayCredential(title, token string) string {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte("openpak-relay-v1/" + title))
	return hex.EncodeToString(m.Sum(nil))
}
func (e *Env) RegisterHarborLogin(pid uint64, token string) {
	if !e.HarborLab || pid == 0 || len(token) < 32 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cleanHarbor(time.Now())
	if e.harborUsers == nil {
		e.harborUsers = map[uint64]harborLogin{}
	}
	existing, known := e.harborUsers[pid]
	credential := relayCredential(e.Name, token)
	if known && existing.credential != credential {
		for k, p := range e.harborPairs {
			if p.players[0] == pid || p.players[1] == pid {
				delete(e.harborPairs, k)
			}
		}
	}
	if !known && len(e.harborUsers) >= 1024 {
		return
	}
	e.harborUsers[pid] = harborLogin{credential: credential, expires: time.Now().Add(time.Hour)}
}

func (e *Env) cleanHarbor(now time.Time) {
	for id, u := range e.harborUsers {
		if !now.Before(u.expires) {
			delete(e.harborUsers, id)
		}
	}
	for k, p := range e.harborPairs {
		if !now.Before(p.until) || !e.currentPair(p) {
			delete(e.harborPairs, k)
		}
	}
}
func (e *Env) currentPair(p *harborPair) bool {
	for i, id := range p.players {
		lease, ok := e.relayLeaseID(id)
		if !ok || lease != p.leases[i] || e.harborUsers[id].credential == "" {
			return false
		}
	}
	return true
}

// HarborPoll is exposed only by a separate loopback listener. No caller
// selects a PID, peer, title, room or relay. Polls also signal client support.
func (e *Env) HarborPoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !e.HarborLab || !ok || len(auth) != 64 || r.Method != "POST" {
		http.NotFound(w, r)
		return
	}
	now := time.Now()
	e.mu.Lock()
	e.cleanHarbor(now)
	var pid uint64
	for id, u := range e.harborUsers {
		if hmac.Equal([]byte(auth), []byte(u.credential)) {
			pid = id
			u.seen = now
			e.harborUsers[id] = u
			break
		}
	}
	routes := []harborRoute{}
	if pid != 0 {
		for _, p := range e.harborPairs {
			if p.relay.ID == "" {
				continue
			}
			for i, id := range p.players {
				if id != pid {
					continue
				}
				bound := e.verifiedPair(p.leases[0], p.leases[1]).ID == p.relay.ID
				if bound {
					p.grants = [2]connectivity.ProofGrant{}
					p.until = p.relay.ExpiresAt
				}
				if !bound && p.grants[i].Key == "" {
					// A previously bound path was revoked. A later search must
					// provision fresh grants, never revive the old UDP tuple.
					delete(e.harborPairs, orderedLeases(p.leases[0], p.leases[1]))
					continue
				}
				if !bound && !now.Before(p.grants[i].ExpiresAt) {
					continue
				}
				routes = append(routes, harborRoute{p.relay.ID, p.relay.Endpoint, p.grants[i].Key, bound})
			}
		}
	}
	e.mu.Unlock()
	if pid == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(routes)
}

// Called only after capacity, password, version and mode match and direct
// NAT compatibility fails. Never wait for connectivity under the store lock.
func (e *Env) prepareHarbor(g *gathering, pid uint64) bool {
	if !e.HarborLab || !e.UseRelay || e.RelayProbeOnly || e.Eagle || e.Connectivity == nil {
		return false
	}
	now := time.Now()
	e.cleanHarbor(now)
	active := func(id uint64) bool { return now.Sub(e.harborUsers[id].seen) < 3*time.Second }
	a, ok := e.relayLeaseID(pid)
	if !active(pid) || !ok {
		return false
	}
	var todo []*harborPair
	wait := false
	for peer := range g.participants {
		if peer == pid || natCompatible(e.nat.get(pid), e.nat.get(peer)) {
			continue
		}
		b, ok := e.relayLeaseID(peer)
		if !ok {
			return false
		}
		if e.verifiedPair(a, b).Bound {
			continue
		}
		if !active(peer) {
			return false
		}
		wait = true
		if e.harborPairs[orderedLeases(a, b)] != nil {
			continue
		}
		todo = append(todo, &harborPair{players: [2]uint64{pid, peer}, leases: [2]string{a, b}, until: now.Add(8 * time.Second)})
	}
	if len(e.harborPairs)+len(todo) > 64 {
		return false
	}
	if e.harborPairs == nil {
		e.harborPairs = map[[2]string]*harborPair{}
	}
	for _, p := range todo {
		k := orderedLeases(p.leases[0], p.leases[1])
		e.harborPairs[k] = p
		go e.provisionHarbor(k, p)
	}
	return wait
}

func (e *Env) provisionHarbor(k [2]string, p *harborPair) {
	relay, err := e.Connectivity.AllocateRelay(k[0], k[1], relayTTLSeconds)
	var grants [2]connectivity.ProofGrant
	if err == nil && !relay.Bound {
		for i, lease := range p.leases {
			grants[i], err = e.Connectivity.IssueProof(relay, lease)
			if err != nil {
				break
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.harborPairs[k] != p {
		return
	}
	if err != nil {
		e.Network.RelayErrors.Add(1)
		return
	}
	p.relay, p.grants = relay, grants
}

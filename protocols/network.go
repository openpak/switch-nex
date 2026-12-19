// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"sync/atomic"
	"time"
)

// Counts are per process and per title. A successful traversal is the client's
// own verdict. Lobby time does not establish that a race was completed.
type NetworkCounters struct {
	LoginOK, LoginFailed, Rooms, Joins, NATRejected, RelayAdmitted atomic.Uint64
	Probes, ProbeErrors, PunchOK, PunchFailed, RelayRequests       atomic.Uint64
	RelayBound, RelayMissing, RelayErrors, RelayProbes             atomic.Uint64
}

func (e *Env) NetworkSnapshot() map[string]uint64 {
	out := map[string]uint64{}
	seen := map[*Env]bool{}
	add := func(env *Env) {
		if seen[env] {
			return
		}
		seen[env] = true
		n := &env.Network
		out["login_ok"] += n.LoginOK.Load()
		out["login_failed"] += n.LoginFailed.Load()
		out["rooms_created"] += n.Rooms.Load()
		out["joins"] += n.Joins.Load()
		out["nat_rejected"] += n.NATRejected.Load()
		out["relay_admitted"] += n.RelayAdmitted.Load()
		out["probe_sent"] += n.Probes.Load()
		out["probe_failed"] += n.ProbeErrors.Load()
		out["punch_ok"] += n.PunchOK.Load()
		out["punch_failed"] += n.PunchFailed.Load()
		out["native_requests"] += n.RelayRequests.Load()
		out["relay_bound"] += n.RelayBound.Load()
		out["relay_missing"] += n.RelayMissing.Load()
		out["relay_errors"] += n.RelayErrors.Load()
		out["relay_probes"] += n.RelayProbes.Load()
		env.mu.Lock()
		defer env.mu.Unlock()
		if env.Match != nil {
			for _, g := range env.Match.all() {
				if len(g.participants) > 1 {
					out["shared_rooms"]++
					out["oldest_room_seconds"] = max(out["oldest_room_seconds"], uint64(max(0, time.Since(g.created)/time.Second)))
				}
			}
		}
	}
	add(e)
	e.nativeRelay.stats(out)
	if snap := e.verified.Load(); snap != nil && time.Now().Before(snap.until) {
		for _, r := range snap.pairs {
			if time.Now().Before(r.ExpiresAt) {
				out["active_pairs"]++
				out["forwarded_bytes"] += r.Forwarded
				out["dropped_packets"] += r.Dropped
			}
		}
	}
	for _, group := range e.playGroups {
		add(group)
	}
	return out
}

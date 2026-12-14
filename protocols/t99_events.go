// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	emit "github.com/openpak/rewards-emit"
)

// T99EventParticipant summarizes one player's Tetris 99 Maximus Cup round appearances.
type T99EventParticipant struct {
	Subject   string    `json:"subject"`
	Rounds    uint32    `json:"rounds"`
	FirstSeen time.Time `json:"first_seen,omitempty"`
	LastSeen  time.Time `json:"last_seen,omitempty"`
}

type t99PlayerStat struct {
	Rounds    uint32    `json:"rounds"`
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
}

type t99EventStore struct {
	mu     sync.Mutex
	events map[uint32]map[uint64]t99PlayerStat
}

func (e *Env) recordT99EventRound(eventID uint32, pids []uint64) {
	if eventID == 0 || len(pids) == 0 {
		return
	}
	e.hydrate()
	now := time.Now().UTC()
	st := &e.t99Events
	updated := make(map[uint64]t99PlayerStat, len(pids))
	st.mu.Lock()
	if st.events == nil {
		st.events = map[uint32]map[uint64]t99PlayerStat{}
	}
	ev := st.events[eventID]
	if ev == nil {
		ev = map[uint64]t99PlayerStat{}
		st.events[eventID] = ev
	}
	for _, pid := range pids {
		if pid == 0 {
			continue
		}
		ps := ev[pid]
		if ps.Rounds == 0 {
			ps.FirstSeen = now
		}
		ps.Rounds++
		ps.LastSeen = now
		ev[pid] = ps
		updated[pid] = ps
	}
	st.mu.Unlock()

	for pid, ps := range updated {
		if b, err := json.Marshal(ps); err == nil {
			e.putBlob(nsT99EventPlayer, fmt.Sprintf("%d/%x", eventID, pid), b)
		}
		if e.Rewards != nil {
			e.Rewards.Event(emit.Event{
				ID:     fmt.Sprintf("t99:event:%d:%d", eventID, pid),
				Metric: "tetris99_maximus_cups_joined",
				Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", pid)},
				Keys:   []string{fmt.Sprintf("t99:%d", eventID)},
			})
		}
	}
}

// T99EventParticipants lists recorded Maximus Cup participants for eventID.
func (e *Env) T99EventParticipants(eventID uint32) []T99EventParticipant {
	e.hydrate()
	st := &e.t99Events
	st.mu.Lock()
	defer st.mu.Unlock()
	ev := st.events[eventID]
	if len(ev) == 0 {
		return []T99EventParticipant{}
	}
	out := make([]T99EventParticipant, 0, len(ev))
	for pid, ps := range ev {
		out = append(out, T99EventParticipant{
			Subject:   fmt.Sprintf("%016x", pid),
			Rounds:    ps.Rounds,
			FirstSeen: ps.FirstSeen,
			LastSeen:  ps.LastSeen,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rounds != out[j].Rounds {
			return out[i].Rounds > out[j].Rounds
		}
		return out[i].Subject < out[j].Subject
	})
	return out
}

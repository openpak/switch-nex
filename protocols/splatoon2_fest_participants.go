// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"fmt"
	"sort"
)

// FestivalParticipant summarizes one player's Splatfest participation in memory.
type FestivalParticipant struct {
	Subject string `json:"subject"`
	Team    uint8  `json:"team"`
	Matches uint64 `json:"matches"`
	Voted   bool   `json:"voted"`
}

// FestivalParticipants returns the recorded participants (voters and match uploaders)
// for a Splatoon 2 festival id, sorted by matches descending then Switch subject ascending.
func (e *Env) FestivalParticipants(id uint32) []FestivalParticipant {
	e.festivals.mu.Lock()
	defer e.festivals.mu.Unlock()
	t := e.festivals.tally(id, false)
	if t == nil {
		return []FestivalParticipant{}
	}
	pids := make(map[uint64]struct{}, len(t.votes)+len(t.matches))
	for pid := range t.votes {
		pids[pid] = struct{}{}
	}
	for pid := range t.matches {
		pids[pid] = struct{}{}
	}
	out := make([]FestivalParticipant, 0, len(pids))
	for pid := range pids {
		team, voted := t.votes[pid]
		if !voted {
			team = t.scoreTeams[pid]
		}
		out = append(out, FestivalParticipant{
			Subject: fmt.Sprintf("%016x", pid),
			Team:    team,
			Matches: t.matches[pid],
			Voted:   voted,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Matches != out[j].Matches {
			return out[i].Matches > out[j].Matches
		}
		return out[i].Subject < out[j].Subject
	})
	return out
}

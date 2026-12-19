// Splatoon 2's Splatfest methods on Ranking (0x70).
//
// Layouts are from the public NintendoClients wiki, "Ranking Protocol (Splatoon 2)"
// (https://github.com/kinnay/NintendoClients/wiki/Ranking-Protocol-(Splatoon-2)), not from a
// capture of this server:
//
//	0x12 (18) GetFestivalResult(festivalId u32) -> FestivalResult
//	0x13 (19) UploadFestivalVote(FestivalUploadVoteParam{festivalId u32, themeId u8}) -> none
//	0x14 (20) UploadFestivalScore(FestivalUploadScoreParam{uniqueId u64, region u8, festivalId u32,
//	          teamId u8, score u32, battleGatheringId u32, battleResult u32, applicationBuffer qBuffer}) -> none
//	0x15 (21) DeleteFestival(festivalId u32) -> none
//
// FestivalResult is written as structure revision 0: festivalId u32, numParticipants u32,
// teamParticipants list<u32>, teamScores list<u32>, updatedTime DateTime. Revision 1 adds a u8 and
// widens the scores to u64; a client that knows revision 1 still reads a revision-0 structure by its
// header version. Which revision the Switch build asks for, and what the wiki's unnamed u8 means,
// are not established.
//
// NOT implemented: 0x19 (25) GetEventMatchResult and 0x18/0x1A (24/26). The wiki lists the names only;
// no request or response layout is public. They stay NotImplemented until a capture shows them
// (docs/splatoon2-fest.md).
//
// These ids collide with other titles' Ranking methods (0x12 GetCompetitionInfo, 0x13 SubmitTime),
// so everything here is gated on the title name.
//
// The team tallies and votes answered to the game are kept in the score store's blob table (persist.go) and survive a restart. Each player's summed
// contribution (the score field of 0x14) is also kept in Env.Scores, board "fest<id>", and served
// through the rankings contract; the first upload per (festival, player) is a splatfests_joined event.
package protocols

import (
	"fmt"
	"log"
	"sort"
	"sync"

	emit "github.com/openpak/rewards-emit"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

// FestivalView is the read-only JSON summary of one recorded Splatoon 2 Splatfest.
type FestivalView struct {
	ID               uint32             `json:"id"`
	Participants     uint32             `json:"participants"`
	TeamParticipants [fest2Teams]uint32 `json:"team_participants"`
	TeamScores       [fest2Teams]uint64 `json:"team_scores"`
	Leader           *int               `json:"leader"`
}

// FestivalViews returns all recorded Splatoon 2 Splatfest tallies, newest ID first.
func (e *Env) FestivalViews() []FestivalView {
	e.hydrate()
	st := &e.festivals
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]FestivalView, 0, len(st.fests))
	for id, t := range st.fests {
		v := FestivalView{ID: id, TeamScores: t.scores}
		for _, team := range t.votes {
			if team < fest2Teams {
				v.TeamParticipants[team]++
				v.Participants++
			}
		}
		var bestScore uint64
		bestIdx := -1
		tied := false
		for i, sc := range v.TeamScores {
			if sc > bestScore {
				bestScore = sc
				bestIdx = i
				tied = false
			} else if sc > 0 && sc == bestScore {
				tied = true
			}
		}
		if bestScore > 0 && !tied && bestIdx >= 0 {
			idx := bestIdx
			v.Leader = &idx
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

const (
	methodRankingS2GetFestivalResult   uint32 = 0x12
	methodRankingS2UploadFestivalVote  uint32 = 0x13
	methodRankingS2UploadFestivalScore uint32 = 0x14
	methodRankingS2DeleteFestival      uint32 = 0x15

	fest2Teams    = 3  // slots in the result lists; a two-team fest leaves the third at zero
	fest2MaxFests = 64 // festivals tracked at once; the client sends ids off the network
)

type festTally struct {
	votes      map[uint64]uint8  // pid -> team voted for (one vote per player)
	scoreTeams map[uint64]uint8  // pid -> latest team from score upload
	matches    map[uint64]uint64 // pid -> number of accepted score uploads
	scores     [fest2Teams]uint64
}

type festivalStore struct {
	mu    sync.Mutex
	fests map[uint32]*festTally
}

func (s *festivalStore) tally(id uint32, create bool) *festTally {
	if s.fests == nil {
		s.fests = map[uint32]*festTally{}
	}
	t := s.fests[id]
	if t == nil && create && len(s.fests) < fest2MaxFests {
		t = &festTally{votes: map[uint64]uint8{}}
		s.fests[id] = t
	}
	return t
}

// festivalResult is the FestivalResult body for a fest (zeros when nothing is recorded).
func (s *festivalStore) festivalResult(id uint32) []byte {
	s.mu.Lock()
	var parts [fest2Teams]uint32
	var scores32 [fest2Teams]uint32
	var scores64 [fest2Teams]uint64
	if t := s.tally(id, false); t != nil {
		for _, team := range t.votes {
			parts[team]++
		}
		for i, v := range t.scores {
			scores64[i] = v
			if v > 0xffffffff {
				v = 0xffffffff
			}
			scores32[i] = uint32(v)
		}
	}
	s.mu.Unlock()
	var total uint32
	for _, p := range parts {
		total += p
	}
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.U32(id)
		w.U32(total)
		w.List(fest2Teams)
		for _, p := range parts {
			w.U32(p)
		}
		w.List(fest2Teams)
		for _, v := range scores32 {
			w.U32(v)
		}
		w.U64(nowDateTime())
		w.U8(0)
		w.List(fest2Teams)
		for _, v := range scores64 {
			w.U64(v)
		}
	})
	return w.Bytes()
}

// rankingSplatoon2 handles the Splatfest methods; ok is false for any other method.
func rankingSplatoon2(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) (resp []byte, ok bool) {
	env.hydrate()
	r := rmc.NewReader(msg.Body)
	st := &env.festivals
	switch msg.MethodID {
	case methodRankingS2GetFestivalResult:
		id, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		return success(msg, st.festivalResult(id)), true

	case methodRankingS2UploadFestivalVote:
		_, in, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		id, e1 := in.U32()
		team, e2 := in.U8()
		if e1 != nil || e2 != nil || team >= fest2Teams {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		st.mu.Lock()
		if t := st.tally(id, true); t != nil {
			t.votes[c.PID] = team // a repeat vote replaces the earlier one
		}
		st.mu.Unlock()
		env.keepFestVote(id, c.PID, team)
		log.Printf("[%s] ranking: pid=%s festival %d vote team=%d", env.Name, redact.Tag(c.PID), id, team)
		return success(msg, nil), true

	case methodRankingS2UploadFestivalScore:
		ver, in, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		uniq, e0 := in.U64()
		_, e1 := in.U8()
		id, e2 := in.U32()
		team, e3 := in.U8()
		score, e4 := in.U32()
		if e0 != nil || e1 != nil || e2 != nil || e3 != nil || e4 != nil || team >= fest2Teams {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if ver >= 1 {
			// v4.0+ sends battleGatheringId, battleResult, applicationBuffer, then clout u32 and mode u8.
			if _, err := in.U32(); err == nil {
				if _, err := in.U32(); err == nil {
					if _, err := in.QBuffer(); err == nil && in.Remaining() >= 5 {
						if clout, err := in.U32(); err == nil {
							_, _ = in.U8()
							if score == 0 && clout > 0 {
								score = clout
							}
						}
					}
				}
			}
		}
		var sums [fest2Teams]uint64
		var matchNum uint64
		st.mu.Lock()
		if t := st.tally(id, true); t != nil {
			t.scores[team] += uint64(score)
			sums = t.scores
			if c.PID != 0 {
				if t.scoreTeams == nil {
					t.scoreTeams = map[uint64]uint8{}
				}
				if t.matches == nil {
					t.matches = map[uint64]uint64{}
				}
				t.scoreTeams[c.PID] = team
				t.matches[c.PID]++
				matchNum = t.matches[c.PID]
			}
		}
		st.mu.Unlock()
		env.keepFestSum(id, sums)
		keepFestivalScore(env, c.PID, id, score)
		// One Splatfest joined per (festival, player); the distinct key is namespaced s2:<id>.
		if env.Rewards != nil && c.PID != 0 {
			who := &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)}
			env.Rewards.Event(emit.Event{
				ID:     fmt.Sprintf("s2:fest:%d:%d", id, c.PID),
				Metric: "splatfests_joined",
				Player: who,
				Keys:   []string{fmt.Sprintf("s2:%d", id)},
			})
			matchEventID := fmt.Sprintf("s2:fest:%d:%d:match:%d", id, c.PID, uniq)
			if uniq == 0 {
				matchEventID = fmt.Sprintf("s2:fest:%d:%d:match:n%d", id, c.PID, matchNum)
			}
			env.Rewards.Event(emit.Event{
				ID:     matchEventID,
				Metric: "splatfest_matches.s2",
				Player: who,
				Delta:  1,
			})
		}
		log.Printf("[%s] ranking: pid=%s festival %d score team=%d +%d", env.Name, redact.Tag(c.PID), id, team, score)
		return success(msg, nil), true

	case methodRankingS2DeleteFestival:
		id, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		st.mu.Lock()
		var voters []uint64
		if t := st.fests[id]; t != nil {
			for pid := range t.votes {
				voters = append(voters, pid)
			}
		}
		delete(st.fests, id)
		st.mu.Unlock()
		for _, pid := range voters {
			env.deleteBlob(nsFestVote, fmt.Sprintf("%d/%x", id, pid))
		}
		env.deleteBlob(nsFestSum, fmt.Sprint(id))
		return success(msg, nil), true
	}
	return rankingSplatoon2Extra(env, c, msg)
}

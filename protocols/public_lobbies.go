package protocols

import "slices"

// PublicLobbies only projects automatically matched sessions from the default
// play group. Never publish direct, code, friend, linked or restricted rooms.
func (e *Env) PublicLobbies() []GatheringView {
	return e.DirectoryLobbies(false)
}

// DirectoryLobbies includes anonymous counts of non-public sessions only
// when the authenticated pilot aggregator explicitly requests them.
func (e *Env) DirectoryLobbies(includePrivate bool) []GatheringView {
	return e.directoryLobbies(includePrivate, nil)
}

// FriendDirectory translates private participants into request-local opaque
// tokens. The returned views still contain zero PIDs and no gathering ID.
func (e *Env) FriendDirectory(token func(uint64) string) ([]GatheringView, [][]string) {
	var proofs [][]string
	rooms := e.directoryLobbies(true, func(ids []uint64) {
		row := make([]string, len(ids))
		for i, id := range ids {
			row[i] = token(id)
		}
		proofs = append(proofs, row)
	})
	return rooms, proofs
}
func (e *Env) directoryLobbies(includePrivate bool, privateSlots func([]uint64)) []GatheringView {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []GatheringView
	if e.Match == nil {
		return out
	}
	for _, g := range e.Match.all() {
		s := g.sess
		// Duck Game 1.0.4 Play World → Find Game uses policy 95 for
		// open automatic matching. Manual Create Game never sets g.auto.
		publicPolicy := s.ParticipationPolicy == 0 || (e.Name == "duck-game" && s.ParticipationPolicy == 95)
		// PICO PARK's public browse selects empty codewords, including
		// sessions created via the game's own Create Room menu.
		publicSource := g.auto || (e.Name == "pico-park" && g.participants[s.HostPID])
		private := !publicSource || !e.Match.isOpen(g) || s.UserPasswordEnabled || s.SystemPasswordEnabled || s.UserPassword != "" || s.CodeWord != "" || !publicPolicy || s.PolicyArgument != 0 || s.ReferGID != 0
		if (private && !includePrivate) || s.MaxParticipants < 2 {
			continue
		}
		v := GatheringView{Private: private, GID: s.GID, Capacity: s.MaxParticipants}
		for pid, in := range g.participants {
			if in {
				v.Participants = append(v.Participants, pid)
			}
		}
		if len(v.Participants) == 0 || len(v.Participants) > int(v.Capacity) {
			continue
		}
		if private {
			if privateSlots != nil {
				privateSlots(v.Participants)
			}
			clear(v.Participants)
			v.GID = 0
		} else {
			slices.Sort(v.Participants)
		}
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b GatheringView) int { return int(a.GID) - int(b.GID) })
	return out
}

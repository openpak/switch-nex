package protocols

import "slices"

// PublicLobbies only projects automatically matched sessions from the default
// play group. Never publish direct, code, friend, linked or restricted rooms.
func (e *Env) PublicLobbies() []GatheringView {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []GatheringView
	if e.Match == nil {
		return out
	}
	for _, g := range e.Match.all() {
		s := g.sess
		if !g.auto || !e.Match.isOpen(g) || s.UserPasswordEnabled || s.SystemPasswordEnabled || s.UserPassword != "" || s.CodeWord != "" || s.ParticipationPolicy != 0 || s.PolicyArgument != 0 || s.ReferGID != 0 || s.MaxParticipants < 2 {
			continue
		}
		v := GatheringView{GID: s.GID, Capacity: s.MaxParticipants}
		for pid, in := range g.participants {
			if in {
				v.Participants = append(v.Participants, pid)
			}
		}
		if len(v.Participants) == 0 || len(v.Participants) > int(v.Capacity) {
			continue
		}
		slices.Sort(v.Participants)
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b GatheringView) int { return int(a.GID) - int(b.GID) })
	return out
}

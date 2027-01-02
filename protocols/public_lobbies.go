package protocols

import (
	"cmp"
	"slices"
)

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
		private := e.privateLobby(g, e.Match.isOpen(g))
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
			v.Mode = publicLobbyMode(e.Name, s.GameMode)
			slices.Sort(v.Participants)
		}
		out = append(out, v)
	}
	slices.SortStableFunc(out, func(a, b GatheringView) int { return int(a.GID) - int(b.GID) })
	return out
}

func (e *Env) privateLobby(g *gathering, open bool) bool {
	s := g.sess
	// Nintendo Switch NEX uses ParticipationPolicy 0 (unset) or 95 (0x5F,
	// AcceptAll / global public) for open automatic matchmaking (verified on
	// MK8D Worldwide, Duck Game Play World, and Risk of Rain Returns Quickplay).
	// Friends-only (98), private (96), custom (3), password, code, closed, and
	// manual Create Lobby rooms remain private. MK8D GameMode 5 (tournaments)
	// stays excluded because tournaments can be code-restricted.
	publicPolicy := s.ParticipationPolicy == 0 || s.ParticipationPolicy == rorrPolicyGlobal
	mk8dTournament := e.Name == "mario-kart-8-deluxe" && s.GameMode == 5
	// PICO PARK's public browse selects empty codewords, including
	// sessions created via the game's own Create Room menu.
	publicSource := g.auto || (e.Name == "pico-park" && g.participants[s.HostPID])
	return g.pair != nil || mk8dTournament || !publicSource || !open || s.UserPasswordEnabled || s.SystemPasswordEnabled || s.UserPassword != "" || s.CodeWord != "" || !publicPolicy || s.PolicyArgument != 0 || s.ReferGID != 0
}

// publicLobbyMode maps verified Switch NEX GameMode IDs to plain player-facing
// lobby type labels. Unknown or unverified modes return "" so raw numbers never
// leak to players.
func publicLobbyMode(title string, gameMode uint32) string {
	switch title {
	case "splatoon-2":
		switch gameMode {
		case 0:
			return "Regular Battle"
		case 1:
			return "Ranked Battle"
		case 2:
			return "Splatfest Battle"
		case 20:
			return "Salmon Run"
		}
	case "mario-kart-8-deluxe":
		switch gameMode {
		case 1:
			return "Worldwide Race"
		case 2:
			return "Regional Race"
		case 3:
			return "Worldwide Battle"
		case 4:
			return "Regional Battle"
		}
	case "super-mario-maker-2":
		switch gameMode {
		case 1:
			return "Multiplayer Versus"
		case 11:
			return "Multiplayer Co-op"
		}
	case "arms":
		switch {
		case ArmsIsPartyMatch(gameMode):
			return "Party Match"
		case ArmsIsRankedMatch(gameMode):
			return "Ranked Match"
		case gameMode == 11 || gameMode == 111 || gameMode == 1011 || gameMode == 1111:
			return "Party Crash"
		}
	case "super-smash-bros-ultimate":
		if gameMode == 1 {
			return "Quickplay"
		}
	case "super-mario-bros-35":
		switch {
		case gameMode == 10000:
			return "35-Player Battle"
		case gameMode >= 20000:
			return "Special Battle"
		}
	case "risk-of-rain-returns":
		if gameMode == 2 {
			return "Quickplay"
		}
	case "speedrunners":
		switch gameMode {
		case 0:
			return "Ranked"
		case 1:
			return "Quick Match"
		}
	case "mario-party-superstars":
		if gameMode == 1 {
			return "Worldwide"
		}
	case "duck-game":
		return "Play World"
	}
	return ""
}

// StaffGatheringView contains sensitive room details for internal inspection only.
type StaffGatheringView struct {
	Private      bool
	Capacity     uint16
	GID          uint32
	HostPID      uint64
	Participants []uint64
	Open         bool
	CodeWord     string
	HasPassword  bool
	Password     string
	GameMode     uint32
	Policy       uint32
	Description  string
}

// StaffDirectory snapshots every occupied gathering, including closed rooms.
func (e *Env) StaffDirectory() []StaffGatheringView {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []StaffGatheringView
	if e.Match == nil {
		return out
	}
	for _, g := range e.Match.all() {
		var participants []uint64
		for pid, in := range g.participants {
			if in {
				participants = append(participants, pid)
			}
		}
		if len(participants) == 0 {
			continue
		}
		slices.Sort(participants)
		s := g.sess
		open := e.Match.isOpen(g)
		out = append(out, StaffGatheringView{
			Private: e.privateLobby(g, open), Capacity: s.MaxParticipants,
			GID: s.GID, HostPID: s.HostPID, Participants: participants,
			Open: open, CodeWord: s.CodeWord,
			HasPassword: s.UserPasswordEnabled || s.SystemPasswordEnabled || s.UserPassword != "",
			Password:    s.UserPassword, GameMode: s.GameMode,
			Policy: s.ParticipationPolicy, Description: s.Description,
		})
	}
	slices.SortFunc(out, func(a, b StaffGatheringView) int { return cmp.Compare(a.GID, b.GID) })
	return out
}

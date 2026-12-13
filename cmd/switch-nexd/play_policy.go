package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"

	"github.com/openpak/switch-nex/internal/mk8dstore"
	"github.com/openpak/switch-nex/protocols"
)

// Operator-managed enrolments for stock clients. Loaded before serving, immutable
// until restart. Only verified NEX principals participate, never names or IPs.
type playGroup struct {
	Mode              string   `json:"mode"`
	Group             string   `json:"group"`
	ConsentingPlayers []string `json:"consenting_players"`
}

var groupID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func (s *service) configurePlayGroups(t title, path string) error {
	if path == "" {
		return nil
	}
	if t.name != "mario-kart-8-deluxe" || !*requireIdentity || !s.ids.enabled() || !s.secure.RequireTicket {
		return fmt.Errorf("play groups require MK8D, verified identities and mandatory tickets")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var groups []playGroup
	if err := d.Decode(&groups); err != nil {
		return err
	}
	if len(groups) == 0 || d.Decode(new(any)) != io.EOF {
		return fmt.Errorf("expected a nonempty array of play groups")
	}
	members := make(map[uint64]*protocols.Env)
	seen := make(map[string]bool)
	for i, g := range groups {
		if (g.Mode != "private" && g.Mode != "modded") || !groupID.MatchString(g.Group) || seen[g.Group] || len(g.ConsentingPlayers) == 0 {
			return fmt.Errorf("invalid or duplicate play group at index %d", i)
		}
		seen[g.Group] = true
		e := protocols.NewEnv(t.name, s.env.StationAddress, t.base)
		t.env(e)
		e.StationScheme = s.env.StationScheme
		e.Connectivity = s.env.Connectivity
		e.UseRelay, e.RelayProbeOnly = s.env.UseRelay, s.env.RelayProbeOnly
		// Deliberately omit public profiles, ghost storage, rewards and competitions.
		if g.Mode == "modded" {
			st, ok := s.env.MK8D.(*mk8dstore.Store)
			if !ok || st.Core == nil {
				return fmt.Errorf("modded play requires the MK8D leaderboard core")
			}
			e.ModdedCourses = st.Core.ModdedCourses(g.Group)
		}
		for _, raw := range g.ConsentingPlayers {
			pid, err := strconv.ParseUint(raw, 16, 64)
			if err != nil || len(raw) != 16 || pid == 0 || members[pid] != nil {
				return fmt.Errorf("invalid or duplicate player in group %d", i)
			}
			members[pid] = e
		}
	}
	s.env.BindPlayGroups(members, s.secure)
	return nil
}

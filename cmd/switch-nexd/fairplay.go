// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/openpak/switch-nex/internal/fairplay"
	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/rmc"
)

// A room is evidence of shared presence, never proof of a race result.
// Only account links from successful BAAS verification are eligible.
func (s *service) watchFairPlay() {
	if !fairplay.Enabled() || !s.ids.enabled() || !*requireIdentity || s.env.Match == nil {
		return
	}
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for range tick.C {
		for _, room := range s.env.FairPlayRooms() {
			if len(room.Players) < 2 {
				continue
			}
			q := fairplay.Request{Op: "match", Title: s.env.Name, Session: room.ID}
			for _, p := range room.Players {
				pid, err := strconv.ParseUint(p.Subject, 16, 64)
				if err != nil {
					continue
				}
				if raw, ok := s.ids.members.Load(pid); ok {
					m := raw.(member)
					q.Players = append(q.Players, fairplay.Player{Account: m.AccountID, Name: m.Nickname})
				}
			}
			if len(q.Players) >= 2 {
				fairplay.Check(context.Background(), q)
			}
		}
	}
}

func loginPolicy(title, account, ai, av, latest string, old bool) uint32 {
	if account == "" || !fairplay.Enabled() {
		return 0
	}
	q := fairplay.Request{Kind: "matchmaking", Title: title, Account: account}
	mismatch := title == "mario-kart-8-deluxe" && ai != "0100152000022000"
	if old || mismatch || !protocols.IsAppVersion(av) {
		q.Kind = "version"
		q.Reason = "Missing or inconsistent application version or title"
		if old {
			q.Reason = fmt.Sprintf("Outdated application version, latest %s", latest)
		}
	}
	d, _ := fairplay.Check(context.Background(), q)
	if d.Restricted {
		return rmc.ResultAccountDisabled
	}
	if d.Enforce && title == "mario-kart-8-deluxe" && (mismatch || !protocols.IsAppVersion(av)) {
		return rmc.ResultAppVersionOld
	}
	return 0
}

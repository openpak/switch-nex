// SPDX-License-Identifier: AGPL-3.0-only
package mk8dstore

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/openpak/switch-nex/internal/fairplay"
)

// GhostReviewer checks only completed public replays, off the RMC lock.
// A different best time may reflect upload ordering, so this is evidence only.
func (a *API) GhostReviewer() func(uint64, uint64) {
	if !fairplay.Enabled() || a.Store.Core == nil || (a.CoreDS == nil && a.Blobs == nil) {
		return nil
	}
	type job struct{ owner, id uint64 }
	queue := make(chan job, 128)
	go func() {
		for j := range queue {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			a.reviewGhost(ctx, j.owner, j.id)
			cancel()
		}
	}()
	return func(owner, id uint64) {
		select {
		case queue <- job{owner, id}:
		default:
		}
	}
}
func (a *API) reviewGhost(ctx context.Context, owner, id uint64) {
	o, err := a.visible(ctx, id)
	if err != nil || o.Owner != owner {
		return
	}
	v := a.classify(ctx, o)
	if v.board == unassigned || v.ms <= 0 {
		return
	}
	score, ok := a.Store.Core.PlayerScore(ctx, int64(v.board), owner)
	if !ok || score == v.ms {
		return
	}
	acct, err := a.Store.Core.C.Account(ctx, owner)
	if err != nil {
		return
	}
	fairplay.Check(ctx, fairplay.Request{Kind: "ghost", Account: acct, Title: MK8DTitle.Key, Board: strconv.Itoa(v.board), Session: strconv.FormatUint(id, 10), Reason: fmt.Sprintf("Public replay %d ms, current best %d ms", v.ms, score)})
}

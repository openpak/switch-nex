package mk8dstore

import (
	"context"
	"strconv"
	"sync"
	"time"

	"github.com/openpak/switch-nex/internal/lb"
)

const (
	nameResolveConcurrency = 8
	nameResolveTimeout     = 1500 * time.Millisecond
)

func (a *API) nameResolver() lb.NameResolver {
	if a == nil {
		return nil
	}
	if a.Names != nil {
		return a.Names
	}
	if a.Store != nil && a.Store.Core != nil && a.Store.Core.C != nil && a.Store.Core.C.Names != nil {
		return a.Store.Core.C.Names
	}
	return nil
}

func parsePID(s string) uint64 {
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// resolvePIDs resolves unique non-zero Switch PIDs to OpenPak display names with bounded
// concurrency and a short overall timeout. Errors and timeouts are ignored so read API responses
// never fail due to account-core lookups.
func (a *API) resolvePIDs(ctx context.Context, pids []uint64) map[uint64]string {
	r := a.nameResolver()
	if r == nil || len(pids) == 0 {
		return nil
	}
	uniq := make([]uint64, 0, len(pids))
	seen := make(map[uint64]struct{}, len(pids))
	for _, pid := range pids {
		if pid == 0 {
			continue
		}
		if _, ok := seen[pid]; ok {
			continue
		}
		seen[pid] = struct{}{}
		uniq = append(uniq, pid)
	}
	if len(uniq) == 0 {
		return nil
	}
	timeout := a.nameTimeout
	if timeout <= 0 {
		timeout = nameResolveTimeout
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	out := make(map[uint64]string, len(uniq))
	if len(uniq) == 1 {
		if name, err := r.DisplayNameByPID(rctx, uniq[0]); err == nil && name != "" {
			out[uniq[0]] = name
		}
		return out
	}

	workers := min(nameResolveConcurrency, len(uniq))
	jobs := make(chan uint64, len(uniq))
	for _, pid := range uniq {
		jobs <- pid
	}
	close(jobs)

	var mu sync.Mutex
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for pid := range jobs {
				if rctx.Err() != nil {
					return
				}
				if name, err := r.DisplayNameByPID(rctx, pid); err == nil && name != "" {
					mu.Lock()
					out[pid] = name
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return out
}

func (a *API) fillTournamentOwnerNames(ctx context.Context, ts []tournament) {
	var pids []uint64
	for i := range ts {
		if ts[i].Official {
			continue
		}
		if pid := parsePID(ts[i].Owner); pid != 0 {
			pids = append(pids, pid)
		}
	}
	names := a.resolvePIDs(ctx, pids)
	if len(names) == 0 {
		return
	}
	for i := range ts {
		if ts[i].Official {
			continue
		}
		if pid := parsePID(ts[i].Owner); pid != 0 {
			ts[i].OwnerName = names[pid]
		}
	}
}

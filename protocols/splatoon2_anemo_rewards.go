// SPDX-License-Identifier: AGPL-3.0-only

package protocols

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	s2AnemoMaxQueue        = 200
	s2RewardsSyncThrottle  = 2 * time.Second
	s2CatalogCacheTTL      = 30 * time.Minute
	s2RewardsHTTPTimeout   = 3 * time.Second
)

type s2RewardsSyncEntry struct {
	etag      string
	checkedAt time.Time
}

type s2RewardsSyncState struct {
	mu      sync.Mutex
	cache   map[uint64]s2RewardsSyncEntry
	catMu   sync.Mutex
	labels  map[string]string
	catAt   time.Time
	catBase string
}

var s2RewardsHTTPClient = &http.Client{
	Timeout:       s2RewardsHTTPTimeout,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
}

func s2RewardsConfig() (baseURL, key string) {
	baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("REWARDS_URL")), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(os.Getenv("REWARDS_EVENTS_URL")), "/")
	}
	key = strings.TrimSpace(os.Getenv("REWARDS_KEY"))
	if key == "" {
		if f := strings.TrimSpace(os.Getenv("REWARDS_KEY_FILE")); f != "" {
			if b, err := os.ReadFile(f); err == nil {
				key = strings.TrimSpace(string(b))
			}
		}
	}
	if key == "" {
		key = strings.TrimSpace(os.Getenv("REWARDS_EVENTS_KEY"))
	}
	if key == "" {
		if f := strings.TrimSpace(os.Getenv("REWARDS_EVENTS_KEY_FILE")); f != "" {
			if b, err := os.ReadFile(f); err == nil {
				key = strings.TrimSpace(string(b))
			}
		}
	}
	return baseURL, key
}

// parseS2GameRef parses "<gear_kind>:<gear_id>:<main_skill>:<in_game_price>" from Rewards.
// Splatoon 2 allows price == 0 (free pickup at Murch for Rewards gear).
func parseS2GameRef(ref string) (AnemoOrder, bool) {
	parts := strings.Split(strings.TrimSpace(ref), ":")
	if len(parts) != 4 {
		return AnemoOrder{}, false
	}
	var vals [4]int32
	for i, p := range parts {
		n, err := strconv.ParseInt(p, 10, 32)
		if err != nil || n < 0 {
			return AnemoOrder{}, false
		}
		vals[i] = int32(n)
	}
	if vals[0] > 2 {
		return AnemoOrder{}, false
	}
	return AnemoOrder{
		GearKind:  vals[0],
		GearID:    vals[1],
		MainSkill: vals[2],
		Price:     vals[3],
		Source:    "rewards",
		GameRef:   strings.TrimSpace(ref),
	}, true
}

func fallbackS2RewardsLabel(itemID string, gearID int32) string {
	s := strings.TrimSpace(itemID)
	for _, prefix := range []string{
		"splatoon-2-head-",
		"splatoon-2-clothes-",
		"splatoon-2-shoes-",
		"splatoon-2-",
	} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	hasLetter := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasLetter = true
			break
		}
	}
	if !hasLetter {
		return fmt.Sprintf("Gear #%d", gearID)
	}
	words := strings.Fields(strings.ReplaceAll(s, "-", " "))
	for i, w := range words {
		if len(w) > 0 {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

func sameAnemoOrder(a, b AnemoOrder) bool {
	if a.ItemID != "" && b.ItemID != "" {
		return a.ItemID == b.ItemID
	}
	return a.GearKind == b.GearKind && a.GearID == b.GearID && a.MainSkill == b.MainSkill && a.Source == b.Source
}

type s2RewardsOwnedItem struct {
	GameRef    string `json:"game_ref"`
	Slot       string `json:"slot"`
	ItemID     string `json:"item"`
	Source     string `json:"source"`
	AcquiredAt string `json:"acquired_at"`
}

type s2RewardsInventoryResp struct {
	Frozen bool                 `json:"frozen"`
	Owned  []s2RewardsOwnedItem `json:"owned"`
}

func (s *s2RewardsSyncState) lookupLabel(ctx context.Context, baseURL, itemID string, gearID int32) string {
	s.catMu.Lock()
	fresh := s.catBase == baseURL && time.Since(s.catAt) < s2CatalogCacheTTL && len(s.labels) > 0
	if fresh {
		name := s.labels[itemID]
		s.catMu.Unlock()
		if name != "" {
			return name
		}
		return fallbackS2RewardsLabel(itemID, gearID)
	}
	recentAttempt := s.catBase == baseURL && time.Since(s.catAt) < time.Minute
	s.catMu.Unlock()

	if !recentAttempt {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/catalog?kind=game_cosmetic", nil)
		if err == nil {
			resp, err := s2RewardsHTTPClient.Do(req)
			now := time.Now()
			if err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var cat struct {
						Items []struct {
							ID   string `json:"id"`
							Name string `json:"name"`
							Game *struct {
								GameID string `json:"game_id"`
							} `json:"game"`
						} `json:"items"`
					}
					if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&cat) == nil {
						labels := map[string]string{}
						for _, it := range cat.Items {
							if it.Game != nil && it.Game.GameID == "splatoon-2" && it.ID != "" && it.Name != "" {
								labels[it.ID] = it.Name
							}
						}
						s.catMu.Lock()
						s.labels = labels
						s.catAt = now
						s.catBase = baseURL
						name := labels[itemID]
						s.catMu.Unlock()
						if name != "" {
							return name
						}
						return fallbackS2RewardsLabel(itemID, gearID)
					}
				}
			}
			s.catMu.Lock()
			s.catAt = now
			s.catBase = baseURL
			s.catMu.Unlock()
		}
	}
	return fallbackS2RewardsLabel(itemID, gearID)
}

func (s *s2RewardsSyncState) forgetPIDs(pids []uint64) {
	s.mu.Lock()
	for _, p := range pids {
		delete(s.cache, p)
	}
	s.mu.Unlock()
}

// syncS2Rewards fetches the player's owned Splatoon 2 Rewards gear (ETag-cached) and queues any
// newly redeemed items for Murch delivery, promoting into Pending if empty. Non-fatal on error.
func (e *Env) syncS2Rewards(ctx context.Context, pid uint64, forceRevalidate bool) {
	if pid == 0 {
		return
	}
	baseURL, key := s2RewardsConfig()
	if baseURL == "" || key == "" {
		return
	}

	syncState := &e.s2Companion.rewardsSync
	now := time.Now()
	syncState.mu.Lock()
	if syncState.cache == nil {
		syncState.cache = map[uint64]s2RewardsSyncEntry{}
	}
	cached := syncState.cache[pid]
	syncState.mu.Unlock()
	if !forceRevalidate && !cached.checkedAt.IsZero() && now.Sub(cached.checkedAt) < s2RewardsSyncThrottle {
		return
	}

	reqCtx, cancel := context.WithTimeout(ctx, s2RewardsHTTPTimeout)
	defer cancel()
	q := url.Values{}
	q.Set("namespace", "switch")
	q.Set("subject", fmt.Sprintf("%016x", pid))
	q.Set("game", "splatoon-2")
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+"/internal/v1/adapter/inventory?"+q.Encode(), nil)
	if err != nil {
		return
	}
	req.Header.Set("X-Internal-Key", key)
	if cached.etag != "" {
		req.Header.Set("If-None-Match", cached.etag)
	}
	resp, err := s2RewardsHTTPClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		syncState.mu.Lock()
		syncState.cache[pid] = s2RewardsSyncEntry{etag: cached.etag, checkedAt: now}
		syncState.mu.Unlock()
		return
	}
	if resp.StatusCode != http.StatusOK {
		return
	}

	var inv s2RewardsInventoryResp
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&inv); err != nil {
		return
	}
	etag := resp.Header.Get("ETag")
	syncState.mu.Lock()
	syncState.cache[pid] = s2RewardsSyncEntry{etag: etag, checkedAt: now}
	syncState.mu.Unlock()

	if inv.Frozen || len(inv.Owned) == 0 {
		return
	}

	owned := append([]s2RewardsOwnedItem(nil), inv.Owned...)
	sort.Slice(owned, func(i, j int) bool {
		if owned[i].AcquiredAt != owned[j].AcquiredAt {
			return owned[i].AcquiredAt < owned[j].AcquiredAt
		}
		return owned[i].ItemID < owned[j].ItemID
	})

	var cands []AnemoOrder
	for _, it := range owned {
		if it.ItemID == "" {
			continue
		}
		ord, ok := parseS2GameRef(it.GameRef)
		if !ok {
			continue
		}
		ord.ItemID = it.ItemID
		ord.OrderedAt = now.UTC()
		cands = append(cands, ord)
	}
	if len(cands) == 0 {
		return
	}

	e.hydrate()
	st := &e.s2Companion
	st.mu.Lock()
	cur := st.anemo[pid]
	var needIdx []int
	for i, c := range cands {
		if cur == nil || cur.Delivered == nil {
			needIdx = append(needIdx, i)
			continue
		}
		if _, seen := cur.Delivered[c.ItemID]; !seen {
			needIdx = append(needIdx, i)
		}
	}
	st.mu.Unlock()
	if len(needIdx) == 0 {
		return
	}

	for _, i := range needIdx {
		cands[i].Label = syncState.lookupLabel(reqCtx, baseURL, cands[i].ItemID, cands[i].GearID)
	}

	st.mu.Lock()
	if st.anemo == nil {
		st.anemo = map[uint64]*AnemoStatus{}
	}
	cur = st.anemo[pid]
	if cur == nil {
		cur = &AnemoStatus{}
		st.anemo[pid] = cur
	}
	if cur.Delivered == nil {
		cur.Delivered = map[string]int64{}
	}
	changed := false
	ts := now.UTC().Unix()
	for _, i := range needIdx {
		ord := cands[i]
		if _, seen := cur.Delivered[ord.ItemID]; seen {
			continue
		}
		cur.Delivered[ord.ItemID] = ts
		changed = true

		if cur.Pending != nil && sameAnemoOrder(*cur.Pending, ord) {
			continue
		}
		dup := false
		for _, existing := range cur.Queue {
			if sameAnemoOrder(existing, ord) {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if cur.Pending == nil {
			cp := ord
			cur.Pending = &cp
		} else if len(cur.Queue) < s2AnemoMaxQueue {
			cur.Queue = append(cur.Queue, ord)
		}
	}
	var snap AnemoStatus
	if changed {
		snap = cloneAnemoStatus(cur)
	}
	st.mu.Unlock()

	if changed {
		e.keepS2Anemo(pid, snap)
	}
}

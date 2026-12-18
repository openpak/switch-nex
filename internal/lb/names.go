package lb

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
)

const (
	defaultNameTTL         = 5 * time.Minute
	defaultNegativeNameTTL = 60 * time.Second
	defaultNameCacheSize   = 4096
)

// NameResolver resolves OpenPak display names for account IDs and Switch PIDs.
type NameResolver interface {
	DisplayName(ctx context.Context, accountID string) (string, error)
	DisplayNameByPID(ctx context.Context, pid uint64) (string, error)
}

// NameCache resolves and caches OpenPak display names (falling back to handle when display_name
// is empty) using the account core's Identity and Links services.
//
// Positive answers are cached for 5 minutes and not-found/empty answers for 60 seconds, bounded
// to 4096 entries (evicting expired entries first, then the earliest-expiring entry). Transient
// errors and cancellations are not cached.
type NameCache struct {
	id         Identity
	accounts   accountv1.IdentityClient
	posTTL     time.Duration
	negTTL     time.Duration
	maxEntries int
	now        func() time.Time

	mu sync.Mutex
	m  map[string]cached
}

// NewNameCache constructs a bounded, TTL-cached display-name resolver. Either client may be nil;
// lookups that lack a required client return "", nil.
func NewNameCache(id Identity, accounts accountv1.IdentityClient) *NameCache {
	return &NameCache{
		id:         id,
		accounts:   accounts,
		posTTL:     defaultNameTTL,
		negTTL:     defaultNegativeNameTTL,
		maxEntries: defaultNameCacheSize,
		now:        time.Now,
		m:          map[string]cached{},
	}
}

func (n *NameCache) clock() time.Time {
	if n.now != nil {
		return n.now()
	}
	return time.Now()
}

func (n *NameCache) get(k string) (string, time.Time, bool) {
	now := n.clock()
	n.mu.Lock()
	defer n.mu.Unlock()
	c, ok := n.m[k]
	if !ok || !now.Before(c.exp) {
		return "", time.Time{}, false
	}
	return c.v, c.exp, true
}

func (n *NameCache) put(k, v string, exp time.Time) {
	now := n.clock()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.m == nil {
		n.m = map[string]cached{}
	}
	if _, exists := n.m[k]; !exists && n.maxEntries > 0 && len(n.m) >= n.maxEntries {
		for ek, ec := range n.m {
			if !now.Before(ec.exp) {
				delete(n.m, ek)
			}
		}
		for len(n.m) >= n.maxEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for ek, ec := range n.m {
				if first || ec.exp.Before(oldestExp) {
					oldestKey, oldestExp, first = ek, ec.exp, false
				}
			}
			delete(n.m, oldestKey)
		}
	}
	n.m[k] = cached{v: v, exp: exp}
}

func (n *NameCache) displayNameWithExpiry(ctx context.Context, accountID string) (string, time.Time, error) {
	if n == nil || n.accounts == nil {
		return "", time.Time{}, nil
	}
	keyID := strings.ToLower(strings.TrimSpace(accountID))
	if keyID == "" {
		return "", time.Time{}, nil
	}
	k := "a" + keyID
	if v, exp, ok := n.get(k); ok {
		return v, exp, nil
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := n.accounts.GetAccount(rctx, &accountv1.GetAccountRequest{AccountId: accountID})
	if status.Code(err) == codes.NotFound {
		exp := n.clock().Add(n.negTTL)
		n.put(k, "", exp)
		return "", exp, nil
	}
	if err != nil {
		return "", time.Time{}, err
	}
	name := strings.TrimSpace(resp.GetDisplayName())
	if name == "" {
		name = strings.TrimSpace(resp.GetHandle())
	}
	ttl := n.posTTL
	if name == "" {
		ttl = n.negTTL
	}
	exp := n.clock().Add(ttl)
	n.put(k, name, exp)
	return name, exp, nil
}

// DisplayName returns the cached display name (or handle) for an OpenPak account id.
func (n *NameCache) DisplayName(ctx context.Context, accountID string) (string, error) {
	name, _, err := n.displayNameWithExpiry(ctx, accountID)
	return name, err
}

// DisplayNameByPID returns the cached display name (or handle) for a 64-bit Switch PID.
func (n *NameCache) DisplayNameByPID(ctx context.Context, pid uint64) (string, error) {
	if n == nil || pid == 0 || n.id == nil || n.accounts == nil {
		return "", nil
	}
	k := "p" + subject(pid)
	if v, _, ok := n.get(k); ok {
		return v, nil
	}
	acct, err := n.id.Account(ctx, pid)
	if errors.Is(err, ErrNoLink) {
		n.put(k, "", n.clock().Add(n.negTTL))
		return "", nil
	}
	if err != nil {
		return "", err
	}
	name, exp, err := n.displayNameWithExpiry(ctx, acct)
	if err != nil {
		return "", err
	}
	if !exp.IsZero() {
		n.put(k, name, exp)
	}
	return name, nil
}

package lb

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
)

type stubIdentity struct {
	accountv1.IdentityClient
	mu    sync.Mutex
	calls map[string]int
	fn    func(ctx context.Context, accountID string) (*accountv1.GetAccountResponse, error)
}

func (s *stubIdentity) GetAccount(ctx context.Context, r *accountv1.GetAccountRequest, _ ...grpc.CallOption) (*accountv1.GetAccountResponse, error) {
	s.mu.Lock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[r.GetAccountId()]++
	s.mu.Unlock()
	return s.fn(ctx, r.GetAccountId())
}

func (s *stubIdentity) count(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[id]
}

type stubIDMap struct {
	mu    sync.Mutex
	calls map[uint64]int
	fn    func(ctx context.Context, pid uint64) (string, error)
}

func (s *stubIDMap) Account(ctx context.Context, pid uint64) (string, error) {
	s.mu.Lock()
	if s.calls == nil {
		s.calls = map[uint64]int{}
	}
	s.calls[pid]++
	s.mu.Unlock()
	return s.fn(ctx, pid)
}

func (s *stubIDMap) PID(context.Context, string) (uint64, error) { return 0, ErrNoLink }

func (s *stubIDMap) count(pid uint64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[pid]
}

func TestNameCacheHitNegativeExpiryAndTransient(t *testing.T) {
	now := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	var transientErr error = status.Error(codes.Unavailable, "down")
	ident := &stubIdentity{
		fn: func(_ context.Context, id string) (*accountv1.GetAccountResponse, error) {
			switch id {
			case "acct-1":
				return &accountv1.GetAccountResponse{AccountId: id, DisplayName: "  Toad  "}, nil
			case "acct-handle":
				return &accountv1.GetAccountResponse{AccountId: id, Handle: "luigi"}, nil
			case "acct-empty":
				return &accountv1.GetAccountResponse{AccountId: id}, nil
			case "acct-missing":
				return nil, status.Error(codes.NotFound, "nope")
			case "acct-flaky":
				if transientErr != nil {
					return nil, transientErr
				}
				return &accountv1.GetAccountResponse{AccountId: id, DisplayName: "Peach"}, nil
			default:
				return nil, status.Error(codes.NotFound, "nope")
			}
		},
	}
	ids := &stubIDMap{
		fn: func(_ context.Context, pid uint64) (string, error) {
			switch pid {
			case 1:
				return "acct-1", nil
			case 2:
				return "", ErrNoLink
			default:
				return "", errors.New("boom")
			}
		},
	}

	nc := NewNameCache(ids, ident)
	nc.now = func() time.Time { return now }
	ctx := context.Background()

	// Positive hit + trim + cache reuse.
	if got, err := nc.DisplayName(ctx, "acct-1"); err != nil || got != "Toad" {
		t.Fatalf("acct-1 = %q, %v", got, err)
	}
	if got, err := nc.DisplayName(ctx, "acct-1"); err != nil || got != "Toad" || ident.count("acct-1") != 1 {
		t.Fatalf("cached acct-1 = %q, %v, calls=%d", got, err, ident.count("acct-1"))
	}

	// PID lookup shares the cached account result (no extra GetAccount call) and caches PID hit.
	if got, err := nc.DisplayNameByPID(ctx, 1); err != nil || got != "Toad" || ident.count("acct-1") != 1 || ids.count(1) != 1 {
		t.Fatalf("pid 1 = %q, %v, acctCalls=%d idCalls=%d", got, err, ident.count("acct-1"), ids.count(1))
	}
	if got, err := nc.DisplayNameByPID(ctx, 1); err != nil || got != "Toad" || ids.count(1) != 1 {
		t.Fatalf("cached pid 1 = %q, %v, idCalls=%d", got, err, ids.count(1))
	}

	// Handle fallback.
	if got, err := nc.DisplayName(ctx, "acct-handle"); err != nil || got != "luigi" {
		t.Fatalf("acct-handle = %q, %v", got, err)
	}

	// Negative caching for NotFound, empty name, and unlinked PID (60s TTL).
	if got, err := nc.DisplayName(ctx, "acct-missing"); err != nil || got != "" {
		t.Fatalf("acct-missing = %q, %v", got, err)
	}
	if got, err := nc.DisplayName(ctx, "acct-missing"); err != nil || got != "" || ident.count("acct-missing") != 1 {
		t.Fatalf("cached acct-missing = %q, %v, calls=%d", got, err, ident.count("acct-missing"))
	}
	if got, err := nc.DisplayName(ctx, "acct-empty"); err != nil || got != "" {
		t.Fatalf("acct-empty = %q, %v", got, err)
	}
	if got, err := nc.DisplayName(ctx, "acct-empty"); err != nil || got != "" || ident.count("acct-empty") != 1 {
		t.Fatalf("cached acct-empty = %q, %v, calls=%d", got, err, ident.count("acct-empty"))
	}
	if got, err := nc.DisplayNameByPID(ctx, 2); err != nil || got != "" {
		t.Fatalf("pid 2 = %q, %v", got, err)
	}
	if got, err := nc.DisplayNameByPID(ctx, 2); err != nil || got != "" || ids.count(2) != 1 {
		t.Fatalf("cached pid 2 = %q, %v, idCalls=%d", got, err, ids.count(2))
	}

	// Transient error is NOT cached.
	if _, err := nc.DisplayName(ctx, "acct-flaky"); err == nil {
		t.Fatal("expected error for acct-flaky")
	}
	transientErr = nil
	if got, err := nc.DisplayName(ctx, "acct-flaky"); err != nil || got != "Peach" || ident.count("acct-flaky") != 2 {
		t.Fatalf("recovered acct-flaky = %q, %v, calls=%d", got, err, ident.count("acct-flaky"))
	}

	// Advance past 60s negative TTL: negative entries expire, positive entries remain cached.
	now = now.Add(61 * time.Second)
	if _, err := nc.DisplayName(ctx, "acct-missing"); err != nil || ident.count("acct-missing") != 2 {
		t.Fatalf("expired acct-missing calls=%d err=%v", ident.count("acct-missing"), err)
	}
	if _, err := nc.DisplayNameByPID(ctx, 2); err != nil || ids.count(2) != 2 {
		t.Fatalf("expired pid 2 calls=%d err=%v", ids.count(2), err)
	}
	if got, err := nc.DisplayName(ctx, "acct-1"); err != nil || got != "Toad" || ident.count("acct-1") != 1 {
		t.Fatalf("still-valid acct-1 = %q, %v, calls=%d", got, err, ident.count("acct-1"))
	}

	// Advance past 5m positive TTL: positive entry expires (both account and PID).
	now = now.Add(4 * time.Minute)
	if got, err := nc.DisplayName(ctx, "acct-1"); err != nil || got != "Toad" || ident.count("acct-1") != 2 {
		t.Fatalf("expired acct-1 = %q, %v, calls=%d", got, err, ident.count("acct-1"))
	}
	if got, err := nc.DisplayNameByPID(ctx, 1); err != nil || got != "Toad" || ids.count(1) != 2 {
		t.Fatalf("expired pid 1 = %q, %v, idCalls=%d", got, err, ids.count(1))
	}
}

func TestNameCacheEvictsExpiredFirstThenOldest(t *testing.T) {
	now := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	ident := &stubIdentity{
		fn: func(_ context.Context, id string) (*accountv1.GetAccountResponse, error) {
			if id == "miss" {
				return nil, status.Error(codes.NotFound, "none")
			}
			return &accountv1.GetAccountResponse{AccountId: id, DisplayName: "name-" + id}, nil
		},
	}
	nc := NewNameCache(nil, ident)
	nc.maxEntries = 2
	nc.now = func() time.Time { return now }
	ctx := context.Background()

	_, _ = nc.DisplayName(ctx, "miss") // exp t+60s
	now = now.Add(10 * time.Second)
	_, _ = nc.DisplayName(ctx, "keep") // exp t+310s

	// Expire "miss", insert "new": "miss" is evicted, "keep" stays.
	now = now.Add(60 * time.Second)
	_, _ = nc.DisplayName(ctx, "new") // exp t+370s
	if len(nc.m) != 2 {
		t.Fatalf("len=%d, want 2", len(nc.m))
	}
	if _, _, ok := nc.get("akeep"); !ok {
		t.Fatal("expected live entry 'keep' to stay when expired entry was evicted")
	}

	// Now both "keep" (t+310s) and "new" (t+370s) are live; inserting "third" evicts earliest-expiring ("keep").
	now = now.Add(10 * time.Second)
	_, _ = nc.DisplayName(ctx, "third")
	if len(nc.m) != 2 {
		t.Fatalf("len=%d, want 2", len(nc.m))
	}
	if _, _, ok := nc.get("akeep"); ok {
		t.Fatal("expected earliest-expiring entry 'keep' to be evicted")
	}
	if _, _, ok := nc.get("anew"); !ok {
		t.Fatal("expected fresher entry 'new' to remain")
	}
}

func TestClientDisplayNameNilSafe(t *testing.T) {
	var c *Client
	if got, err := c.DisplayName(context.Background(), "a"); err != nil || got != "" {
		t.Fatalf("nil client DisplayName: %q %v", got, err)
	}
	if got, err := (&Client{}).DisplayNameByPID(context.Background(), 1); err != nil || got != "" {
		t.Fatalf("empty client DisplayNameByPID: %q %v", got, err)
	}
}

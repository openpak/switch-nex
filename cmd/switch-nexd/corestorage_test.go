package main

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
	"github.com/openpak/switch-nex/protocols"
)

type spyTitleStorageServer struct {
	tspb.UnimplementedTitleStorageServer
	mu      sync.Mutex
	key     string
	mapped  []*tspb.MapTitleRequest
	upserts []*tspb.UpsertTitleRequest
}

func (s *spyTitleStorageServer) MapTitle(ctx context.Context, req *tspb.MapTitleRequest) (*tspb.MapTitleResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if md, ok := metadata.FromIncomingContext(ctx); ok && s.key != "" {
		if vals := md.Get("x-internal-key"); len(vals) == 0 || vals[0] != s.key {
			return nil, grpc.ErrServerStopped
		}
	}
	s.mapped = append(s.mapped, req)
	return &tspb.MapTitleResponse{}, nil
}

func (s *spyTitleStorageServer) UpsertTitle(ctx context.Context, req *tspb.UpsertTitleRequest) (*tspb.TitleInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upserts = append(s.upserts, req)
	return &tspb.TitleInfo{Title: req.GetTitle()}, nil
}

func clearCoreDataStoreEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"SWITCH_NEX_CORE_STORAGE",
		"SWITCH_NEX_TITLE_STORAGE_ADDR",
		"SWITCH_NEX_TITLE_STORAGE_KEY",
		"TITLE_STORAGE_INTERNAL_KEY",
		"SWITCH_NEX_CORE_ADDR",
		"SWITCH_NEX_CORE_KEY",
		"MK8D_CORE_ADDR",
		"MK8D_CORE_KEY",
		"ACCOUNT_GRPC_ADDR",
		"ACCOUNT_INTERNAL_KEY",
	} {
		t.Setenv(k, "")
	}
}

func TestCoreStorageFlagParsing(t *testing.T) {
	clearCoreDataStoreEnv(t)
	if coreStorageEnabled("datastore") {
		t.Fatal("default must be off")
	}
	t.Setenv("SWITCH_NEX_CORE_STORAGE", " rankings , DataStore ")
	if !coreStorageEnabled("datastore") {
		t.Fatal("case-insensitive comma-separated datastore should match")
	}
	if coreStorageEnabled("messaging") {
		t.Fatal("unlisted store should not match")
	}
}

func TestConfigureCoreDataStoreDefaultOff(t *testing.T) {
	clearCoreDataStoreEnv(t)
	for _, tt := range titles {
		env := protocols.NewEnv(tt.name, "127.0.0.1", tt.base)
		if tt.env != nil {
			tt.env(env)
		}
		ds, err := configureCoreDataStore(env)
		if err != nil || ds != nil || env.CoreDataStore != nil {
			t.Fatalf("%s: default off should leave CoreDataStore nil, got ds=%v err=%v", tt.name, ds, err)
		}
	}
}

func TestConfigureCoreDataStoreFailFastValidation(t *testing.T) {
	clearCoreDataStoreEnv(t)
	t.Setenv("SWITCH_NEX_CORE_STORAGE", "datastore")

	mkEnv := func(name string) *protocols.Env {
		for _, tt := range titles {
			if tt.name == name {
				e := protocols.NewEnv(tt.name, "127.0.0.1", tt.base)
				if tt.env != nil {
					tt.env(e)
				}
				return e
			}
		}
		t.Fatalf("unknown title %s", name)
		return nil
	}

	// Non-DataStore title does not fail even when flag is set.
	if ds, err := configureCoreDataStore(mkEnv("duck-game")); err != nil || ds != nil {
		t.Fatalf("non-DataStore title duck-game should be ignored, got ds=%v err=%v", ds, err)
	}

	// Missing SWITCH_NEX_TITLE_STORAGE_ADDR fails fast on DataStore titles (including MK8D).
	for _, name := range []string{"mario-kart-8-deluxe", "super-mario-odyssey", "super-smash-bros-ultimate", "splatoon-2", "super-mario-maker-2"} {
		if _, err := configureCoreDataStore(mkEnv(name)); err == nil || !strings.Contains(err.Error(), "SWITCH_NEX_TITLE_STORAGE_ADDR") {
			t.Fatalf("%s: want SWITCH_NEX_TITLE_STORAGE_ADDR error, got %v", name, err)
		}
	}

	// Missing title-storage key fails fast.
	t.Setenv("SWITCH_NEX_TITLE_STORAGE_ADDR", "127.0.0.1:20231")
	if _, err := configureCoreDataStore(mkEnv("super-mario-odyssey")); err == nil || !strings.Contains(err.Error(), "TITLE_STORAGE_INTERNAL_KEY") {
		t.Fatalf("want missing title-storage key error, got %v", err)
	}

	// Fallback TITLE_STORAGE_INTERNAL_KEY satisfies title-storage key, then fails fast on missing core addr.
	t.Setenv("TITLE_STORAGE_INTERNAL_KEY", "ts-key")
	if _, err := configureCoreDataStore(mkEnv("super-mario-odyssey")); err == nil || !strings.Contains(err.Error(), "SWITCH_NEX_CORE_ADDR") {
		t.Fatalf("want missing SWITCH_NEX_CORE_ADDR error, got %v", err)
	}

	// Core addr without core key fails fast.
	t.Setenv("SWITCH_NEX_CORE_ADDR", "127.0.0.1:20101")
	if _, err := configureCoreDataStore(mkEnv("super-mario-odyssey")); err == nil || !strings.Contains(err.Error(), "SWITCH_NEX_CORE_KEY") {
		t.Fatalf("want missing SWITCH_NEX_CORE_KEY error, got %v", err)
	}
}

func TestConfigureCoreDataStoreConnectsAndRegisters(t *testing.T) {
	clearCoreDataStoreEnv(t)

	spy := &spyTitleStorageServer{key: "shared-ts-secret"}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	tspb.RegisterTitleStorageServer(gs, spy)
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)

	t.Setenv("SWITCH_NEX_CORE_STORAGE", "datastore")
	t.Setenv("EXPANDED_KEY", "shared-ts-secret")
	t.Setenv("SWITCH_NEX_TITLE_STORAGE_ADDR", ln.Addr().String())
	t.Setenv("TITLE_STORAGE_INTERNAL_KEY", "$EXPANDED_KEY")
	t.Setenv("MK8D_CORE_ADDR", "127.0.0.1:20101")
	t.Setenv("MK8D_CORE_KEY", "core-secret")

	// Count how many titles support core DataStore and confirm every one wires & registers.
	var covered []string
	for _, tt := range titles {
		env := protocols.NewEnv(tt.name, "127.0.0.1", tt.base)
		if tt.env != nil {
			tt.env(env)
		}
		ds, err := configureCoreDataStore(env)
		if err != nil {
			t.Fatalf("%s: unexpected error: %v", tt.name, err)
		}
		if titleSupportsCoreDataStore(env) {
			if ds == nil || env.CoreDataStore == nil || ds.Friends == nil {
				t.Fatalf("%s: expected CoreDataStore attached with Friends hook", tt.name)
			}
			covered = append(covered, tt.name)
		} else if ds != nil || env.CoreDataStore != nil {
			t.Fatalf("%s: non-DataStore title should not attach CoreDataStore", tt.name)
		}
	}

	if len(covered) != 17 {
		t.Fatalf("expected 17 DataStore titles covered, got %d (%v)", len(covered), covered)
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.mapped) != len(covered) || len(spy.upserts) != len(covered) {
		t.Fatalf("expected %d MapTitle and UpsertTitle calls, got %d / %d", len(covered), len(spy.mapped), len(spy.upserts))
	}
	for _, u := range spy.upserts {
		if u.GetCrossNetwork() != tspb.Tristate_TRISTATE_FALSE {
			t.Fatalf("title %s should be cross_network=false", u.GetTitle())
		}
		if u.GetTitle() == "super-smash-bros-ultimate" || u.GetTitle() == "animal-crossing-new-horizons" {
			if u.GetMaxObjectBytes() != 32<<20 || u.GetQuotaBytes() != 256<<20 {
				t.Fatalf("%s upsert = max %d quota %d, want 32MiB / 256MiB", u.GetTitle(), u.GetMaxObjectBytes(), u.GetQuotaBytes())
			}
		}
	}
}

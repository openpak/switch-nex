package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/internal/lb"
	"github.com/openpak/switch-nex/protocols"
)

const coreDataStoreFlag = "datastore"

// coreStorageEnabled reports whether SWITCH_NEX_CORE_STORAGE (comma separated) names store.
// Off by default so deployed titles keep their existing local/stub storage until explicitly flipped.
func coreStorageEnabled(store string) bool {
	for _, s := range strings.Split(os.Getenv("SWITCH_NEX_CORE_STORAGE"), ",") {
		if strings.EqualFold(strings.TrimSpace(s), store) {
			return true
		}
	}
	return false
}

// titleSupportsCoreDataStore reports whether the title serves NEX DataStore (0x73).
// Mario Kart 8 Deluxe leaves env.DataStore at DSOff until ghost storage is attached, so it is
// included here explicitly so flipping SWITCH_NEX_CORE_STORAGE=datastore does not need MK8D_S3_ENDPOINT.
func titleSupportsCoreDataStore(env *protocols.Env) bool {
	return env.DataStore != protocols.DSOff || env.Name == "mario-kart-8-deluxe"
}

func firstEnv(getenv func(string) string, keys ...string) string {
	for _, k := range keys {
		if v := getenv(k); v != "" {
			return v
		}
	}
	return ""
}

// configureCoreDataStore attaches the core title-storage DataStore adapter to env when
// SWITCH_NEX_CORE_STORAGE names "datastore" and the title serves DataStore (0x73).
//
// Required environment variables when enabled (passed through os.ExpandEnv):
//
//	SWITCH_NEX_TITLE_STORAGE_ADDR   title-storage gRPC address (e.g. openpak-title-storage:20231)
//	SWITCH_NEX_TITLE_STORAGE_KEY    title-storage internal key (falls back to TITLE_STORAGE_INTERNAL_KEY)
//	SWITCH_NEX_CORE_ADDR            account core Links gRPC address (falls back to MK8D_CORE_ADDR, ACCOUNT_GRPC_ADDR)
//	SWITCH_NEX_CORE_KEY             account core internal key (falls back to MK8D_CORE_KEY, ACCOUNT_INTERNAL_KEY)
//
// Missing settings return an error so main refuses to start rather than silently keeping local/stub storage.
func configureCoreDataStore(env *protocols.Env) (*coredatastore.Store, error) {
	if !coreStorageEnabled(coreDataStoreFlag) || !titleSupportsCoreDataStore(env) {
		return nil, nil
	}
	getenv := func(k string) string { return os.ExpandEnv(os.Getenv(k)) }

	tsAddr := getenv("SWITCH_NEX_TITLE_STORAGE_ADDR")
	tsKey := firstEnv(getenv, "SWITCH_NEX_TITLE_STORAGE_KEY", "TITLE_STORAGE_INTERNAL_KEY")
	if tsAddr == "" || tsKey == "" {
		return nil, fmt.Errorf("SWITCH_NEX_TITLE_STORAGE_ADDR and SWITCH_NEX_TITLE_STORAGE_KEY (or TITLE_STORAGE_INTERNAL_KEY) are required")
	}

	coreAddr := firstEnv(getenv, "SWITCH_NEX_CORE_ADDR", "MK8D_CORE_ADDR", "ACCOUNT_GRPC_ADDR")
	coreKey := firstEnv(getenv, "SWITCH_NEX_CORE_KEY", "MK8D_CORE_KEY", "ACCOUNT_INTERNAL_KEY")
	if coreAddr == "" || coreKey == "" {
		return nil, fmt.Errorf("SWITCH_NEX_CORE_ADDR (or MK8D_CORE_ADDR / ACCOUNT_GRPC_ADDR) and SWITCH_NEX_CORE_KEY (or MK8D_CORE_KEY / ACCOUNT_INTERNAL_KEY) are required")
	}

	cfg := coredatastore.Config{
		Title:   env.Name,
		Name:    env.Name,
		Network: lb.Network,
	}
	// Smash replays/stages and ACNH 3.0+ Slumber Islands (up to 3 slots, 20 MiB heap)
	// exceed the default 4 MiB object / 32 MiB quota limits.
	if env.Name == "super-smash-bros-ultimate" || env.Name == "animal-crossing-new-horizons" {
		cfg.MaxObjectBytes = 32 << 20
		cfg.QuotaBytes = 256 << 20
	}
	ds, err := coredatastore.Dial(cfg, tsAddr, tsKey, coreAddr, coreKey)
	if err != nil {
		return nil, err
	}
	ds.Friends = env.FriendPIDs
	env.CoreDataStore = ds

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ds.Register(ctx); err != nil {
		// The mapping is durable in title-storage once created, so a core that is momentarily
		// unreachable at boot fails DataStore calls rather than taking down the title's matchmaking.
		log.Printf("[%s] core datastore: register: %v (DataStore calls fail until title-storage answers)", env.Name, err)
	} else {
		log.Printf("[%s] core datastore on: title-storage, network %s", env.Name, lb.Network)
	}
	return ds, nil
}

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"strings"

	"github.com/openpak/switch-nex/protocols"
)

// Use exact slugs so enabling a measurement on one unit cannot affect
// unrelated titles. Preserve the old Duck-only probe switch.
func configurePairRelay(e *protocols.Env) {
	if e.Eagle {
		return
	}
	selected := func(key string) bool {
		for _, slug := range strings.Split(os.Getenv(key), ",") {
			if e.Name != "" && strings.TrimSpace(slug) == e.Name {
				return true
			}
		}
		return false
	}
	e.RelayProbeOnly = selected("SWITCH_NEX_RELAY_PROBE_TITLES") || (e.Name == "duck-game" && os.Getenv("SWITCH_NEX_RELAY_PROBE_ONLY") == "1")
	e.UseRelay = e.RelayProbeOnly || selected("SWITCH_NEX_RELAY_TITLES")
}

// A single, explicitly selected laboratory title may advertise an operator's
// private native listener. Never repurpose the pair UDP pool as a native server.
func configureNativeProbe(e *protocols.Env, raw string) error {
	if raw == "" {
		return nil
	}
	var cfg struct {
		Title string `json:"title"`
		protocols.NativeRelayDescriptor
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&cfg) != nil || d.Decode(new(any)) != io.EOF || cfg.Title == "" {
		return errors.New("invalid native relay probe configuration")
	}
	if cfg.Title != e.Name {
		return nil
	}
	ip, err := netip.ParseAddr(cfg.Address)
	if err != nil || !ip.Is4() || (!ip.IsPrivate() && !ip.IsLoopback()) || cfg.Mode == 0 || cfg.Port == 0 || cfg.GameServerID == 0 || e.UseRelay || e.Eagle {
		return errors.New("native probe needs a private IPv4 listener, nonzero mode, port and game server ID, and no other relay")
	}
	e.NativeProbe = cfg.NativeRelayDescriptor
	return nil
}

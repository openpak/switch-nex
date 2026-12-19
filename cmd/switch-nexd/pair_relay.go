package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"strconv"
	"strings"

	"github.com/openpak/switch-nex/protocols"
)

// Native Pia UDP relay uses base+4 (auth base, secure base+1, healthz base+2,
// Eagle base+3, native relay base+4, rankings base+5).
const nativeRelayPortOffset = 4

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

// configureNativeRelay starts the authenticated native Switch Pia UDP relay
// when SWITCH_NEX_NATIVE_RELAY_TITLES explicitly names this title. Disabled by
// default; mutually exclusive with Eagle, pair relays and native probes.
func configureNativeRelay(e *protocols.Env, base int, stationAddress string) error {
	selected := false
	for _, slug := range strings.Split(os.Getenv("SWITCH_NEX_NATIVE_RELAY_TITLES"), ",") {
		if e.Name != "" && strings.TrimSpace(slug) == e.Name {
			selected = true
			break
		}
	}
	if !selected {
		return nil
	}
	if e.Eagle || e.UseRelay || e.RelayProbeOnly || e.NativeProbe.Mode != 0 {
		return fmt.Errorf("[%s] native relay cannot be combined with Eagle, pair relay or native probe", e.Name)
	}
	advertise := strings.TrimSpace(os.Getenv("SWITCH_NEX_NATIVE_RELAY_ADDRESS"))
	if advertise == "" {
		advertise = strings.TrimSpace(stationAddress)
	}
	if advertise == "" {
		return fmt.Errorf("[%s] native relay requires SWITCH_NEX_NATIVE_RELAY_ADDRESS or -station-address", e.Name)
	}
	port := uint16(base + nativeRelayPortOffset)
	if raw := strings.TrimSpace(os.Getenv("SWITCH_NEX_NATIVE_RELAY_PORT")); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || v == 0 {
			return fmt.Errorf("[%s] invalid SWITCH_NEX_NATIVE_RELAY_PORT %q", e.Name, raw)
		}
		port = uint16(v)
	}
	bindHost := strings.TrimSpace(os.Getenv("SWITCH_NEX_NATIVE_RELAY_BIND"))
	allowLocal := false
	if ip, err := netip.ParseAddr(advertise); err == nil && (ip.IsLoopback() || ip.IsPrivate()) {
		allowLocal = true
		if bindHost == "" && ip.IsLoopback() {
			bindHost = ip.String()
		}
	}
	gameServerID := uint32(base)
	if raw := strings.TrimSpace(os.Getenv("SWITCH_NEX_NATIVE_RELAY_GAME_SERVER_ID")); raw != "" {
		v, err := strconv.ParseUint(raw, 0, 32)
		if err != nil || v == 0 {
			return fmt.Errorf("[%s] invalid SWITCH_NEX_NATIVE_RELAY_GAME_SERVER_ID %q", e.Name, raw)
		}
		gameServerID = uint32(v)
	}
	relay, err := protocols.StartNativeRelay(protocols.NativeRelayConfig{
		BindAddr:     fmt.Sprintf("%s:%d", bindHost, port),
		Advertise:    advertise,
		Port:         port,
		GameServerID: gameServerID,
		AllowLocal:   allowLocal,
	})
	if err != nil {
		return fmt.Errorf("[%s] %w", e.Name, err)
	}
	e.AttachNativeRelay(relay)
	d := relay.Descriptor()
	log.Printf("[%s] native-relay: listening udp %s advertising %s:%d (type=%d gsid=0x%x)", e.Name, relay.LocalAddr(), d.Address, d.Port, d.AddressType, d.GameServerID)
	return nil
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

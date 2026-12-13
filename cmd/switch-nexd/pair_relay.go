package main

import (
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

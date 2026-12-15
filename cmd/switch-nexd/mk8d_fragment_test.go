package main

import (
	"testing"
	"time"
)

func TestTournamentResponseFragmentation(t *testing.T) {
	for _, name := range []string{"mario-kart-8-deluxe", "super-mario-maker-2", "splatoon-2"} {
		t.Run(name, func(t *testing.T) {
			for _, spec := range titles {
				if spec.name != name {
					continue
				}
				svc := newService(spec, "127.0.0.1", newRecall(time.Hour, ""), newIdentity("", ""))
				if svc.auth.FragmentData || svc.secure.FragmentData != (name != "splatoon-2") {
					t.Fatal("unexpected fragmentation policy")
				}
				return
			}
			t.Fatal("missing title")
		})
	}
}

func TestDeluxePrivateJoinRoster(t *testing.T) {
	for _, spec := range titles {
		if spec.name != "mario-kart-8-deluxe" {
			continue
		}
		svc := newService(spec, "127.0.0.1", newRecall(time.Hour, ""), newIdentity("", ""))
		if !svc.env.JoinEchoSession || !svc.env.JoinRecapParticipate || svc.env.JoinMutePushes {
			t.Fatal("private joins require both the session reply and the existing participant roster")
		}
		return
	}
	t.Fatal("missing Deluxe profile")
}

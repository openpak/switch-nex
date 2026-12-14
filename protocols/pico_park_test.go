package protocols

import (
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func TestPicoParkUnavailableHost(t *testing.T) {
	for _, tc := range []struct {
		reason  string
		seated  bool
		open    bool
		version string
	}{
		{"missing-host", false, true, "00080000"},
		{"offline-host", true, true, "00080000"},
		{"version", true, true, "00090000"},
		{"closed", true, false, "00080000"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			e := testEnv()
			e.Name = "pico-park"
			s := &Session{HostPID: 1, MaxParticipants: 2, OpenParticipation: tc.open, CodeWord: "1234567"}
			gid := e.Match.create(s)
			g, _ := e.Match.get(gid)
			if tc.seated {
				g.participants[1] = true
			}
			g.version = "00080000"
			e.SetAppVersion(2, tc.version)
			if _, reason := e.picoRoom(g, 2); reason != tc.reason {
				t.Fatalf("got %q, want %q", reason, tc.reason)
			}
			n, err := rmc.NewReader(e.picoBrowse(conn(2), s.CodeWord)).ListHeader()
			if err != nil || n != 0 {
				t.Fatalf("browse returned %d rooms: %v", n, err)
			}
		})
	}
}

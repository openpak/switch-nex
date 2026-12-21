package protocols

import (
	"testing"
	"time"

	"github.com/openpak/switch-nex/prudplite"
)

// Regression check: a host's post-ReplaceURL stations must satisfy the wait, or
// GetSessionURLs burns its whole 2.5s on every join. The strings are one real
// Kirby host's stations, copied from the 2026-09-26 journal.
func TestKirbyHostStationsSatisfyReplaceURLWait(t *testing.T) {
	pre := []string{
		"prudp:/address=10.87.0.8;port=5;PID=12297829382472990722;Pl=3;RVCID=4;Tpt=2;natf=0;natm=0;pmp=0;sid=30;upnp=0",
		"prudp:/address=37.228.205.45;port=5;Pl=3;Tpt=2;natf=0;natm=0;pmp=0;sid=30;upnp=0;PID=12297829382472990722;RVCID=4;type=11;Pa=37.228.205.45",
	}
	if hasValidReplaceURL(pre, true) {
		t.Fatalf("pre-ReplaceURL Kirby stations (no CID) should keep waiting")
	}

	post := []string{
		"prudp:/address=10.87.0.8;port=12068;CID=447795488;PID=12297829382472990722;Pl=3;RVCID=4;Tpt=2;natf=34;natm=1;pmp=0;sid=30;upnp=0",
		"prudp:/address=37.228.205.45;port=5;Pl=3;Tpt=2;natf=0;natm=0;pmp=0;sid=30;upnp=0;PID=12297829382472990722;RVCID=4;type=11;Pa=37.228.205.45",
	}
	if !hasValidReplaceURL(post, true) {
		t.Fatalf("post-ReplaceURL Kirby host stations rejected: GetSessionURLs burns its full 2.5s wait")
	}
}

// Legacy Pia titles (ARMS, Splatoon 2, etc.) never attach CID in ReplaceURL.
// They must still satisfy the wait as soon as ReplaceURL supplies the post-NAT
// port/NAT flags, without burning 2.5s on every GetSessionURLs call.
func TestLegacyPiaHostStationsSatisfyReplaceURLWait(t *testing.T) {
	pre := []string{
		"prudp:/address=10.87.0.6;port=1;Pl=2;Tpt=2;natf=0;natm=0;pmp=0;sid=15;type=2;upnp=0;PID=12345;RVCID=4",
		"prudp:/address=37.228.205.125;port=1;Pl=2;Tpt=2;natf=0;natm=0;pmp=0;sid=15;type=3;upnp=0;PID=12345;RVCID=4",
	}
	if hasValidReplaceURL(pre, false) {
		t.Fatalf("pre-ReplaceURL ARMS stations (port=1) should keep waiting")
	}

	post := []string{
		"prudp:/address=10.87.0.6;port=5207;Pl=2;Tpt=2;natf=34;natm=1;pmp=0;sid=15;type=2;upnp=0;PID=12345;RVCID=4",
		"prudp:/address=37.228.205.125;port=1;Pl=2;Tpt=2;natf=0;natm=0;pmp=0;sid=15;type=3;upnp=0;PID=12345;RVCID=4",
	}
	if !hasValidReplaceURL(post, false) {
		t.Fatalf("post-ReplaceURL ARMS stations rejected: GetSessionURLs burns its full 2.5s wait")
	}
}

// MK8D (Pia 5.2.5) uses SetPa=true (Pia519 public station shape) but does not
// attach CID= on ReplaceURL. Post-ReplaceURL stations carrying NAT flags and a
// mapped UDP port must satisfy the host wait immediately instead of burning
// 2.5s on every join and mid-race host migration.
func TestMK8DHostStationsSatisfyReplaceURLWait(t *testing.T) {
	pre := []string{
		"prudps:/address=192.168.1.20;port=1;Pl=2;Tpt=2;natf=0;natm=0;pmp=0;sid=15;upnp=0;PID=98765;RVCID=16",
		"prudps:/address=198.51.100.5;port=1;Pl=2;Tpt=2;natf=0;natm=0;pmp=0;sid=15;upnp=0;PID=98765;RVCID=16;type=11;Pa=198.51.100.5",
	}
	if hasValidReplaceURL(pre, true) {
		t.Fatalf("pre-ReplaceURL MK8D stations (port=1, natm/natf=0) should keep waiting")
	}

	post := []string{
		"prudps:/address=192.168.1.20;port=49152;Pl=2;Tpt=2;natf=34;natm=1;pmp=0;sid=15;upnp=0;PID=98765;RVCID=16",
		"prudps:/address=198.51.100.5;port=1;Pl=2;Tpt=2;natf=0;natm=0;pmp=0;sid=15;upnp=0;PID=98765;RVCID=16;type=11;Pa=198.51.100.5",
	}
	if !hasValidReplaceURL(post, true) {
		t.Fatalf("post-ReplaceURL MK8D stations rejected: GetSessionURLs burns its full 2.5s wait")
	}
}

// Regression check: GetSessionURLs runs under Dispatch's env.mu.Lock(), so
// stationURLListWithHostWait must release env.mu while polling; otherwise the
// host's concurrent ReplaceURL is blocked behind the very wait waiting for it.
func TestStationURLListWithHostWaitUnlocksEnvMu(t *testing.T) {
	env := &Env{Pia: LegacyPia()}
	peer := &prudplite.Connection{}
	peer.SetStations([]string{
		"prudp:/address=10.87.0.6;port=1;natf=0;natm=0;PID=12345;RVCID=4",
		"prudp:/address=37.228.205.125;port=1;natf=0;natm=0;PID=12345;RVCID=4;type=3",
	})

	done := make(chan struct{})
	go func() {
		time.Sleep(80 * time.Millisecond)
		env.mu.Lock()
		peer.SetStations([]string{
			"prudp:/address=10.87.0.6;port=5207;natf=34;natm=1;PID=12345;RVCID=4",
			"prudp:/address=37.228.205.125;port=1;natf=0;natm=0;PID=12345;RVCID=4;type=3",
		})
		env.mu.Unlock()
		close(done)
	}()

	start := time.Now()
	env.mu.Lock()
	_ = stationURLListWithHostWait(env, peer)
	env.mu.Unlock()
	elapsed := time.Since(start)
	<-done

	if elapsed > 600*time.Millisecond {
		t.Fatalf("stationURLListWithHostWait stalled %v (likely held env.mu across sleep)", elapsed)
	}
}

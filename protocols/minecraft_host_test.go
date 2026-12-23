package protocols

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func TestMinecraftHostPairedJoin(t *testing.T) {
	e := testEnv()
	e.Name = "minecraft"
	e.JoinRecapParticipate = true
	e.Match.next = 99
	p := MinecraftPeer{Host: 0xabcdef0123456789, Guest: 201, GID: 700, CID: 99, Lease: "test", Address: netip.MustParseAddrPort("192.0.2.1:22971")}
	a, ok := e.ReserveMinecraftHost(p)
	if !ok || a.Joined || a.Gathering != 100 || len(e.Match.all()) != 0 || len(a.SessionKey) != 32 {
		t.Fatal("reservation")
	}
	defer e.ReleaseMinecraftHost(p.GID, p.Lease)
	var app map[string]string
	if json.Unmarshal([]byte(a.AppField), &app) != nil || app["0"] != "01000000640000008967452301efcdab00000000800700000f00000000000000" {
		t.Fatal("presence")
	}
	call := func(pid uint64, proto uint16, method uint32, want uint32) []byte {
		t.Helper()
		_, body, code := decodeResponse(Dispatch(e, conn(pid), request(proto, method, u32(a.Gathering))))
		if code != want {
			t.Fatalf("method %x: %x want %x", method, code, want)
		}
		return body
	}
	for _, av := range []string{"", "00100000"} {
		e.SetAppVersion(p.Guest, av)
		call(p.Guest, ProtoMatchMaking, 0x15, rmc.ResultSessionVoid)
		call(p.Guest, ProtoMatchmakeExt, 7, rmc.ResultSessionVoid)
	}
	e.SetAppVersion(p.Guest, "00110000")
	e.SetAppVersion(202, "00110000")
	call(202, ProtoMatchMaking, 0x15, rmc.ResultSessionVoid)
	call(202, ProtoMatchmakeExt, 7, rmc.ResultSessionVoid)
	call(202, ProtoMatchMaking, 0x29, rmc.ResultSessionVoid)
	detail := call(p.Guest, ProtoMatchMaking, 0x15, 0)
	if bytes.Contains(detail, a.SessionKey) || !bytes.Contains(detail, []byte("Wii U Host")) {
		t.Fatal("world detail")
	}
	room, err := readSessionFromHolder(rmc.NewReader(detail[1:]))
	if err != nil || len(room.ApplicationBuffer) != 356 || !bytes.Equal(room.ApplicationBuffer[336:339], []byte{0x8c, 0x3e, 0x30}) {
		t.Fatal("superflat settings")
	}
	call(p.Guest, ProtoMatchMaking, 0x29, rmc.ResultPermissionDenied)
	for i := 0; i < 2; i++ {
		key, err := rmc.NewReader(call(p.Guest, ProtoMatchmakeExt, 7, 0)).Buffer()
		if err != nil || !bytes.Equal(key, a.SessionKey) {
			t.Fatal("wrong session key")
		}
	}
	probe := func(pid uint64, addr, port string) {
		c := conn(pid)
		c.Host = "192.0.2.2"
		c.SetStations([]string{"prudp:/address=192.0.2.2;port=31111"})
		w := rmc.NewWriter()
		w.List(1)
		w.String(e.Match.minecraftHosts[a.Gathering].station)
		w.String("prudp:/address=" + addr + ";port=" + port)
		Dispatch(e, c, request(ProtoNatTraversal, 3, w.Bytes()))
	}
	probe(202, "192.0.2.2", "31111")
	probe(p.Guest, "192.0.2.3", "31112")
	probe(p.Guest, "192.0.2.2", "53")
	if b, _ := e.ReserveMinecraftHost(p); b.Probe != "" {
		t.Fatal("unregistered probe")
	}
	probe(p.Guest, "192.0.2.3", "31111")
	if b, _ := e.ReserveMinecraftHost(p); b.Probe != "192.0.2.2:31111" {
		t.Fatal("guest probe missing")
	}
	probe(p.Guest, "192.0.2.2", "31333")
	if b, _ := e.ReserveMinecraftHost(p); b.Probe != "192.0.2.2:31333" {
		t.Fatal("ephemeral guest probe missing")
	}
	if e.Network.Probes.Load()+e.Network.ProbeErrors.Load() != 1 {
		t.Fatal("repeated reciprocal probe push")
	}
	urls := call(p.Guest, ProtoMatchMaking, 0x29, 0)
	if !bytes.Contains(urls, []byte(fmt.Sprintf("port=22971;PID=%d;CID=99;RVCID=65520;", p.Host))) {
		t.Fatal("wrong station")
	}
	e.ReleaseMinecraftHost(p.GID, "stale")
	b, ok := e.ReserveMinecraftHost(p)
	if !ok || !b.Joined || b.Gathering != a.Gathering || !bytes.Equal(b.SessionKey, a.SessionKey) || e.Match.minecraftHosts[a.Gathering].room.sess.ParticipationCount != 2 {
		t.Fatal("renewal")
	}
	other := p
	other.Lease = "different"
	if _, ok := e.ReserveMinecraftHost(other); ok {
		t.Fatal("replaced active lease")
	}
	call(p.Guest, ProtoMatchMakingExt, 1, 0)
	call(p.Guest, ProtoMatchMaking, 0x29, rmc.ResultPermissionDenied)
	call(p.Guest, ProtoMatchmakeExt, 7, 0)
	e.Disconnected(p.Guest)
	if b, ok = e.ReserveMinecraftHost(p); !ok || b.Joined || b.Probe != "" {
		t.Fatal("stale guest")
	}
	e.MinecraftNativeConnected(p.Host)
	call(p.Guest, ProtoMatchMaking, 0x15, rmc.ResultSessionVoid)
	if _, ok = e.ReserveMinecraftHost(other); !ok {
		t.Fatal("new reservation")
	}
	e.ReleaseMinecraftHost(other.GID, other.Lease)
	if len(e.Match.minecraftHosts) != 0 {
		t.Fatal("release")
	}
}

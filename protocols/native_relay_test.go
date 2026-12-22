// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestNativeRelayPacketWireFormatAnd50ByteHashCap(t *testing.T) {
	var key16 [16]byte
	for i := range key16 {
		key16[i] = byte(0x10 + i)
	}
	hdr := NativeRelayHeader{
		SrcIP:        [4]byte{1, 2, 3, 4},
		DstIP:        [4]byte{5, 6, 7, 8},
		SrcPort:      0x1234,
		DstPort:      0x5678,
		GameServerID: 0x22150000,
		KeyID:        0xAABBCCDD,
		Timestamp:    851194448, // 2026-12-21T18:54:08Z in Nintendo 2000-01-01 epoch
	}
	payload := bytes.Repeat([]byte{0x42}, 80) // > 50 bytes to verify cap
	pkt, err := EncodeNativeRelayPacket(hdr, key16, payload)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if len(pkt) != NativeRelayHeaderLen+len(payload) {
		t.Fatalf("len=%d want %d", len(pkt), NativeRelayHeaderLen+len(payload))
	}
	if !bytes.Equal(pkt[0:4], []byte{0xF5, 0xD0, 0x00, 0x00}) {
		t.Fatalf("magic=%x", pkt[0:4])
	}
	// Host-order u32 IPv4 written little-endian: 1.2.3.4 -> 04 03 02 01
	if !bytes.Equal(pkt[4:8], []byte{4, 3, 2, 1}) {
		t.Fatalf("srcIP wire=%x want 04030201", pkt[4:8])
	}
	if !bytes.Equal(pkt[8:12], []byte{8, 7, 6, 5}) {
		t.Fatalf("dstIP wire=%x want 08070605", pkt[8:12])
	}
	if got := binary.LittleEndian.Uint16(pkt[12:14]); got != 0x1234 {
		t.Fatalf("srcPort=%#x", got)
	}
	if got := binary.LittleEndian.Uint16(pkt[14:16]); got != 0x5678 {
		t.Fatalf("dstPort=%#x", got)
	}
	if got := binary.LittleEndian.Uint32(pkt[16:20]); got != (hdr.GameServerID ^ 0xDB319579) {
		t.Fatalf("gsid wire=%#x", got)
	}
	if got := binary.LittleEndian.Uint32(pkt[20:24]); got != (hdr.KeyID ^ 0xBEE17D2F) {
		t.Fatalf("keyID wire=%#x", got)
	}
	// Independently compute MD5(key16 || hdr[:28] || payload[:50]).
	h := md5.New()
	h.Write(key16[:])
	h.Write(pkt[0:28])
	h.Write(payload[:50])
	wantDigest := h.Sum(nil)
	if !bytes.Equal(pkt[28:44], wantDigest) {
		t.Fatalf("digest mismatch: got %x want %x", pkt[28:44], wantDigest)
	}

	gotHdr, gotPayload, ok := DecodeNativeRelayHeader(pkt)
	if !ok {
		t.Fatal("DecodeNativeRelayHeader failed")
	}
	if gotHdr.SrcIP != hdr.SrcIP || gotHdr.DstIP != hdr.DstIP ||
		gotHdr.SrcPort != hdr.SrcPort || gotHdr.DstPort != hdr.DstPort ||
		gotHdr.GameServerID != hdr.GameServerID || gotHdr.KeyID != hdr.KeyID ||
		gotHdr.Timestamp != hdr.Timestamp {
		t.Fatalf("decoded header mismatch: %+v vs %+v", gotHdr, hdr)
	}
	if !bytes.Equal(gotPayload, payload) {
		t.Fatal("payload mismatch")
	}
	if !VerifyNativeRelayPacket(pkt, key16) {
		t.Fatal("VerifyNativeRelayPacket rejected valid packet")
	}
	// Byte past index 50 is outside the signed prefix (matches Pia NexNatRelay).
	pktTailMut := append([]byte(nil), pkt...)
	pktTailMut[44+60] ^= 0xFF
	if !VerifyNativeRelayPacket(pktTailMut, key16) {
		t.Fatal("VerifyNativeRelayPacket should hash at most 50 payload bytes")
	}
	// Byte within first 50 payload bytes must fail verification.
	pktHeadMut := append([]byte(nil), pkt...)
	pktHeadMut[44+10] ^= 0xFF
	if VerifyNativeRelayPacket(pktHeadMut, key16) {
		t.Fatal("VerifyNativeRelayPacket accepted mutated signed payload")
	}
}

func TestNativeRelayBidirectionalTranslatedUDPAndSecurity(t *testing.T) {
	srv, err := StartNativeRelay(NativeRelayConfig{
		BindAddr:     "127.0.0.1:0",
		Advertise:    "127.0.0.1",
		GameServerID: 0x22350000,
		AllowLocal:   true,
	})
	if err != nil {
		t.Fatalf("StartNativeRelay: %v", err)
	}
	defer srv.Close()

	desc := srv.Descriptor()
	if desc.Mode != 1 || desc.Address != "127.0.0.1" || desc.Port == 0 ||
		desc.AddressType != NativeRelayAddrTypeIPv4 || desc.GameServerID != 0x22350000 {
		t.Fatalf("unexpected descriptor: %+v", desc)
	}

	env := NewEnv("super-smash-bros-ultimate", "127.0.0.1", 22350)
	sessionKey := make([]byte, 32)
	for i := range sessionKey {
		sessionKey[i] = byte(0xA0 + i)
	}
	keyID := binary.LittleEndian.Uint32(sessionKey[0:4])
	var key16 [16]byte
	copy(key16[:], sessionKey[4:20])

	if !srv.RegisterSession(env, 77, sessionKey, []string{"127.0.0.1"}) {
		t.Fatal("RegisterSession returned false")
	}

	// Open two UDP sockets simulating two peers behind symmetric NAT whose actual
	// UDP ports differ from the logical StationURL ports in the relay header.
	peerA, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer peerA.Close()
	peerB, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer peerB.Close()

	relayAddr := net.UDPAddrFromAddrPort(srv.LocalAddr())
	nowSec := uint32(time.Now().Unix() - nativeRelayEpoch2000)

	// Logical station addresses advertised inside the Pia relay headers (different
	// from the real NAT-translated local UDP socket ports!).
	aIP, aPort := [4]byte{198, 51, 100, 10}, uint16(40001)
	bIP, bPort := [4]byte{203, 0, 113, 20}, uint16(40002)

	// 1. Peer A speaks first -> relay learns A's NAT tuple. B is unknown yet (and
	// 203.0.113.20 is not in allowedHosts), so this packet is dropped safely
	// without reflecting to an external IP.
	pktA1, err := EncodeNativeRelayPacket(NativeRelayHeader{
		SrcIP: aIP, DstIP: bIP, SrcPort: aPort, DstPort: bPort,
		GameServerID: 0x22350000, KeyID: keyID, Timestamp: nowSec,
	}, key16, []byte("hello-a-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peerA.WriteToUDP(pktA1, relayAddr); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	// 2. Peer B speaks -> relay learns B's NAT tuple AND forwards untouched to A!
	pktB1, err := EncodeNativeRelayPacket(NativeRelayHeader{
		SrcIP: bIP, DstIP: aIP, SrcPort: bPort, DstPort: aPort,
		GameServerID: 0x22350000, KeyID: keyID, Timestamp: nowSec,
	}, key16, []byte("hello-b-to-a"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peerB.WriteToUDP(pktB1, relayAddr); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 2048)
	_ = peerA.SetReadDeadline(time.Now().Add(time.Second))
	n, _, err := peerA.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("peerA did not receive relayed packet from B: %v", err)
	}
	if !bytes.Equal(buf[:n], pktB1) {
		t.Fatalf("peerA got modified packet")
	}

	// 3. Peer A sends again -> now relay knows B's NAT tuple and forwards to B!
	pktA2, err := EncodeNativeRelayPacket(NativeRelayHeader{
		SrcIP: aIP, DstIP: bIP, SrcPort: aPort, DstPort: bPort,
		GameServerID: 0x22350000, KeyID: keyID, Timestamp: nowSec,
	}, key16, []byte("hello-a-to-b"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peerA.WriteToUDP(pktA2, relayAddr); err != nil {
		t.Fatal(err)
	}
	_ = peerB.SetReadDeadline(time.Now().Add(time.Second))
	n, _, err = peerB.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("peerB did not receive relayed packet from A: %v", err)
	}
	if !bytes.Equal(buf[:n], pktA2) {
		t.Fatalf("peerB got modified packet")
	}

	// 4. Bad signature and stale timestamp must be rejected and never forwarded.
	badSig := append([]byte(nil), pktA2...)
	badSig[30] ^= 0xFF
	_, _ = peerA.WriteToUDP(badSig, relayAddr)

	stalePkt, err := EncodeNativeRelayPacket(NativeRelayHeader{
		SrcIP: aIP, DstIP: bIP, SrcPort: aPort, DstPort: bPort,
		GameServerID: 0x22350000, KeyID: keyID, Timestamp: nowSec - 600,
	}, key16, []byte("stale"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = peerA.WriteToUDP(stalePkt, relayAddr)

	// A 1970-epoch Unix timestamp must also be rejected (Switch Pia uses 2000-01-01).
	unix1970Pkt, err := EncodeNativeRelayPacket(NativeRelayHeader{
		SrcIP: aIP, DstIP: bIP, SrcPort: aPort, DstPort: bPort,
		GameServerID: 0x22350000, KeyID: keyID, Timestamp: uint32(time.Now().Unix()),
	}, key16, []byte("unix-1970"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = peerA.WriteToUDP(unix1970Pkt, relayAddr)

	_ = peerB.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if n, _, err := peerB.ReadFromUDP(buf); err == nil {
		t.Fatalf("peerB received invalid packet (%d bytes)", n)
	}

	// 5. Unregistering the session immediately stops forwarding.
	srv.UnregisterSession(env, 77)
	_, _ = peerA.WriteToUDP(pktA2, relayAddr)
	_ = peerB.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	if n, _, err := peerB.ReadFromUDP(buf); err == nil {
		t.Fatalf("peerB received packet after UnregisterSession (%d bytes)", n)
	}

	stats := map[string]uint64{}
	srv.stats(stats)
	if stats["native_relay_forwarded_packets"] != 2 {
		t.Fatalf("forwarded_packets=%d want 2", stats["native_relay_forwarded_packets"])
	}
	if stats["native_relay_bad_auth"] < 2 {
		t.Fatalf("bad_auth=%d want >=2", stats["native_relay_bad_auth"])
	}
	if stats["native_relay_bad_timestamp"] != 2 {
		t.Fatalf("bad_timestamp=%d want 2", stats["native_relay_bad_timestamp"])
	}
	if stats["native_relay_sessions"] != 0 {
		t.Fatalf("sessions=%d want 0", stats["native_relay_sessions"])
	}
}

func TestNativeRelayMatchmakingAdmitsStrictModerateAndPrefersDirect(t *testing.T) {
	srv, err := StartNativeRelay(NativeRelayConfig{
		BindAddr:     "127.0.0.1:0",
		Advertise:    "127.0.0.1",
		GameServerID: 0x22350000,
		AllowLocal:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	env := NewEnv("super-smash-bros-ultimate", "127.0.0.1", 22350)
	env.Match = NewMatchmakingStore()
	env.FinalizeCreateSession = true
	env.JoinEchoSession = true
	env.JoinRecapParticipate = true
	env.AttachNativeRelay(srv)

	strictHost := &prudplite.Connection{PID: 1001, Host: "198.51.100.1"}
	modJoiner := &prudplite.Connection{PID: 1002, Host: "198.51.100.2"}
	openHost := &prudplite.Connection{PID: 1003, Host: "198.51.100.3"}
	env.nat.put(strictHost.PID, natStrict)
	env.nat.put(modJoiner.PID, natModerate)
	env.nat.put(openHost.PID, natOpen)

	// Method 0x06 GetRelaySignatureKey returns active descriptor.
	respRaw := Dispatch(env, strictHost, &rmc.RMCMessage{
		IsRequest: true, Protocol: ProtoNatTraversal, MethodID: 0x06, CallID: 1,
	})
	resp, err := rmc.Decode(respRaw)
	if err != nil || resp.IsError {
		t.Fatalf("GetRelaySignatureKey error: err=%v code=%#x", err, resp.ErrorCode)
	}
	r := rmc.NewReader(resp.Body)
	mode, _ := r.U32()
	_, _ = r.U64() // datetime
	addr, _ := r.String()
	port, _ := r.U16()
	addrType, _ := r.U32()
	gsid, _ := r.U32()
	if mode != 1 || addr != "127.0.0.1" || port != srv.Descriptor().Port || addrType != uint32(NativeRelayAddrTypeIPv4) || gsid != 0x22350000 {
		t.Fatalf("unexpected method 6 reply: mode=%d addr=%q port=%d type=%d gsid=%#x", mode, addr, port, addrType, gsid)
	}

	// Create room hosted by strictHost via createSessionAs.
	sess := &Session{MaxParticipants: 4, OpenParticipation: true}
	createResp := createSessionAs(env, strictHost, &rmc.RMCMessage{Protocol: ProtoMatchmakeExt, MethodID: 0x26, CallID: 2}, sess, false)
	if len(createResp) == 0 || sess.GID == 0 || len(sess.SessionKey) != 32 {
		t.Fatalf("create failed: gid=%d keyLen=%d", sess.GID, len(sess.SessionKey))
	}
	if !srv.HasSession(env, sess.GID) {
		t.Fatalf("relay did not register gid=%d", sess.GID)
	}

	live := map[uint64]*prudplite.Connection{strictHost.PID: strictHost, modJoiner.PID: modJoiner}
	env.push.lookup = func(pid uint64) (*prudplite.Connection, bool) { c, ok := live[pid]; return c, ok }
	g, _ := env.Match.get(sess.GID)
	rejected, err := rmc.Decode(joinSessionByGID(env, modJoiner, request(ProtoMatchmakeExt, 0x27, nil), sess.GID))
	if err != nil || !rejected.IsError || g.participants[modJoiner.PID] || env.Network.RelayAdmitted.Load() != 0 {
		t.Fatal("explicit join without a descriptor should leave the roster unchanged")
	}
	if env.canSeat(g, modJoiner) {
		t.Fatal("listener and host request alone admitted an incompatible joiner")
	}
	Dispatch(env, modJoiner, request(ProtoNatTraversal, 6, []byte{1}))
	if env.canSeat(g, modJoiner) {
		t.Fatal("malformed request enabled fallback")
	}
	Dispatch(env, modJoiner, request(ProtoNatTraversal, 6, nil))
	live[strictHost.PID] = conn(strictHost.PID)
	if env.canSeat(g, modJoiner) {
		t.Fatal("replacement host inherited relay capability")
	}
	live[strictHost.PID] = strictHost
	live[modJoiner.PID] = conn(modJoiner.PID)
	if env.canSeat(g, modJoiner) {
		t.Fatal("superseded joiner admitted")
	}
	live[modJoiner.PID] = modJoiner
	g.participants[4000] = true
	env.nat.put(4000, natStrict)
	if env.canSeat(g, modJoiner) {
		t.Fatal("unreachable third participant admitted")
	}
	env.nat.put(4000, natOpen)
	if !env.canSeat(g, modJoiner) {
		t.Fatal("direct peer required a relay request")
	}
	delete(g.participants, 4000)
	// Both incompatible endpoints have requested the descriptor.
	joinResp := joinSessionByGID(env, modJoiner, &rmc.RMCMessage{Protocol: ProtoMatchmakeExt, MethodID: 0x27, CallID: 3}, sess.GID)
	parsedJoin, err := rmc.Decode(joinResp)
	if err != nil || parsedJoin.IsError {
		t.Fatalf("strict+moderate join refused despite native relay: err=%v resp=%+v", err, parsedJoin)
	}
	if env.Network.RelayAdmitted.Load() != 1 {
		t.Fatalf("RelayAdmitted=%d want 1", env.Network.RelayAdmitted.Load())
	}

	// Auto-match still prefers direct-compatible rooms over relay-required rooms:
	// create an older strict room and a newer open room, then verify moderate
	// auto-match picks the open room.
	strictRoom := &Session{MaxParticipants: 4, OpenParticipation: true}
	live[2001] = &prudplite.Connection{PID: 2001, Host: "198.51.100.11"}
	Dispatch(env, live[2001], request(ProtoNatTraversal, 6, nil))
	_ = createSessionAs(env, live[2001], &rmc.RMCMessage{Protocol: ProtoMatchmakeExt, MethodID: 0x26, CallID: 4}, strictRoom, true)
	env.nat.put(2001, natStrict)
	time.Sleep(2 * time.Millisecond)
	openRoom := &Session{MaxParticipants: 4, OpenParticipation: true}
	_ = createSessionAs(env, openHost, &rmc.RMCMessage{Protocol: ProtoMatchmakeExt, MethodID: 0x26, CallID: 5}, openRoom, true)

	searcher := &prudplite.Connection{PID: 2002, Host: "198.51.100.12"}
	env.nat.put(searcher.PID, natModerate)
	live[searcher.PID] = searcher
	Dispatch(env, searcher, request(ProtoNatTraversal, 6, nil))
	autoRaw, wait := autoMatchmakeStep(env, searcher, &rmc.RMCMessage{Protocol: ProtoMatchmakeExt, MethodID: 0x25, CallID: 6}, &Session{MaxParticipants: 4}, nil, false, false, nil)
	if wait != 0 {
		t.Fatalf("unexpected wait=%d", wait)
	}
	autoResp, err := rmc.Decode(autoRaw)
	if err != nil || autoResp.IsError {
		t.Fatalf("autoMatchmake failed: %v %+v", err, autoResp)
	}
	joinedSess, err := readSession(rmc.NewReader(autoResp.Body))
	if err != nil {
		t.Fatalf("decode auto-matched session: %v", err)
	}
	if joinedSess.GID != openRoom.GID {
		t.Fatalf("autoMatchmake chose gid=%d, want direct-compatible openRoom gid=%d", joinedSess.GID, openRoom.GID)
	}

	// Disconnecting both participants deletes the gathering and unregisters relay.
	env.Disconnected(strictHost.PID)
	env.Disconnected(modJoiner.PID)
	if srv.HasSession(env, sess.GID) {
		t.Fatalf("relay session for deleted gid=%d was not unregistered", sess.GID)
	}

	// Verify targetAddrAllowed blocks arbitrary private/loopback when AllowLocal=false.
	prodSrv := &NativeRelayServer{allowLocal: false}
	if prodSrv.targetAddrAllowed(netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("198.51.100.1")) {
		t.Fatal("prod relay allowed loopback fallback from public source")
	}
	if prodSrv.targetAddrAllowed(netip.MustParseAddr("10.0.0.1"), netip.MustParseAddr("198.51.100.1")) {
		t.Fatal("prod relay allowed RFC1918 fallback from public source")
	}
	if !prodSrv.targetAddrAllowed(netip.MustParseAddr("198.51.100.2"), netip.MustParseAddr("198.51.100.1")) {
		t.Fatal("prod relay rejected public IPv4 target")
	}
}

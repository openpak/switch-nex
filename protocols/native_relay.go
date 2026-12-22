// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openpak/switch-nex/prudplite"
)

// Native Switch Pia UDP relay wire constants (verified in Pia 5.2.5 and 5.38.0).
//
// Each relayed datagram prepends a 44-byte header onto the raw Pia UDP payload:
//
//	[0:4]   0xF5 0xD0 0x00 0x00 (magic + protocol version + flags=0 data)
//	[4:8]   source IPv4 (host-order u32 encoded little-endian)
//	[8:12]  destination IPv4 (host-order u32 encoded little-endian)
//	[12:14] source UDP port (u16 little-endian)
//	[14:16] destination UDP port (u16 little-endian)
//	[16:20] game_server_id ^ 0xDB319579 (u32 little-endian)
//	[20:24] session_key_id ^ 0xBEE17D2F (u32 little-endian; SessionKey[0:4] LE)
//	[24:28] timestamp in seconds since 2000-01-01T00:00:00Z (u32 little-endian;
//	        nn::nex::DateTime epoch = Unix - 946684800)
//	[28:44] MD5(SessionKey[4:20] || header[0:28] || payload[0:min(len, 50)])
//	[44:]   raw Pia UDP payload (1..1284 bytes)
const (
	NativeRelayHeaderLen      = 44
	NativeRelayMaxPayload     = 1284
	NativeRelayMaxHashPayload = 50
	NativeRelayDefaultPort    = 12525

	nativeRelayXORGameServerID uint32 = 0xDB319579
	nativeRelayXORSessionKeyID uint32 = 0xBEE17D2F

	// Switch Pia's nn::nex::DateTime::ToPosixTime (verified at 0x02bfb4) counts
	// seconds since 2000-01-01T00:00:00Z (Unix 946684800), not 1970-01-01.
	nativeRelayEpoch2000 int64 = 946684800

	// Client UnwrapPacket enforces +-150s; keep a small clock-skew grace on the
	// server while still rejecting replayed packets outside +-180s.
	nativeRelayTimestampWindow int64 = 180

	nativeRelayEndpointTTL      = 60 * time.Second
	nativeRelayMaxEndpointsSess = 64

	// GetRelaySignatureKey address_type values from NexNatRelay::ResolveRelayServerSetting.
	NativeRelayAddrTypeDNS  int32 = 1
	NativeRelayAddrTypeIPv4 int32 = 2
)

var nativeRelayMagic = [4]byte{0xF5, 0xD0, 0x00, 0x00}

// NativeRelayHeader is the decoded 44-byte Pia NexNatRelay UDP header.
type NativeRelayHeader struct {
	SrcIP        [4]byte
	DstIP        [4]byte
	SrcPort      uint16
	DstPort      uint16
	GameServerID uint32
	KeyID        uint32
	Timestamp    uint32
	Digest       [16]byte
}

// NativeRelayConfig configures the authenticated native Pia UDP relay listener.
type NativeRelayConfig struct {
	BindAddr     string // UDP bind address, e.g. ":22154" or "127.0.0.1:0"
	Advertise    string // IPv4 literal or DNS hostname returned in GetRelaySignatureKey
	Port         uint16 // Advertised UDP port (0 uses the bound socket port)
	GameServerID uint32 // Nonzero GameServerID returned in GetRelaySignatureKey
	AllowLocal   bool   // Permit loopback/private fallback targets (tests/labs)
}

func ipv4ToHostLE(ip [4]byte) uint32 {
	// Pia stores IPv4 in host-order u32 (1.2.3.4 == 0x01020304) and writes it
	// little-endian on the wire (04 03 02 01).
	return binary.BigEndian.Uint32(ip[:])
}

func hostLEToIPv4(v uint32) [4]byte {
	var ip [4]byte
	binary.BigEndian.PutUint32(ip[:], v)
	return ip
}

func computeNativeRelayDigest(key16 [16]byte, header28, payload []byte) [16]byte {
	h := md5.New()
	h.Write(key16[:])
	h.Write(header28[:28])
	if len(payload) > NativeRelayMaxHashPayload {
		h.Write(payload[:NativeRelayMaxHashPayload])
	} else if len(payload) > 0 {
		h.Write(payload)
	}
	var out [16]byte
	copy(out[:], h.Sum(nil))
	return out
}

// EncodeNativeRelayPacket wraps payload in a signed 44-byte Pia NexNatRelay UDP datagram.
func EncodeNativeRelayPacket(hdr NativeRelayHeader, key16 [16]byte, payload []byte) ([]byte, error) {
	if len(payload) == 0 || len(payload) > NativeRelayMaxPayload {
		return nil, fmt.Errorf("native relay payload length %d out of range [1,%d]", len(payload), NativeRelayMaxPayload)
	}
	pkt := make([]byte, NativeRelayHeaderLen+len(payload))
	copy(pkt[0:4], nativeRelayMagic[:])
	binary.LittleEndian.PutUint32(pkt[4:8], ipv4ToHostLE(hdr.SrcIP))
	binary.LittleEndian.PutUint32(pkt[8:12], ipv4ToHostLE(hdr.DstIP))
	binary.LittleEndian.PutUint16(pkt[12:14], hdr.SrcPort)
	binary.LittleEndian.PutUint16(pkt[14:16], hdr.DstPort)
	binary.LittleEndian.PutUint32(pkt[16:20], hdr.GameServerID^nativeRelayXORGameServerID)
	binary.LittleEndian.PutUint32(pkt[20:24], hdr.KeyID^nativeRelayXORSessionKeyID)
	binary.LittleEndian.PutUint32(pkt[24:28], hdr.Timestamp)
	digest := computeNativeRelayDigest(key16, pkt[0:28], payload)
	copy(pkt[28:44], digest[:])
	copy(pkt[44:], payload)
	return pkt, nil
}

// DecodeNativeRelayHeader parses a 44-byte Pia NexNatRelay UDP datagram header.
func DecodeNativeRelayHeader(pkt []byte) (NativeRelayHeader, []byte, bool) {
	if len(pkt) <= NativeRelayHeaderLen || len(pkt) > NativeRelayHeaderLen+NativeRelayMaxPayload {
		return NativeRelayHeader{}, nil, false
	}
	if pkt[0] != nativeRelayMagic[0] || pkt[1] != nativeRelayMagic[1] ||
		pkt[2] != nativeRelayMagic[2] || pkt[3] != nativeRelayMagic[3] {
		return NativeRelayHeader{}, nil, false
	}
	var hdr NativeRelayHeader
	hdr.SrcIP = hostLEToIPv4(binary.LittleEndian.Uint32(pkt[4:8]))
	hdr.DstIP = hostLEToIPv4(binary.LittleEndian.Uint32(pkt[8:12]))
	hdr.SrcPort = binary.LittleEndian.Uint16(pkt[12:14])
	hdr.DstPort = binary.LittleEndian.Uint16(pkt[14:16])
	hdr.GameServerID = binary.LittleEndian.Uint32(pkt[16:20]) ^ nativeRelayXORGameServerID
	hdr.KeyID = binary.LittleEndian.Uint32(pkt[20:24]) ^ nativeRelayXORSessionKeyID
	hdr.Timestamp = binary.LittleEndian.Uint32(pkt[24:28])
	copy(hdr.Digest[:], pkt[28:44])
	return hdr, pkt[NativeRelayHeaderLen:], true
}

// VerifyNativeRelayPacket validates the MD5 signature of a native Pia UDP relay datagram.
func VerifyNativeRelayPacket(pkt []byte, key16 [16]byte) bool {
	if len(pkt) <= NativeRelayHeaderLen {
		return false
	}
	want := computeNativeRelayDigest(key16, pkt[0:28], pkt[NativeRelayHeaderLen:])
	return subtle.ConstantTimeCompare(pkt[28:44], want[:]) == 1
}

type nativeRelayOwner struct {
	env *Env
	gid uint32
}

type nativeRelayLookupKey struct {
	gameServerID uint32
	keyID        uint32
}

type nativeRelayPeerKey struct {
	ip   [4]byte
	port uint16
}

type learnedRelayEndpoint struct {
	addr netip.AddrPort
	seen time.Time
}

type nativeRelaySession struct {
	owner        nativeRelayOwner
	gameServerID uint32
	keyID        uint32
	md5Key       [16]byte
	allowedHosts map[netip.Addr]struct{}
	endpoints    map[nativeRelayPeerKey]learnedRelayEndpoint
}

// NativeRelayServer forwards MD5-authenticated Pia NexNatRelay UDP datagrams
// strictly between participants of active matchmaking gatherings.
type NativeRelayServer struct {
	conn       *net.UDPConn
	descriptor NativeRelayDescriptor
	allowLocal bool
	now        func() time.Time

	mu       sync.RWMutex
	byOwner  map[nativeRelayOwner]*nativeRelaySession
	byKey    map[nativeRelayLookupKey][]*nativeRelaySession
	closed   atomic.Bool
	done     chan struct{}
	closeOne sync.Once

	forwardedPackets atomic.Uint64
	forwardedBytes   atomic.Uint64
	droppedPackets   atomic.Uint64
	badAuth          atomic.Uint64
	badTimestamp     atomic.Uint64
}

// StartNativeRelay binds a UDP listener and starts forwarding authenticated
// native Pia relay packets for registered matchmaking sessions.
func StartNativeRelay(cfg NativeRelayConfig) (*NativeRelayServer, error) {
	if cfg.Advertise == "" {
		return nil, errors.New("native relay advertise address is required")
	}
	if cfg.GameServerID == 0 {
		return nil, errors.New("native relay game server ID must be nonzero")
	}
	addrType := NativeRelayAddrTypeDNS
	if ip, err := netip.ParseAddr(cfg.Advertise); err == nil {
		if !ip.Is4() {
			return nil, fmt.Errorf("native relay advertise address %q must be IPv4 or DNS", cfg.Advertise)
		}
		addrType = NativeRelayAddrTypeIPv4
	}
	bind := cfg.BindAddr
	if bind == "" {
		bind = fmt.Sprintf(":%d", cfg.Port)
	}
	udpAddr, err := net.ResolveUDPAddr("udp4", bind)
	if err != nil {
		return nil, fmt.Errorf("native relay bind %q: %w", bind, err)
	}
	conn, err := net.ListenUDP("udp4", udpAddr)
	if err != nil {
		return nil, fmt.Errorf("native relay listen %q: %w", bind, err)
	}
	port := cfg.Port
	if port == 0 {
		if la, ok := conn.LocalAddr().(*net.UDPAddr); ok {
			port = uint16(la.Port)
		}
	}
	if port == 0 {
		_ = conn.Close()
		return nil, errors.New("native relay resolved port 0")
	}
	s := &NativeRelayServer{
		conn: conn,
		descriptor: NativeRelayDescriptor{
			Mode:         1,
			Address:      cfg.Advertise,
			Port:         port,
			AddressType:  addrType,
			GameServerID: cfg.GameServerID,
		},
		allowLocal: cfg.AllowLocal,
		now:        time.Now,
		byOwner:    make(map[nativeRelayOwner]*nativeRelaySession),
		byKey:      make(map[nativeRelayLookupKey][]*nativeRelaySession),
		done:       make(chan struct{}),
	}
	go s.serve()
	return s, nil
}

// Descriptor returns the GetRelaySignatureKey descriptor served to clients.
func (s *NativeRelayServer) Descriptor() NativeRelayDescriptor {
	if s == nil || s.closed.Load() {
		return NativeRelayDescriptor{}
	}
	return s.descriptor
}

// LocalAddr returns the bound UDP address of the relay socket.
func (s *NativeRelayServer) LocalAddr() netip.AddrPort {
	if s == nil || s.conn == nil {
		return netip.AddrPort{}
	}
	if la, ok := s.conn.LocalAddr().(*net.UDPAddr); ok {
		return la.AddrPort()
	}
	return netip.AddrPort{}
}

// Close stops the UDP listener and clears all active relay sessions.
func (s *NativeRelayServer) Close() error {
	if s == nil {
		return nil
	}
	var err error
	s.closeOne.Do(func() {
		s.closed.Store(true)
		err = s.conn.Close()
		<-s.done
		s.mu.Lock()
		clear(s.byOwner)
		clear(s.byKey)
		s.mu.Unlock()
	})
	return err
}

// RegisterSession authorizes a gathering's 20+ byte MatchmakeSession.SessionKey
// on the native Pia relay. SessionKey[0:4] is the LE32 key ID and SessionKey[4:20]
// is the 16-byte MD5 signature key.
func (s *NativeRelayServer) RegisterSession(env *Env, gid uint32, sessionKey []byte, hosts []string) bool {
	if s == nil || s.closed.Load() || gid == 0 || len(sessionKey) < 20 {
		return false
	}
	keyID := binary.LittleEndian.Uint32(sessionKey[0:4])
	var md5Key [16]byte
	copy(md5Key[:], sessionKey[4:20])

	owner := nativeRelayOwner{env: env, gid: gid}
	lookup := nativeRelayLookupKey{gameServerID: s.descriptor.GameServerID, keyID: keyID}

	allowed := parseAllowedIPv4s(hosts)

	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, ok := s.byOwner[owner]; ok {
		s.removeFromKeyLocked(prev)
	}
	sess := &nativeRelaySession{
		owner:        owner,
		gameServerID: s.descriptor.GameServerID,
		keyID:        keyID,
		md5Key:       md5Key,
		allowedHosts: allowed,
		endpoints:    make(map[nativeRelayPeerKey]learnedRelayEndpoint),
	}
	s.byOwner[owner] = sess
	s.byKey[lookup] = append(s.byKey[lookup], sess)
	return true
}

// SyncHosts replaces the authorized participant public IPv4 set for an active session.
func (s *NativeRelayServer) SyncHosts(env *Env, gid uint32, hosts []string) {
	if s == nil || s.closed.Load() || gid == 0 {
		return
	}
	allowed := parseAllowedIPv4s(hosts)
	owner := nativeRelayOwner{env: env, gid: gid}
	s.mu.Lock()
	if sess, ok := s.byOwner[owner]; ok {
		sess.allowedHosts = allowed
	}
	s.mu.Unlock()
}

// UnregisterSession removes a gathering from the relay so closed rooms cannot forward traffic.
func (s *NativeRelayServer) UnregisterSession(env *Env, gid uint32) {
	if s == nil || gid == 0 {
		return
	}
	owner := nativeRelayOwner{env: env, gid: gid}
	s.mu.Lock()
	if sess, ok := s.byOwner[owner]; ok {
		delete(s.byOwner, owner)
		s.removeFromKeyLocked(sess)
	}
	s.mu.Unlock()
}

// HasSession reports whether gid currently has an active native relay session key.
func (s *NativeRelayServer) HasSession(env *Env, gid uint32) bool {
	if s == nil || s.closed.Load() || gid == 0 {
		return false
	}
	s.mu.RLock()
	_, ok := s.byOwner[nativeRelayOwner{env: env, gid: gid}]
	s.mu.RUnlock()
	return ok
}

func (s *NativeRelayServer) removeFromKeyLocked(sess *nativeRelaySession) {
	k := nativeRelayLookupKey{gameServerID: sess.gameServerID, keyID: sess.keyID}
	list := s.byKey[k]
	for i, cur := range list {
		if cur == sess {
			list[i] = list[len(list)-1]
			list = list[:len(list)-1]
			break
		}
	}
	if len(list) == 0 {
		delete(s.byKey, k)
	} else {
		s.byKey[k] = list
	}
}

func (s *NativeRelayServer) stats(out map[string]uint64) {
	if s == nil {
		return
	}
	s.mu.RLock()
	sessions := uint64(len(s.byOwner))
	s.mu.RUnlock()
	out["native_relay_sessions"] = sessions
	out["native_relay_forwarded_packets"] = s.forwardedPackets.Load()
	out["native_relay_forwarded_bytes"] = s.forwardedBytes.Load()
	out["native_relay_dropped_packets"] = s.droppedPackets.Load()
	out["native_relay_bad_auth"] = s.badAuth.Load()
	out["native_relay_bad_timestamp"] = s.badTimestamp.Load()
}

func (s *NativeRelayServer) serve() {
	defer close(s.done)
	buf := make([]byte, 2048)
	for {
		n, remote, err := s.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			if s.closed.Load() {
				return
			}
			continue
		}
		if !remote.Addr().Unmap().Is4() {
			s.droppedPackets.Add(1)
			continue
		}
		s.handleDatagram(buf[:n], netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port()))
	}
}

func (s *NativeRelayServer) handleDatagram(pkt []byte, remote netip.AddrPort) {
	hdr, _, ok := DecodeNativeRelayHeader(pkt)
	if !ok {
		s.droppedPackets.Add(1)
		return
	}
	now := s.now()
	nowRelaySec := now.Unix() - nativeRelayEpoch2000
	delta := int64(hdr.Timestamp) - nowRelaySec
	if delta < -nativeRelayTimestampWindow || delta > nativeRelayTimestampWindow {
		s.badTimestamp.Add(1)
		s.droppedPackets.Add(1)
		return
	}

	lookup := nativeRelayLookupKey{gameServerID: hdr.GameServerID, keyID: hdr.KeyID}
	var dstAddr netip.AddrPort
	var found, authed bool

	s.mu.Lock()
	candidates := s.byKey[lookup]
	for _, sess := range candidates {
		if !VerifyNativeRelayPacket(pkt, sess.md5Key) {
			continue
		}
		authed = true
		srcKey := nativeRelayPeerKey{ip: hdr.SrcIP, port: hdr.SrcPort}
		if _, exists := sess.endpoints[srcKey]; exists || len(sess.endpoints) < nativeRelayMaxEndpointsSess {
			sess.endpoints[srcKey] = learnedRelayEndpoint{addr: remote, seen: now}
		} else {
			// Evict expired endpoints before admitting a new tuple.
			for k, ep := range sess.endpoints {
				if now.Sub(ep.seen) > nativeRelayEndpointTTL {
					delete(sess.endpoints, k)
				}
			}
			if len(sess.endpoints) < nativeRelayMaxEndpointsSess {
				sess.endpoints[srcKey] = learnedRelayEndpoint{addr: remote, seen: now}
			}
		}

		dstKey := nativeRelayPeerKey{ip: hdr.DstIP, port: hdr.DstPort}
		if ep, ok := sess.endpoints[dstKey]; ok && now.Sub(ep.seen) <= nativeRelayEndpointTTL {
			dstAddr = ep.addr
			found = true
		} else if hdr.DstPort != 0 {
			// Fallback to header destination ONLY when the destination IP belongs
			// to a currently seated participant of this room (prevents reflection
			// to arbitrary third-party hosts).
			dip := netip.AddrFrom4(hdr.DstIP)
			if _, allowed := sess.allowedHosts[dip]; allowed && s.targetAddrAllowed(dip, remote.Addr()) {
				dstAddr = netip.AddrPortFrom(dip, hdr.DstPort)
				found = true
			}
		}
		break
	}
	s.mu.Unlock()

	if !authed {
		s.badAuth.Add(1)
		s.droppedPackets.Add(1)
		return
	}
	if !found || dstAddr == remote {
		s.droppedPackets.Add(1)
		return
	}
	if _, err := s.conn.WriteToUDPAddrPort(pkt, dstAddr); err != nil {
		s.droppedPackets.Add(1)
		return
	}
	s.forwardedPackets.Add(1)
	s.forwardedBytes.Add(uint64(len(pkt)))
}

func (s *NativeRelayServer) targetAddrAllowed(dst, src netip.Addr) bool {
	if !dst.IsValid() || dst.IsUnspecified() || dst.IsMulticast() {
		return false
	}
	if dst.IsLoopback() || dst.IsPrivate() || dst.IsLinkLocalUnicast() {
		return s.allowLocal || src.IsLoopback()
	}
	return true
}

func parseAllowedIPv4s(hosts []string) map[netip.Addr]struct{} {
	out := make(map[netip.Addr]struct{}, len(hosts))
	for _, h := range hosts {
		ip, err := netip.ParseAddr(h)
		if err != nil {
			continue
		}
		ip = ip.Unmap()
		if ip.Is4() {
			out[ip] = struct{}{}
		}
	}
	return out
}

// Env integration helpers.

// AttachNativeRelay binds an active NativeRelayServer to this Env and any play groups.
func (e *Env) AttachNativeRelay(r *NativeRelayServer) {
	e.mu.Lock()
	e.nativeRelay = r
	e.mu.Unlock()
	for _, group := range e.playGroups {
		group.mu.Lock()
		group.nativeRelay = r
		group.mu.Unlock()
	}
}

// CloseNativeRelay shuts down any attached native Pia UDP relay listener.
func (e *Env) CloseNativeRelay() error {
	e.mu.Lock()
	r := e.nativeRelay
	e.nativeRelay = nil
	e.mu.Unlock()
	if r == nil {
		return nil
	}
	return r.Close()
}

// A registered room alone says nothing about client support. Require the
// current sockets on both ends of each incompatible pair to have requested
// the descriptor. Direct peers need no relay capability.
func (e *Env) nativeRelayReady(g *gathering, c *prudplite.Connection) bool {
	if !e.nativeRelay.HasSession(e, g.sess.GID) || !c.NativeRelayRequested.Load() {
		return false
	}
	if current, ok := e.push.connection(c.PID); !ok || current != c {
		return false
	}
	for pid := range g.participants {
		if e.directCompatible(c.PID, pid) {
			continue
		}
		if peer, ok := e.push.connection(pid); !ok || !peer.NativeRelayRequested.Load() {
			return false
		}
	}
	return true
}

func (e *Env) gatheringHosts(g *gathering) []string {
	hosts := make([]string, 0, len(g.participants))
	for pid := range g.participants {
		if conn, ok := e.push.connection(pid); ok && conn.Host != "" {
			hosts = append(hosts, conn.Host)
		}
	}
	return hosts
}

func (e *Env) registerNativeRelay(g *gathering) {
	if e.nativeRelay == nil || g == nil || g.sess == nil || len(g.sess.SessionKey) < 20 {
		return
	}
	if e.nativeRelay.RegisterSession(e, g.sess.GID, g.sess.SessionKey, e.gatheringHosts(g)) {
		log.Printf("[%s] native-relay: registered gid=%d", e.Name, g.sess.GID)
	}
}

func (e *Env) syncNativeRelayHosts(g *gathering) {
	if e.nativeRelay == nil || g == nil || g.sess == nil {
		return
	}
	e.nativeRelay.SyncHosts(e, g.sess.GID, e.gatheringHosts(g))
}

func (e *Env) unregisterNativeRelay(gid uint32) {
	if e.nativeRelay == nil {
		return
	}
	e.nativeRelay.UnregisterSession(e, gid)
}

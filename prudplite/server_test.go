package prudplite

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/rmc"
)

var (
	testTargetKey = switchnex.DeriveKey([]byte("securepassword"), 2)
	testSourceKey = bytes.Repeat([]byte{0x11}, 32)
)

// A secure CONNECT payload is [buffer ticket][buffer check-data]; the reply
// proves the session key: [u32 4][u32 check+1].
func TestProcessConnectPayload(t *testing.T) {
	c := &Connection{Endpoint: &Endpoint{IsSecure: true, KerberosKey: testTargetKey}}

	ticket, sessionKey, err := switchnex.Mint(testSourceKey, 1900000001, 2, testTargetKey)
	if err != nil {
		t.Fatal(err)
	}
	// The CONNECT carries the INNER ticket: the client unwraps the outer
	// layer with its source key and hands us the internal blob.
	clientTicket, err := switchnex.DecryptClientTicket(ticket, testSourceKey)
	if err != nil {
		t.Fatal(err)
	}
	innerTicket := clientTicket.Internal

	// Check data: kerberos-encrypted (PID, CID, check) under the session key.
	check := bytes.Repeat([]byte{0}, 16)
	binary.LittleEndian.PutUint64(check[0:8], 1900000001)
	binary.LittleEndian.PutUint32(check[8:12], 5)    // CID
	binary.LittleEndian.PutUint32(check[12:16], 400) // check
	encryptedCheck := switchnex.EncryptSum(sessionKey, check)

	payload := binary.LittleEndian.AppendUint32(nil, uint32(len(innerTicket)))
	payload = append(payload, innerTicket...)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(len(encryptedCheck)))
	payload = append(payload, encryptedCheck...)

	response, err := c.processConnectPayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	if c.PID != 1900000001 || c.CID != 5 {
		t.Fatalf("connection identity pid=%d cid=%d", c.PID, c.CID)
	}
	want := []byte{4, 0, 0, 0, 401 & 0xFF, 0x01, 0, 0}
	if !bytes.Equal(response, want) {
		t.Fatalf("response %x want %x", response, want)
	}
}

// A ticket whose inner PID disagrees with the check-data PID is rejected.
func TestProcessConnectPIDMismatch(t *testing.T) {
	c := &Connection{Endpoint: &Endpoint{IsSecure: true, KerberosKey: testTargetKey}}
	ticket, sessionKey, err := switchnex.Mint(testSourceKey, 1900000001, 2, testTargetKey)
	if err != nil {
		t.Fatal(err)
	}
	clientTicket, err := switchnex.DecryptClientTicket(ticket, testSourceKey)
	if err != nil {
		t.Fatal(err)
	}
	innerTicket := clientTicket.Internal
	check := bytes.Repeat([]byte{0}, 16)
	binary.LittleEndian.PutUint64(check[0:8], 999)
	encryptedCheck := switchnex.EncryptSum(sessionKey, check)

	payload := binary.LittleEndian.AppendUint32(nil, uint32(len(innerTicket)))
	payload = append(payload, innerTicket...)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(len(encryptedCheck)))
	payload = append(payload, encryptedCheck...)

	if _, err := c.processConnectPayload(payload); err == nil {
		t.Fatal("expected PID mismatch rejection")
	}
}

// Ticketless CONNECT resolves through the recall hook.
func TestProcessConnectTicketlessRecall(t *testing.T) {
	c := &Connection{Endpoint: &Endpoint{
		IsSecure:    true,
		KerberosKey: testTargetKey,
		RecallPID:   func(host string) (uint64, bool) { return 4242, true },
	}}
	if _, err := c.processConnectPayload(nil); err != nil {
		t.Fatal(err)
	}
	if c.PID != 4242 {
		t.Fatalf("pid %d", c.PID)
	}
}

// A ticketless CONNECT with no recall is refused.
func TestProcessConnectTicketlessNoRecall(t *testing.T) {
	c := &Connection{Endpoint: &Endpoint{IsSecure: true, KerberosKey: testTargetKey}}
	if _, err := c.processConnectPayload(nil); err == nil {
		t.Fatal("expected refusal")
	}
}

func TestRequiredTicketNeverCallsIPRecall(t *testing.T) {
	called := false
	c := &Connection{Host: "203.0.113.10", Endpoint: &Endpoint{IsSecure: true, RequireTicket: true, KerberosKey: testTargetKey, RecallPID: func(string) (uint64, bool) { called = true; return 4242, true }}}
	if _, err := c.processConnectPayload(nil); err == nil || called || c.PID != 0 {
		t.Fatal("mandatory ticket bypassed through IP recall")
	}
}

// End-to-end RMC round trip through the new framing.
func TestRMCThroughFraming(t *testing.T) {
	req := rmc.EncodeRequest(0x0A, 0x02, 99, []byte{0x01, 0x02})
	m, err := rmc.DecodeRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	resp := rmc.EncodeSuccess(m.Protocol, m.CallID, m.MethodID, []byte{0x03})
	back, err := rmc.Decode(resp)
	if err != nil {
		t.Fatal(err)
	}
	if !back.IsSuccess || back.CallID != 99 || back.MethodID != 0x02 {
		t.Fatalf("decoded %+v", back)
	}
}

type ackRecorder struct {
	net.Conn
	frames bytes.Buffer
}

func (r *ackRecorder) SetWriteDeadline(time.Time) error { return nil }
func (r *ackRecorder) Write(b []byte) (int, error)      { return r.frames.Write(b) }

func TestDataRetransmit(t *testing.T) {
	wire := &ackRecorder{}
	calls := 0
	c := &Connection{conn: wire, Endpoint: &Endpoint{OnRMC: func(_ *Connection, msg *rmc.RMCMessage) []byte {
		calls++
		if msg.CallID != 48 || !bytes.Equal(msg.Body, []byte{1, 2}) {
			t.Fatalf("bad reassembly: %+v", msg)
		}
		return nil
	}}}
	data := rmc.EncodeRequest(0x6d, 1, 48, []byte{1, 2})
	first := &Packet{Type: Data, Flags: FlagReliable | FlagNeedsAck, SequenceID: 65535, FragmentID: 1, Payload: data[:6]}
	last := &Packet{Type: Data, Flags: first.Flags, SequenceID: 0, Payload: data[6:]}
	next := &Packet{Type: Data, Flags: first.Flags, SequenceID: 1, Payload: data}
	c.handleData(&Packet{Type: Data, Flags: FlagAck, SequenceID: 65535})
	for _, p := range []*Packet{first, first, last, last, next, first, last, next} {
		c.handleData(p)
		ack, n, err := Decode(wire.frames.Bytes())
		if err != nil || n != wire.frames.Len() || !ack.HasFlag(FlagAck) || ack.SequenceID != p.SequenceID || ack.FragmentID != p.FragmentID {
			t.Fatalf("bad ack %+v: %v", ack, err)
		}
		wire.frames.Reset()
	}
	if calls != 2 || len(c.fragBuf) != 0 {
		t.Fatalf("calls=%d pending=%d", calls, len(c.fragBuf))
	}
}

func TestDataSequenceWindow(t *testing.T) {
	c := new(Connection)
	if !c.acceptData(0) || !c.acceptData(2) || !c.acceptData(1) || c.acceptData(1) || !c.acceptData(100) || c.acceptData(2) {
		t.Fatal("gap or stale sequence mishandled")
	}
	if !new(Connection).acceptData(100) {
		t.Fatal("sequence shared between connections")
	}
}

func TestOutboundFragments(t *testing.T) {
	for _, size := range []int{1, 1024, 1025, 1552, 2048, 2654, 256 * fragmentSize} {
		wire := &ackRecorder{}
		c := &Connection{conn: wire, Endpoint: &Endpoint{FragmentData: true}, SendSeq: 65534}
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(i % 251)
		}
		if err := c.sendData(data); err != nil {
			t.Fatal(err)
		}
		for i := 1; len(data) > 0; i++ {
			p, n, err := Decode(wire.frames.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			wire.frames.Next(n)
			id := uint8(0)
			if len(data) > fragmentSize {
				id = uint8(i)
			}
			k := min(len(data), fragmentSize)
			if p.Type != Data || p.Flags != FlagReliable|FlagNeedsAck || p.FragmentID != id || p.SequenceID != uint16(65534+i) || !bytes.Equal(p.Payload, data[:k]) {
				t.Fatalf("size %d fragment %d", size, i)
			}
			data = data[k:]
		}
		if wire.frames.Len() != 0 {
			t.Fatal("extra fragment")
		}
	}
	wire := &ackRecorder{}
	c := &Connection{conn: wire, Endpoint: &Endpoint{FragmentData: true}}
	if c.sendData(make([]byte, 256*fragmentSize+1)) == nil || wire.frames.Len() != 0 {
		t.Fatal("oversized message was partially written")
	}
	c.Endpoint.FragmentData = false
	if err := c.sendData(make([]byte, 2654)); err != nil {
		t.Fatal(err)
	}
	if p, n, err := Decode(wire.frames.Bytes()); err != nil || n != wire.frames.Len() || p.FragmentID != 0 {
		t.Fatal("unexpected fragmentation on other titles")
	}
}

func readPRUDPFrame(t *testing.T, conn net.Conn, timeout time.Duration) *Packet {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	head := make([]byte, 12)
	if _, err := conn.Read(head[:1]); err != nil {
		t.Fatalf("read head[0]: %v", err)
	}
	for off := 1; off < 12; {
		n, err := conn.Read(head[off:])
		if err != nil {
			t.Fatalf("read head: %v", err)
		}
		off += n
	}
	rest := make([]byte, int(head[1])+int(binary.LittleEndian.Uint16(head[2:4])))
	for off := 0; off < len(rest); {
		n, err := conn.Read(rest[off:])
		if err != nil {
			t.Fatalf("read rest: %v", err)
		}
		off += n
	}
	p, _, err := Decode(append(head, rest...))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return p
}

// A connected secure endpoint sends a keepalive PING when idle instead of
// dropping the session at IdleTimeout, stays alive while the client ACKs it,
// and closes after PingTimeout when the client stops responding.
func TestSecureIdleKeepalivePing(t *testing.T) {
	disconnected := make(chan struct{}, 1)
	ep := &Endpoint{
		Name:        "test/secure",
		IsSecure:    true,
		IdleTimeout: 50 * time.Millisecond,
		PingTimeout: 50 * time.Millisecond,
		RecallPID:   func(string) (uint64, bool) { return 77, true },
		OnRMC: func(_ *Connection, msg *rmc.RMCMessage) []byte {
			return rmc.EncodeSuccess(msg.Protocol, msg.CallID, msg.MethodID, []byte{0x42})
		},
		OnDisconnect: func(*Connection) {
			disconnected <- struct{}{}
		},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep.Listen(ln)
	defer ep.Close()

	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()

	syn := &Packet{
		SourceStreamType:       StreamType(10),
		DestinationStreamType:  StreamType(10),
		SourceVirtualPort:      15,
		DestinationVirtualPort: 1,
		Type:                   Syn,
		Flags:                  FlagNeedsAck,
		MinorVersion:           5,
	}
	if _, err := cli.Write(syn.Encode()); err != nil {
		t.Fatal(err)
	}
	synAck := readPRUDPFrame(t, cli, time.Second)
	if synAck.Type != Syn || !synAck.HasFlag(FlagAck) {
		t.Fatalf("expected SYN-ACK, got %+v", synAck)
	}

	connPkt := &Packet{
		SourceStreamType:       StreamType(10),
		DestinationStreamType:  StreamType(10),
		SourceVirtualPort:      15,
		DestinationVirtualPort: 1,
		Type:                   Connect,
		Flags:                  FlagReliable | FlagNeedsAck,
		SequenceID:             1,
	}
	if _, err := cli.Write(connPkt.Encode()); err != nil {
		t.Fatal(err)
	}
	connAck := readPRUDPFrame(t, cli, time.Second)
	if connAck.Type != Connect || !connAck.HasFlag(FlagAck) || connAck.MinorVersion != 5 {
		t.Fatalf("expected CONNECT-ACK minor=5, got %+v", connAck)
	}

	// Stay idle past two IdleTimeout intervals and answer each server PING.
	for wantSeq := uint16(1); wantSeq <= 2; wantSeq++ {
		ping := readPRUDPFrame(t, cli, time.Second)
		if ping.Type != Ping || !ping.HasFlag(FlagNeedsAck) || ping.SequenceID != wantSeq {
			t.Fatalf("expected keepalive PING seq=%d, got %+v", wantSeq, ping)
		}
		pingAck := &Packet{
			SourceStreamType:       StreamType(10),
			DestinationStreamType:  StreamType(10),
			SourceVirtualPort:      15,
			DestinationVirtualPort: 1,
			Type:                   Ping,
			Flags:                  FlagAck,
			SequenceID:             ping.SequenceID,
		}
		if _, err := cli.Write(pingAck.Encode()); err != nil {
			t.Fatal(err)
		}
	}

	// Send an RMC DATA request after surviving idle pings; SendSeq must still start at 1.
	req := &Packet{
		SourceStreamType:       StreamType(10),
		DestinationStreamType:  StreamType(10),
		SourceVirtualPort:      15,
		DestinationVirtualPort: 1,
		Type:                   Data,
		Flags:                  FlagReliable | FlagNeedsAck,
		SequenceID:             2,
		Payload:                rmc.EncodeRequest(0x6E, 10, 1, nil),
	}
	if _, err := cli.Write(req.Encode()); err != nil {
		t.Fatal(err)
	}
	dataAck := readPRUDPFrame(t, cli, time.Second)
	if dataAck.Type != Data || !dataAck.HasFlag(FlagAck) {
		t.Fatalf("expected DATA-ACK, got %+v", dataAck)
	}
	resp := readPRUDPFrame(t, cli, time.Second)
	if resp.Type != Data || resp.SequenceID != 1 {
		t.Fatalf("expected response DATA seq=1 (uncorrupted by pings), got %+v", resp)
	}

	// Now ignore the next keepalive PING and verify the server disconnects after PingTimeout.
	ping3 := readPRUDPFrame(t, cli, time.Second)
	if ping3.Type != Ping || ping3.SequenceID != 3 {
		t.Fatalf("expected third keepalive PING, got %+v", ping3)
	}
	select {
	case <-disconnected:
	case <-time.After(time.Second):
		t.Fatal("server did not disconnect after unanswered keepalive PING")
	}
}

// A WebSocket-upgraded secure session probes idle clients with RFC 6455
// WebSocket Ping (0x9) frames rather than injecting PRUDPLite PING frames,
// stays alive while answered with Pong (0xA), and drops after PingTimeout.
func TestSecureWebSocketIdleKeepalivePing(t *testing.T) {
	disconnected := make(chan struct{}, 1)
	ep := &Endpoint{
		Name:        "test/secure-ws",
		IsSecure:    true,
		IdleTimeout: 50 * time.Millisecond,
		PingTimeout: 50 * time.Millisecond,
		RecallPID:   func(string) (uint64, bool) { return 88, true },
		OnRMC: func(_ *Connection, msg *rmc.RMCMessage) []byte {
			return rmc.EncodeSuccess(msg.Protocol, msg.CallID, msg.MethodID, []byte{0x99})
		},
		OnDisconnect: func(*Connection) {
			disconnected <- struct{}{}
		},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ep.Listen(ln)
	defer ep.Close()

	raw, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	req := "GET / HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: upgrade\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: NEX\r\n\r\n"
	if _, err := raw.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(raw)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("ws upgrade: %v %v", resp, err)
	}

	writeWS := func(opcode byte, payload []byte) {
		t.Helper()
		mask := [4]byte{1, 2, 3, 4}
		hdr := []byte{0x80 | opcode}
		if len(payload) < 126 {
			hdr = append(hdr, 0x80|byte(len(payload)))
		} else {
			hdr = append(hdr, 0x80|126, byte(len(payload)>>8), byte(len(payload)))
		}
		hdr = append(hdr, mask[:]...)
		masked := make([]byte, len(payload))
		for i, b := range payload {
			masked[i] = b ^ mask[i%4]
		}
		if _, err := raw.Write(append(hdr, masked...)); err != nil {
			t.Fatalf("write ws frame: %v", err)
		}
	}
	readWS := func() (byte, []byte) {
		t.Helper()
		_ = raw.SetReadDeadline(time.Now().Add(time.Second))
		var h [2]byte
		if _, err := io.ReadFull(br, h[:]); err != nil {
			t.Fatalf("read ws header: %v", err)
		}
		length := int(h[1] & 0x7F)
		if length == 126 {
			var ext [2]byte
			if _, err := io.ReadFull(br, ext[:]); err != nil {
				t.Fatalf("read ws ext len: %v", err)
			}
			length = int(binary.BigEndian.Uint16(ext[:]))
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(br, payload); err != nil {
			t.Fatalf("read ws payload: %v", err)
		}
		return h[0] & 0x0F, payload
	}

	syn := &Packet{
		SourceStreamType:       StreamType(10),
		DestinationStreamType:  StreamType(10),
		SourceVirtualPort:      15,
		DestinationVirtualPort: 1,
		Type:                   Syn,
		Flags:                  FlagNeedsAck,
		MinorVersion:           5,
	}
	writeWS(0x2, syn.Encode())
	op, payload := readWS()
	synAck, _, err := Decode(payload)
	if op != 0x2 || err != nil || synAck.Type != Syn || !synAck.HasFlag(FlagAck) {
		t.Fatalf("SYN-ACK: op=%#x err=%v pkt=%+v", op, err, synAck)
	}

	connPkt := &Packet{
		SourceStreamType:       StreamType(10),
		DestinationStreamType:  StreamType(10),
		SourceVirtualPort:      15,
		DestinationVirtualPort: 1,
		Type:                   Connect,
		Flags:                  FlagReliable | FlagNeedsAck,
		SequenceID:             1,
	}
	writeWS(0x2, connPkt.Encode())
	op, payload = readWS()
	connAck, _, err := Decode(payload)
	if op != 0x2 || err != nil || connAck.Type != Connect || !connAck.HasFlag(FlagAck) || connAck.MinorVersion != 5 {
		t.Fatalf("CONNECT-ACK: op=%#x err=%v pkt=%+v", op, err, connAck)
	}

	// Survive two idle intervals by answering RFC 6455 WS Ping (0x9) with Pong (0xA).
	for range 2 {
		op, payload = readWS()
		if op != 0x9 {
			t.Fatalf("expected WS Ping (0x9), got op=%#x len=%d", op, len(payload))
		}
		writeWS(0xA, payload)
	}

	// Send an RMC request after surviving WS keepalives.
	rmcReq := &Packet{
		SourceStreamType:       StreamType(10),
		DestinationStreamType:  StreamType(10),
		SourceVirtualPort:      15,
		DestinationVirtualPort: 1,
		Type:                   Data,
		Flags:                  FlagReliable | FlagNeedsAck,
		SequenceID:             2,
		Payload:                rmc.EncodeRequest(0x6E, 10, 1, nil),
	}
	writeWS(0x2, rmcReq.Encode())
	op, payload = readWS()
	dataAck, _, err := Decode(payload)
	if op != 0x2 || err != nil || dataAck.Type != Data || !dataAck.HasFlag(FlagAck) {
		t.Fatalf("DATA-ACK: op=%#x err=%v pkt=%+v", op, err, dataAck)
	}
	op, payload = readWS()
	rmcResp, _, err := Decode(payload)
	if op != 0x2 || err != nil || rmcResp.Type != Data || rmcResp.SequenceID != 1 {
		t.Fatalf("DATA resp: op=%#x err=%v pkt=%+v", op, err, rmcResp)
	}

	// Ignore the third WS Ping and confirm PingTimeout closes the session.
	op, _ = readWS()
	if op != 0x9 {
		t.Fatalf("expected third WS Ping (0x9), got op=%#x", op)
	}
	select {
	case <-disconnected:
	case <-time.After(time.Second):
		t.Fatal("server did not disconnect after unanswered WS Ping")
	}
}

func TestPostConnectFrameSummary(t *testing.T) {
	wire := &ackRecorder{}
	c := &Connection{conn: wire, State: StateConnected, Endpoint: &Endpoint{}}
	c.handle(&Packet{Type: Ping, Flags: FlagNeedsAck, SequenceID: 1}, nil)
	c.handle(&Packet{Type: Ping, Flags: FlagNeedsAck, SequenceID: 2}, nil)
	c.handle(&Packet{Type: Data, Flags: FlagAck, SequenceID: 1}, nil)
	c.handle(&Packet{Type: Data, Flags: FlagMultiAck, SequenceID: 0}, nil)
	got := c.postSummary()
	want := []string{"DATA-ACK/flags0x1:1", "DATA-MULTIACK/flags0x200:1", "PING/flags0x4:2"}
	if len(got) != len(want) {
		t.Fatalf("postSummary=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("postSummary[%d]=%q want=%q", i, got[i], want[i])
		}
	}
	if c.lastNonRMC != "DATA/flags0x200/seq0/0B" {
		t.Fatalf("lastNonRMC=%q", c.lastNonRMC)
	}
}

func TestUnknownPacketTypeKeepaliveAckAndSummary(t *testing.T) {
	wire := &ackRecorder{}
	c := &Connection{
		conn:     wire,
		State:    StateConnected,
		Endpoint: &Endpoint{},
		srcType:  StreamType(10),
		srcPort:  1,
		dstType:  StreamType(10),
		dstPort:  15,
	}

	// Pia 5.19 sends PRUDP packet type 8 (empty payload, FlagNeedsAck) every ~3s
	// on Smash Ultimate's secure stream.
	c.handle(&Packet{
		SourceStreamType:       StreamType(10),
		DestinationStreamType:  StreamType(10),
		SourceVirtualPort:      15,
		DestinationVirtualPort: 1,
		Type:                   PacketType(8),
		Flags:                  FlagNeedsAck,
		SequenceID:             7,
		FragmentID:             0,
	}, nil)

	if wire.frames.Len() == 0 {
		t.Fatal("expected ACK for connected PRUDP type-8 NeedsAck packet")
	}
	ack, n, err := Decode(wire.frames.Bytes())
	if err != nil || n != wire.frames.Len() {
		t.Fatalf("decode ACK: err=%v n=%d len=%d", err, n, wire.frames.Len())
	}
	if ack.Type != PacketType(8) || ack.Flags != FlagAck || ack.SequenceID != 7 || ack.FragmentID != 0 {
		t.Fatalf("unexpected ACK: %+v", ack)
	}
	if ack.SourceStreamType != StreamType(10) || ack.DestinationStreamType != StreamType(10) ||
		ack.SourceVirtualPort != 1 || ack.DestinationVirtualPort != 15 {
		t.Fatalf("ACK virtual ports not mirrored: %+v", ack)
	}

	// A type-8 frame that already carries FlagAck must not trigger an ACK loop.
	wire.frames.Reset()
	c.handle(&Packet{Type: PacketType(8), Flags: FlagAck | FlagNeedsAck, SequenceID: 8}, nil)
	if wire.frames.Len() != 0 {
		t.Fatalf("expected no ACK for type-8 frame with FlagAck set, wrote %d bytes", wire.frames.Len())
	}

	// Short (<5B) DATA frames are also accounted for in postSummary.
	c.handle(&Packet{Type: Data, Flags: 0, SequenceID: 0, Payload: []byte{0x01, 0x02}}, nil)

	// Unconnected sessions must not ACK unknown packet types.
	unconnWire := &ackRecorder{}
	unconn := &Connection{conn: unconnWire, State: StateNew, Endpoint: &Endpoint{}}
	unconn.handle(&Packet{Type: PacketType(8), Flags: FlagNeedsAck, SequenceID: 1}, nil)
	if unconnWire.frames.Len() != 0 {
		t.Fatalf("expected no ACK before CONNECT, wrote %d bytes", unconnWire.frames.Len())
	}

	got := c.postSummary()
	want := []string{"DATA-SHORT/flags0x0:1", "type0x8/flags0x4:1", "type0x8/flags0x5:1"}
	if len(got) != len(want) {
		t.Fatalf("postSummary=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("postSummary[%d]=%q want=%q", i, got[i], want[i])
		}
	}
	if c.lastNonRMC != "DATA/flags0x0/seq0/2B" {
		t.Fatalf("lastNonRMC=%q", c.lastNonRMC)
	}
}

func TestSecureConnectSupersedesStaleConnection(t *testing.T) {
	oldClient, oldServer := net.Pipe()
	defer oldClient.Close()
	defer oldServer.Close()

	var disconnected []*Connection
	var connected []*Connection
	ep := &Endpoint{
		Name:     "super-smash-bros-ultimate/secure",
		IsSecure: true,
		conns:    map[string]*Connection{},
		OnDisconnect: func(c *Connection) {
			disconnected = append(disconnected, c)
		},
		OnConnect: func(c *Connection) {
			connected = append(connected, c)
		},
	}

	oldConn := &Connection{
		Endpoint: ep,
		Remote:   &net.TCPAddr{IP: net.IPv4(198, 51, 100, 10), Port: 40001},
		Host:     "198.51.100.10",
		PID:      999,
		ID:       10,
		State:    StateConnected,
		conn:     oldServer,
	}
	ep.conns[oldConn.Remote.String()] = oldConn

	newWire := &ackRecorder{}
	newConn := &Connection{
		Endpoint: ep,
		Remote:   &net.TCPAddr{IP: net.IPv4(198, 51, 100, 10), Port: 40002},
		Host:     "198.51.100.10",
		ID:       11,
		State:    StateNew,
		conn:     newWire,
	}
	ep.conns[newConn.Remote.String()] = newConn
	ep.RecallPID = func(string) (uint64, bool) { return 999, true }

	// Completing CONNECT on newConn must immediately evict oldConn, fire
	// OnDisconnect(oldConn) once, drop oldConn's socket, and route
	// ConnectionByPID(999) exclusively to newConn.
	newConn.handleConnect(&Packet{Type: Connect, SequenceID: 1, MinorVersion: 1}, nil)

	if len(disconnected) != 1 || disconnected[0] != oldConn {
		t.Fatalf("OnDisconnect calls = %v, want [%p]", disconnected, oldConn)
	}
	if len(connected) != 1 || connected[0] != newConn {
		t.Fatalf("OnConnect calls = %v, want [%p]", connected, newConn)
	}
	got, ok := ep.ConnectionByPID(999)
	if !ok || got != newConn {
		t.Fatalf("ConnectionByPID(999) = (%p, %v), want (%p, true)", got, ok, newConn)
	}
	// oldConn's later serve() exit calling forget(oldConn) must NOT fire OnDisconnect again.
	ep.forget(oldConn)
	if len(disconnected) != 1 {
		t.Fatalf("forget(oldConn) fired OnDisconnect again: %d calls", len(disconnected))
	}
	// Verify oldConn's underlying socket was actually closed.
	buf := make([]byte, 1)
	if _, err := oldClient.Read(buf); err == nil {
		t.Fatal("expected oldClient.Read to fail after oldConn was superseded and dropped")
	}
}

func TestConnectedTicketPIDs(t *testing.T) {
	e := &Endpoint{IsSecure: true, conns: map[string]*Connection{
		"half-open":  {PID: 1, SessionKey: testSourceKey},
		"ticketless": {PID: 2, State: StateConnected},
		"unknown":    {State: StateConnected, SessionKey: testSourceKey},
		"player":     {PID: 3, State: StateConnected, SessionKey: testSourceKey},
	}}
	if got := e.ConnectedTicketPIDs(); len(got) != 1 || got[0] != 3 {
		t.Fatalf("reported %v", got)
	}
}

package prudplite

import (
	"bytes"
	"encoding/binary"
	"net"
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

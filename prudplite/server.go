// Raw PRUDPLite-over-TLS connection state machine.
//
// Switch titles speak raw PRUDPLite frames over a TLS stream: no websocket
// upgrade, no payload encryption (TLS carries confidentiality), no reliable
// retransmission (TCP carries reliability and ordering). The state machine
// mirrors the handshake shapes of a known-working server:
//
//   - SYN-ACK: flags ACK|HAS_SIZE, support option, connection signature.
//   - CONNECT: the client's Lite signature proves the access key; a secure
//     endpoint's payload carries [buffer ticket][buffer check-data] and the
//     CONNECT-ACK answers [u32 4][u32 check+1], proving we hold the session
//     key. An empty payload falls back to the by-IP PID recall (leniency
//     path, same as the working server).
//   - DATA: RELIABLE|NEEDS_ACK client frames are acked; our responses go out
//     as RELIABLE|NEEDS_ACK without HAS_SIZE; acks/multi-acks are consumed,
//     never parsed as RMC.
package prudplite

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

// Endpoint serves one PRUDP virtual stream on one TLS listener.
type Endpoint struct {
	// Name labels this endpoint's log lines ("mario-kart-8-deluxe/secure").
	Name     string
	StreamID uint8
	IsSecure bool
	// FragmentData splits large messages for clients with small receive buffers.
	FragmentData bool
	// AccessKey is the title's PRUDP access key. When set, CONNECT frames
	// are required to carry a valid Lite signature (HMAC over the
	// connection signature keyed with md5(accessKey)).
	AccessKey string
	// KerberosKey is the secure server account's derived key; it decrypts
	// the ticket inside a secure CONNECT payload. Required when IsSecure.
	KerberosKey []byte
	// RequireTicket refuses empty secure CONNECTs before any by-IP recall.
	// The daemon enables this by default; explicit legacy tests may opt out.
	RequireTicket bool
	// RecallPID resolves a ticketless secure CONNECT to a login PID by
	// client IP. Returning false drops the connection.
	RecallPID    func(host string) (uint64, bool)
	OnConnect    func(c *Connection)
	OnRMC        func(c *Connection, msg *rmc.RMCMessage) (response []byte)
	OnDisconnect func(c *Connection)
	// OnHandshake observes every client CONNECT frame before the access-key
	// check, with the raw frame bytes and the decoded packet (c.Signature
	// is the connection signature the SYN-ACK carried, the value the
	// client's Lite proof signs). The honeypot logger uses it to capture
	// handshakes for offline key recovery; nil (every title) leaves the
	// CONNECT path exactly as it was. The hook must not retain raw.
	OnHandshake func(c *Connection, raw []byte, p *Packet)
	// QuietNotImplemented logs rmc.ResultNotImplemented (0x00010002) replies
	// without the "ERROR" token. Used by the SNI honeypot, which returns
	// NotImplemented by design for every RMC call.
	QuietNotImplemented bool
	// IdleTimeout bounds how long a connection may sit silent before the server
	// sends a keepalive PING (connected secure endpoints) or closes it. Zero
	// defaults to 120s.
	IdleTimeout time.Duration
	// PingTimeout bounds how long a connected secure endpoint waits for a
	// client reply after sending a keepalive PING. Zero defaults to 30s.
	PingTimeout time.Duration

	ln     net.Listener
	mu     sync.Mutex
	conns  map[string]*Connection
	quit   chan struct{}
	nextID atomic.Uint32
}

// ConnectionByPID returns the live connection for a principal, if it has one.
// Server-initiated pushes address a player, not a socket. When multiple
// connections overlap transiently for the same PID, the newest (highest ID)
// wins deterministically rather than Go's random map order.
func (e *Endpoint) ConnectionByPID(pid uint64) (*Connection, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var best *Connection
	for _, c := range e.conns {
		if c.PID == pid && c.State == StateConnected {
			if best == nil || c.ID > best.ID {
				best = c
			}
		}
	}
	return best, best != nil
}

// ConnectedTicketPIDs snapshots established ticketed sessions. The endpoint
// also holds sockets that have not completed CONNECT yet.
func (e *Endpoint) ConnectedTicketPIDs() []uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	var pids []uint64
	for _, c := range e.conns {
		if c.State == StateConnected && c.PID != 0 && len(c.SessionKey) > 0 {
			pids = append(pids, c.PID)
		}
	}
	return pids
}

// Connections is a snapshot of the endpoint's live connections.
func (e *Endpoint) Connections() []*Connection {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*Connection, 0, len(e.conns))
	for _, c := range e.conns {
		out = append(out, c)
	}
	return out
}

// Drop closes the connection from the server side. Its serve loop ends on the
// closed socket, forgets it and runs OnDisconnect as for any other hang-up.
func (c *Connection) Drop() {
	c.writeMu.Lock()
	conn := c.conn
	c.writeMu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

// Listen starts serving the endpoint on an already-open TLS listener.
func (e *Endpoint) Listen(ln net.Listener) {
	e.mu.Lock()
	e.conns = map[string]*Connection{}
	e.mu.Unlock()
	e.quit = make(chan struct{})
	e.ln = ln
	go e.acceptLoop()
}

// Close stops the listener.
func (e *Endpoint) Close() {
	select {
	case <-e.quit:
	default:
		close(e.quit)
	}
	if e.ln != nil {
		e.ln.Close()
	}
}

func (e *Endpoint) acceptLoop() {
	for {
		conn, err := e.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-e.quit:
				return
			default:
				continue
			}
		}
		tcp, ok := conn.RemoteAddr().(*net.TCPAddr)
		if !ok {
			conn.Close()
			continue
		}
		c := &Connection{
			Endpoint: e,
			Remote:   tcp,
			Host:     tcp.IP.String(),
			conn:     conn,
			// The connection id the client is told to call itself (RVCID).
			// Per connection, never a constant: two consoles handed the same
			// id cannot address each other in the P2P mesh.
			ID:       e.nextID.Add(1),
			opened:   time.Now(),
			carriage: "bare",
		}
		e.mu.Lock()
		// Keyed by address AND port. Keyed by address alone, two players behind
		// one NAT — or every player, behind a forwarder that rewrites the source
		// — shared a slot: the newer connection evicted the older from the
		// table, pushes to the evicted player went nowhere, and whichever closed
		// first deleted the other's entry.
		e.conns[c.Remote.String()] = c
		e.mu.Unlock()
		go c.serve()
	}
}

func (e *Endpoint) forget(c *Connection) {
	key := ""
	if c.Remote != nil {
		key = c.Remote.String()
	}
	e.mu.Lock()
	cur, had := e.conns[key]
	if had && cur == c {
		delete(e.conns, key)
	} else {
		had = false
	}
	e.mu.Unlock()
	if had && e.OnDisconnect != nil {
		e.OnDisconnect(c)
	}
}

// Connection is one client's PRUDPLite session.
type Connection struct {
	// NativeRelayRequested belongs to this secure socket only. A replacement
	// connection for the same principal must request its own descriptor.
	NativeRelayRequested atomic.Bool

	Endpoint *Endpoint
	Remote   *net.TCPAddr
	Host     string // client IP — the recall key

	PID        uint64
	ID         uint32 // the connection id we assign (RVCID)
	CID        uint32 // the connection id the client claimed in its CONNECT
	Signature  []byte // our connection signature (SYN-ACK)
	SessionKey []byte

	// stations are the client's station URLs as last reported: its LAN
	// address and the public one we observed or it told us. ReplaceURL
	// rewrites them mid-session, and the NAT probe path reads them.
	stationMu sync.Mutex
	stations  []string

	// Learned virtual ports (from the client's SYN): we answer AS the
	// port the client targeted and address the client's source port.
	srcType, dstType StreamType
	srcPort, dstPort uint8
	minorVersion     uint8

	State   int
	SendSeq uint16
	pingSeq uint16

	recvSeq  uint16
	recvSeen uint64 // bit n marks reliable DATA recvSeq-n, owned by the read loop
	fragBuf  []byte
	conn     net.Conn
	writeMu  sync.Mutex

	// What the closing line reports: a session that ends badly is described
	// by how far it got and the last thing it asked.
	opened   time.Time
	frames   int
	calls    int
	lastCall string
	carriage string

	// Frame summaries received before CONNECT — the failing handshake, in the
	// client's own words, one entry per frame (bounded, newest kept).
	preConnect []string

	// Post-CONNECT non-RMC frame counts (PING, DATA-ACK, MULTIACK, duplicate
	// DATA) and last non-RMC frame summary, zero PII, for diagnosing client
	// keepalive or retransmission disconnects without packet captures.
	postCounts map[string]int
	lastNonRMC string
}

func (c *Connection) notePostFrame(label string, p *Packet) {
	if c.State != StateConnected {
		return
	}
	if c.postCounts == nil {
		c.postCounts = map[string]int{}
	}
	if _, ok := c.postCounts[label]; ok || len(c.postCounts) < 16 {
		c.postCounts[label]++
	}
	c.lastNonRMC = frameSummary(p)
}

func (c *Connection) postSummary() []string {
	if len(c.postCounts) == 0 {
		return nil
	}
	keys := make([]string, 0, len(c.postCounts))
	for k := range c.postCounts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s:%d", k, c.postCounts[k]))
	}
	return out
}

// frameSummary names one received frame compactly: type, flags, sequence and
// payload length — enough to recognise a handshake retry pattern in a log.
func frameSummary(p *Packet) string {
	return fmt.Sprintf("%s/flags%#x/seq%d/%dB", typeName(p.Type), p.Flags, p.SequenceID, len(p.Payload))
}

// typeName spells a PRUDPLite packet type for logs.
func typeName(t PacketType) string {
	switch t {
	case Syn:
		return "SYN"
	case Connect:
		return "CONNECT"
	case Data:
		return "DATA"
	case Disconnect:
		return "DISCONNECT"
	case Ping:
		return "PING"
	}
	return fmt.Sprintf("type0x%X", uint8(t))
}

// SetStations replaces the connection's station list.
func (c *Connection) SetStations(urls []string) {
	c.stationMu.Lock()
	c.stations = append([]string(nil), urls...)
	c.stationMu.Unlock()
}

// Stations returns the connection's station list.
func (c *Connection) Stations() []string {
	c.stationMu.Lock()
	defer c.stationMu.Unlock()
	return append([]string(nil), c.stations...)
}

// SendRMC pushes a serialised RMC message to the client on its own reply path.
// The virtual-port routing is the one learned from the client's SYN, which is
// what the console requires — a hardcoded source port is dropped silently.
func (c *Connection) SendRMC(payload []byte) error {
	if c.State != StateConnected {
		return fmt.Errorf("prudplite: push to a connection that is not connected")
	}
	return c.sendData(payload)
}

// Connection states.
const (
	StateNew       = 0
	StateConnected = 1
)

// writeTimeout bounds every frame write. A handler holds its title's lock while
// it pushes to other players, so one peer that stops reading must fail its own
// write rather than stall every connection of that title.
const writeTimeout = 10 * time.Second

func (c *Connection) send(p *Packet) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.write(p)
}

// write is send without the lock, for callers that already hold writeMu.
func (c *Connection) write(p *Packet) error {
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err := c.conn.Write(p.Encode())
	return err
}

// mirror copies the virtual port routing of a received frame onto a reply.
func (c *Connection) mirror(p *Packet) {
	p.SourceStreamType = c.srcType
	p.DestinationStreamType = c.dstType
	p.SourceVirtualPort = c.srcPort
	p.DestinationVirtualPort = c.dstPort
}

// ack replies to p with a bare ACK (same type, mirrored routing, carrying the
// acknowledged sequence id).
func (c *Connection) ack(p *Packet) {
	ack := &Packet{Type: p.Type, Flags: FlagAck, SequenceID: p.SequenceID, FragmentID: p.FragmentID}
	if p.SourceStreamType != 0 || p.DestinationStreamType != 0 || p.SourceVirtualPort != 0 || p.DestinationVirtualPort != 0 {
		ack.SourceStreamType = p.DestinationStreamType
		ack.DestinationStreamType = p.SourceStreamType
		ack.SourceVirtualPort = p.DestinationVirtualPort
		ack.DestinationVirtualPort = p.SourceVirtualPort
	} else {
		c.mirror(ack)
	}
	_ = c.send(ack)
}

// Keep each fragment below a single transport packet. The lock covers the
// whole RMC so a concurrent notification cannot enter the reassembly buffer.
const fragmentSize = 1024

func (c *Connection) sendData(payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.Endpoint != nil && c.Endpoint.FragmentData {
		// IDs 1..255 precede a final zero, including exact multiples.
		if len(payload) > 256*fragmentSize {
			return fmt.Errorf("prudplite: message too large to fragment: %d bytes", len(payload))
		}
		for id := uint8(1); len(payload) > fragmentSize; id++ {
			if err := c.writeData(payload[:fragmentSize], id); err != nil {
				return err
			}
			payload = payload[fragmentSize:]
		}
	}
	return c.writeData(payload, 0)
}

// writeData writes one frame while the caller holds writeMu.
func (c *Connection) writeData(payload []byte, fragmentID uint8) error {
	c.SendSeq++
	p := &Packet{
		Type:       Data,
		Flags:      FlagReliable | FlagNeedsAck,
		SequenceID: c.SendSeq,
		FragmentID: fragmentID,
		Payload:    payload,
	}
	c.mirror(p)
	return c.write(p)
}

const (
	defaultIdleTimeout = 120 * time.Second
	defaultPingTimeout = 30 * time.Second
)

func (c *Connection) sendPing() error {
	c.pingSeq++
	if c.pingSeq == 0 {
		c.pingSeq = 1
	}
	p := &Packet{
		Type:       Ping,
		Flags:      FlagNeedsAck,
		SequenceID: c.pingSeq,
	}
	c.mirror(p)
	return c.send(p)
}

func (c *Connection) serve() {
	// The catch-all: every connection says how it ended. A title that gives
	// up never tells the server why, so the server records what it can see —
	// who hung up, at which stage, after which call. Nothing here is
	// title-specific; it is the first thing to read for any title.
	reason := "unknown"
	defer func() {
		if r := recover(); r != nil {
			reason = fmt.Sprintf("PANIC in handler: %v\n%s", r, debug.Stack())
		}
		state := "before CONNECT"
		if c.State == StateConnected {
			state = "connected"
		}
		if post := c.postSummary(); len(post) > 0 {
			log.Printf("[%s] closed %s pid=%s %s carriage=%s age=%s frames=%d calls=%d last=%s saw=%v post=%v lastNonRMC=%s reason: %s",
				c.Endpoint.Name, redact.Tag(c.Remote), redact.Tag(c.PID), state, c.carriage,
				time.Since(c.opened).Round(time.Millisecond), c.frames, c.calls, c.lastCall, c.preConnect, post, c.lastNonRMC, reason)
		} else {
			log.Printf("[%s] closed %s pid=%s %s carriage=%s age=%s frames=%d calls=%d last=%s saw=%v reason: %s",
				c.Endpoint.Name, redact.Tag(c.Remote), redact.Tag(c.PID), state, c.carriage,
				time.Since(c.opened).Round(time.Millisecond), c.frames, c.calls, c.lastCall, c.preConnect, reason)
		}
		c.conn.Close()
		c.Endpoint.forget(c)
	}()
	// The client chooses the carriage: bare frames or a websocket upgrade.
	c.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	transport, err := sniffTransport(c.conn)
	if err != nil {
		reason = fmt.Sprintf("dropped before its first frame: %v", err)
		return
	}
	if _, ok := transport.(*wsConn); ok {
		c.carriage = "websocket"
	}
	c.writeMu.Lock()
	c.conn = transport
	c.writeMu.Unlock()
	idleTimeout := defaultIdleTimeout
	if c.Endpoint != nil && c.Endpoint.IdleTimeout > 0 {
		idleTimeout = c.Endpoint.IdleTimeout
	}
	pingTimeout := defaultPingTimeout
	if c.Endpoint != nil && c.Endpoint.PingTimeout > 0 {
		pingTimeout = c.Endpoint.PingTimeout
	}
	pingPending := false
	head := make([]byte, 12)
	for {
		wait := idleTimeout
		if pingPending {
			wait = pingTimeout
		}
		c.conn.SetReadDeadline(time.Now().Add(wait))
		ws, isWS := c.conn.(*wsConn)
		if isWS {
			ws.SetNotifyControl(pingPending)
		}
		n, err := c.conn.Read(head[:1])
		if isWS {
			ws.SetNotifyControl(false)
		}
		if errors.Is(err, errWSControl) {
			pingPending = false
			continue
		}
		if err != nil {
			var ne net.Error
			if n == 0 && errors.As(err, &ne) && ne.Timeout() && !isWSBroken(c.conn) &&
				c.State == StateConnected && c.Endpoint != nil && c.Endpoint.IsSecure && !pingPending {
				var perr error
				if isWS {
					perr = ws.SendPing()
				} else {
					perr = c.sendPing()
				}
				if perr != nil {
					reason = "keepalive ping failed: " + perr.Error()
					return
				}
				pingPending = true
				continue
			}
			if reason == "unknown" {
				if pingPending && errors.As(err, &ne) && ne.Timeout() {
					reason = "idle timeout: no response to keepalive ping"
				} else {
					reason = describeReadError(err)
				}
			}
			return
		}
		pingPending = false
		if _, err := io.ReadFull(c.conn, head[1:]); err != nil {
			if reason == "unknown" {
				reason = "mid-frame: " + describeReadError(err)
			}
			return
		}
		if head[0] != 0x80 {
			reason = fmt.Sprintf("not a PRUDPLite frame, header %x", head)
			return
		}
		optionsLength := int(head[1])
		payloadLength := int(binary.LittleEndian.Uint16(head[2:4]))
		rest := make([]byte, optionsLength+payloadLength)
		if _, err := io.ReadFull(c.conn, rest); err != nil {
			reason = "mid-frame: " + describeReadError(err)
			return
		}
		frame := append(append([]byte{}, head...), rest...)
		p, _, err := Decode(frame)
		if err != nil {
			reason = fmt.Sprintf("undecodable frame %x: %v", head, err)
			return
		}
		c.frames++
		if c.State != StateConnected {
			// A connection that never reaches CONNECT is the one whose
			// handshake is failing; record what it actually said so the
			// close line answers "which stage" without a capture.
			c.preConnect = append(c.preConnect, frameSummary(p))
			if len(c.preConnect) > 32 {
				c.preConnect = append(c.preConnect[:0:0], c.preConnect[1:]...)
			}
		}
		if p.Type == Disconnect && !p.HasFlag(FlagAck) {
			reason = "client sent DISCONNECT"
		}
		c.handle(p, frame)
	}
}

// describeReadError says who ended the stream, in words a log reader can act on.
func describeReadError(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "client closed the connection"
	case errors.As(err, &ne) && ne.Timeout():
		return "idle timeout: nothing from the client"
	case errors.Is(err, net.ErrClosed):
		return "closed by the server"
	}
	// A *net.OpError spells both addresses in its text; keep only the cause.
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Err != nil {
		return "read: " + oe.Err.Error()
	}
	return "read: " + err.Error()
}

func (c *Connection) handle(p *Packet, raw []byte) {
	switch p.Type {
	case Syn:
		c.notePostFrame(fmt.Sprintf("SYN/flags%#x", p.Flags), p)
		if !p.HasFlag(FlagAck) {
			c.handleSyn(p)
		}
	case Connect:
		c.notePostFrame(fmt.Sprintf("CONNECT/flags%#x", p.Flags), p)
		if !p.HasFlag(FlagAck) {
			c.handleConnect(p, raw)
		}
	case Data:
		c.handleData(p)
	case Ping:
		c.notePostFrame(fmt.Sprintf("PING/flags%#x", p.Flags), p)
		if !p.HasFlag(FlagAck) && p.HasFlag(FlagNeedsAck) {
			c.ack(p)
		}
	case Disconnect:
		if p.HasFlag(FlagAck) {
			c.notePostFrame(fmt.Sprintf("DISCONNECT-ACK/flags%#x", p.Flags), p)
			return
		}
		if p.HasFlag(FlagNeedsAck) {
			c.ack(p)
		}
		c.Endpoint.forget(c)
		c.conn.Close()
	default:
		// Undocumented keepalive / extension packet types (such as Pia 5.19's
		// PRUDP type 8 sent roughly every 3s on Smash Ultimate's secure stream):
		// record them in postCounts and ACK when the client asks for one so
		// idle sessions do not hit 2306-0332.
		c.notePostFrame(fmt.Sprintf("%s/flags%#x", typeName(p.Type), p.Flags), p)
		if c.State == StateConnected && !p.HasFlag(FlagAck) && p.HasFlag(FlagNeedsAck) {
			c.ack(p)
		}
	}
}

func (c *Connection) handleSyn(p *Packet) {
	// Learn the virtual ports: respond AS the port the client targeted.
	c.srcType, c.srcPort = p.DestinationStreamType, p.DestinationVirtualPort
	c.dstType, c.dstPort = p.SourceStreamType, p.SourceVirtualPort

	c.Signature = ConnectionSignature(c.Remote)
	if c.Signature == nil {
		c.Signature = random16()
	}
	c.minorVersion = minorVersion(p.MinorVersion)
	ack := &Packet{
		Type:               Syn,
		Flags:              FlagAck | FlagHasSize,
		SequenceID:         p.SequenceID,
		ConnectionSig:      c.Signature,
		MinorVersion:       c.minorVersion,
		SupportedFunctions: 0,
	}
	c.mirror(ack)
	_ = c.send(ack)
}

func (c *Connection) handleConnect(p *Packet, raw []byte) {
	// Observed before the access-key check: the honeypot captures CONNECTs
	// whose key it does not know, which a post-check hook would never see.
	if c.Endpoint.OnHandshake != nil {
		c.Endpoint.OnHandshake(c, raw, p)
	}
	// The client proves it knows the access key by signing our connection
	// signature. Only enforced when the endpoint knows its access key.
	if c.Endpoint.AccessKey != "" {
		expected := LitePacketSignature(c.Endpoint.AccessKey, p, c.Signature)
		if expected == nil || !equalBytes(expected, p.Signature) {
			log.Printf("prudplite: CONNECT bad signature from %s", redact.Tag(c.Remote))
			c.rejectConnect(p)
			return
		}
	}

	response, err := c.processConnectPayload(p.Payload)
	if err != nil {
		log.Printf("prudplite: CONNECT rejected from %s: %v", redact.Tag(c.Remote), err)
		c.rejectConnect(p)
		return
	}

	mv := c.minorVersion
	if mv == 0 && p.MinorVersion > 0 {
		mv = minorVersion(p.MinorVersion)
	}
	ack := &Packet{
		Type:         Connect,
		Flags:        FlagAck | FlagHasSize,
		SequenceID:   1,
		MinorVersion: mv,
		Payload:      response,
	}
	c.mirror(ack)
	if err := c.send(ack); err != nil {
		log.Printf("[%s] CONNECT-ACK send failed to %s pid=%s: %v",
			c.Endpoint.Name, redact.Tag(c.Remote), redact.Tag(c.PID), err)
		c.Endpoint.forget(c)
		c.conn.Close()
		return
	}
	var stale []*Connection
	if c.Endpoint.IsSecure && c.PID != 0 {
		// Evict any prior connection for this PID before marking c connected,
		// so server pushes (3001 notifications, InitiateProbe) never route to a
		// half-open zombie socket and its later idle timeout cannot kick c out
		// of a newly joined gathering.
		c.Endpoint.mu.Lock()
		for key, other := range c.Endpoint.conns {
			if other != c && other.PID == c.PID {
				delete(c.Endpoint.conns, key)
				stale = append(stale, other)
			}
		}
		c.Endpoint.mu.Unlock()
		for _, old := range stale {
			log.Printf("[%s] superseding stale connection %s pid=%s (replaced by %s)",
				c.Endpoint.Name, redact.Tag(old.Remote), redact.Tag(old.PID), redact.Tag(c.Remote))
			if c.Endpoint.OnDisconnect != nil {
				c.Endpoint.OnDisconnect(old)
			}
			old.Drop()
		}
	}
	c.Endpoint.mu.Lock()
	c.State = StateConnected
	c.Endpoint.mu.Unlock()
	if c.Endpoint.OnConnect != nil {
		c.Endpoint.OnConnect(c)
	}
}

// rejectConnect ends a failed CONNECT immediately: DISCONNECT, then close the
// stream. The old behaviour was silence — the TCP socket stayed open while
// PRUDP said nothing, so the client retransmitted the same CONNECT every ~2 s
// for ~30 s before giving up, 2306-0502 on screen the whole time. No ACK
// here: a bare Connect-Ack frame is indistinguishable on the wire from
// success, and the harness proves clients read it as one.
func (c *Connection) rejectConnect(p *Packet) {
	d := &Packet{Type: Disconnect, Flags: FlagNeedsAck, SequenceID: c.SendSeq}
	c.mirror(d)
	_ = c.send(d)
	c.Endpoint.forget(c)
	c.conn.Close()
}

// The endpoint lists a connection before CONNECT finishes. A lobby lookup
// can scan that list while another player is still signing in.
func (c *Connection) setPID(pid uint64) {
	c.Endpoint.mu.Lock()
	c.PID = pid
	c.Endpoint.mu.Unlock()
}

// processConnectPayload validates a CONNECT payload. On the secure endpoint
// it is [buffer ticket][buffer check-data]: the ticket decrypts with our
// secure key to the session, the check-data decrypts with the session key to
// (PID, CID, check); the reply proves we hold the session key. Returns nil
// for an empty response (auth endpoint, or ticketless recall).
func (c *Connection) processConnectPayload(payload []byte) ([]byte, error) {
	if !c.Endpoint.IsSecure {
		c.setPID(0)
		return nil, nil
	}
	if len(payload) == 0 {
		if c.Endpoint.RequireTicket {
			return nil, fmt.Errorf("secure CONNECT requires a session ticket")
		}
		if c.Endpoint.RecallPID == nil {
			return nil, fmt.Errorf("ticketless CONNECT without a recall hook")
		}
		pid, ok := c.Endpoint.RecallPID(c.Host)
		if !ok {
			return nil, fmt.Errorf("ticketless CONNECT not bound to a login")
		}
		c.setPID(pid)
		return nil, nil
	}
	if len(c.Endpoint.KerberosKey) == 0 {
		return nil, fmt.Errorf("secure CONNECT but the endpoint has no kerberos key")
	}
	in := &blobReader{b: payload}
	ticketData, err := in.Buffer()
	if err != nil {
		return nil, err
	}
	checkData, err := in.Buffer()
	if err != nil {
		return nil, err
	}
	st, err := switchnex.DecryptServerTicket(ticketData, c.Endpoint.KerberosKey)
	if err != nil {
		return nil, err
	}
	dec, err := switchnex.DecryptSum(st.SessionKey, checkData)
	if err != nil {
		return nil, err
	}
	if len(dec) != 16 { // u64 PID + u32 CID + u32 check
		return nil, fmt.Errorf("bad check-data size %d", len(dec))
	}
	pid := binary.LittleEndian.Uint64(dec[0:8])
	if pid != st.SourcePID {
		return nil, fmt.Errorf("pid %d != ticket source %d", pid, st.SourcePID)
	}
	c.setPID(pid)
	c.CID = binary.LittleEndian.Uint32(dec[8:12])
	c.SessionKey = st.SessionKey

	check := binary.LittleEndian.Uint32(dec[12:16])
	out := make([]byte, 0, 8)
	out = binary.LittleEndian.AppendUint32(out, 4)
	out = binary.LittleEndian.AppendUint32(out, check+1)
	return out, nil
}

// acceptData tracks a sliding window across uint16 wrap. TCP preserves order,
// so frames older than the window are stale. A gap may still be filled once.
func (c *Connection) acceptData(seq uint16) bool {
	delta := int16(seq - c.recvSeq)
	if c.recvSeen == 0 || delta > 0 {
		c.recvSeen = c.recvSeen<<uint16(delta) | 1
		c.recvSeq = seq
		return true
	}
	bit := uint64(1) << (c.recvSeq - seq)
	if bit == 0 || c.recvSeen&bit != 0 {
		return false
	}
	c.recvSeen |= bit
	return true
}

func (c *Connection) handleData(p *Packet) {
	// Acknowledgements of OUR data — never parsed as RMC, never re-acked.
	if p.HasFlag(FlagAck) {
		c.notePostFrame(fmt.Sprintf("DATA-ACK/flags%#x", p.Flags), p)
		return
	}
	// Aggregate ack: payload is [substream u8][count u8][base u16][extra u16]*.
	if p.HasFlag(FlagMultiAck) {
		c.notePostFrame(fmt.Sprintf("DATA-MULTIACK/flags%#x", p.Flags), p)
		return
	}
	if p.HasFlag(FlagNeedsAck) {
		c.ack(p)
	}

	// ACK retransmits, but never append a fragment or run an RMC twice.
	// Unreliable, unacknowledged packets may reuse a sequence number.
	if (p.HasFlag(FlagReliable) || p.HasFlag(FlagNeedsAck)) && !c.acceptData(p.SequenceID) {
		c.notePostFrame(fmt.Sprintf("DATA-DUP/flags%#x", p.Flags), p)
		return
	}

	// Fragment reassembly: fragments 1..n accumulate; fragment 0 completes the
	// message. TCP orders the stream, so plain appending is correct.
	if p.FragmentID != 0 {
		c.fragBuf = append(c.fragBuf, p.Payload...)
		return
	}
	assembled := append(c.fragBuf, p.Payload...)
	c.fragBuf = nil

	if len(assembled) < 5 {
		c.notePostFrame(fmt.Sprintf("DATA-SHORT/flags%#x", p.Flags), p)
		return
	}
	msg, err := rmc.DecodeRequest(assembled)
	if err != nil {
		log.Printf("prudplite: undecodable RMC from %s (%d bytes): %v", redact.Tag(c.Remote), len(assembled), err)
		return
	}
	c.calls++
	c.lastCall = fmt.Sprintf("proto=0x%X/method=0x%X", msg.Protocol, msg.MethodID)
	var response []byte
	if c.Endpoint.OnRMC != nil {
		response = c.Endpoint.OnRMC(c, msg)
	}
	// Every call and its answer, heads only, with the two outcomes that stall
	// a title spelled out: an error answer, and no answer at all.
	outcome := "ok"
	if code, isErr := rmc.ResponseError(response); isErr {
		if c.Endpoint.QuietNotImplemented && code == rmc.ResultNotImplemented {
			outcome = fmt.Sprintf("not-implemented 0x%08X", code)
		} else {
			outcome = fmt.Sprintf("ERROR 0x%08X", code)
		}
	} else if response == nil {
		outcome = "NO ANSWER SENT"
	}
	// Bodies carry names, pids and tickets, so they are never logged by
	// default: only sizes. NEX_TRACE_BODIES=1 adds the hex for a local debug
	// run (never set in production).
	if traceBodies {
		reqHead, respHead := 96, 48
		if msg.Protocol == 0x6D {
			// A session a client silently rejects can only be diagnosed from
			// every byte it was sent.
			reqHead, respHead = 2048, 2048
		}
		log.Printf("[%s] rmc body pid=%s call=%d req=%x resp=%x", c.Endpoint.Name, redact.Tag(c.PID), msg.CallID,
			headBytes(msg.Body, reqHead), headBytes(response, respHead))
	}
	log.Printf("[%s] rmc pid=%s proto=0x%X method=0x%X call=%d seq=%d frag=%d %s req=%dB resp=%dB",
		c.Endpoint.Name, redact.Tag(c.PID), msg.Protocol, msg.MethodID, msg.CallID, p.SequenceID, p.FragmentID, outcome,
		len(msg.Body), len(response))
	if response == nil {
		return
	}
	if err := c.sendData(response); err != nil {
		log.Printf("[%s] rmc pid=%s call=%d answer not delivered: %v", c.Endpoint.Name, redact.Tag(c.PID), msg.CallID, err)
	}
}

// traceBodies turns on hex dumps of RMC bodies, which carry names and ids. Off
// in production.
var traceBodies = os.Getenv("NEX_TRACE_BODIES") == "1"

func headBytes(b []byte, n int) []byte {
	if len(b) > n {
		return b[:n]
	}
	return b
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// minorVersion is the server's Lite minor version, clamped to the client's.
const serverMinorVersion = 5

func minorVersion(client uint8) uint8 {
	if client < serverMinorVersion {
		return client
	}
	return serverMinorVersion
}

func random16() []byte {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return b
}

// blobReader is a minimal u32le-length-prefixed blob reader (CONNECT payload).
type blobReader struct {
	b []byte
	o int
}

func (r *blobReader) Buffer() ([]byte, error) {
	if len(r.b)-r.o < 4 {
		return nil, fmt.Errorf("prudplite: truncated blob length")
	}
	n := int(binary.LittleEndian.Uint32(r.b[r.o:]))
	r.o += 4
	if n < 0 || len(r.b)-r.o < n {
		return nil, fmt.Errorf("prudplite: truncated blob (%d < %d)", len(r.b)-r.o, n)
	}
	v := append([]byte{}, r.b[r.o:r.o+n]...)
	r.o += n
	return v, nil
}

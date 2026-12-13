// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sync/atomic"
	"time"
)

// A receive-only, time- and event-bounded experiment. Fingerprints correlate
// retries within one run. Never record addresses, PIDs, or datagram contents.
type nativeLab struct {
	closed atomic.Bool
	key    [32]byte
	start  time.Time
	events chan string
}

func (l *nativeLab) tag(data []byte) string {
	h := hmac.New(sha256.New, l.key[:])
	h.Write(data)
	return fmt.Sprintf("%x", h.Sum(nil)[:8])
}
func (l *nativeLab) emit(format string, args ...any) {
	select {
	case l.events <- fmt.Sprintf("elapsed_us=%d ", time.Since(l.start).Microseconds()) + fmt.Sprintf(format, args...):
	default:
	}
}
func (e *Env) traceNAT(pid uint64, host string, method uint32, size int) {
	if l := e.lab; l != nil && !l.closed.Load() {
		source := "-"
		if ip, err := netip.ParseAddr(host); err == nil {
			source = l.tag([]byte(ip.Unmap().String()))
		}
		l.emit("rpc=%d source=%s player=%s bytes=%d", method, source, l.tag(binary.BigEndian.AppendUint64(nil, pid)), size)
	}
}
func (e *Env) StartNativeLab() error {
	d := e.NativeProbe
	ip, err := netip.ParseAddr(d.Address)
	if err != nil || !ip.Is4() || (!ip.IsLoopback() && !ip.IsPrivate()) || d.Port < 1024 || d.Mode == 0 || e.UseRelay || e.Eagle {
		return fmt.Errorf("invalid native lab listener")
	}
	c, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, d.Port)))
	if err != nil {
		return err
	}
	l := &nativeLab{start: time.Now(), events: make(chan string, 128)}
	rand.Read(l.key[:])
	e.lab = l
	go func() {
		defer c.Close()
		defer l.closed.Store(true)
		timer := time.NewTimer(10 * time.Minute)
		defer timer.Stop()
		for i := 0; i < 4096; i++ {
			select {
			case <-timer.C:
				return
			case event := <-l.events:
				log.Printf("[%s] native-lab %s", e.Name, event)
			}
		}
	}()
	go l.listen(c)
	return nil
}
func (l *nativeLab) listen(c *net.UDPConn) {
	buf := make([]byte, 65535)
	for {
		n, src, err := c.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		if !src.Addr().IsPrivate() && !src.Addr().IsLoopback() {
			continue
		}
		l.emit("udp source=%s socket=%s bytes=%d fingerprint=%s", l.tag([]byte(src.Addr().String())), l.tag([]byte(src.String())), n, l.tag(buf[:n]))
	}
}

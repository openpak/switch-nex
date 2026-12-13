package protocols

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestNativeLab(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	l := &nativeLab{start: time.Now(), events: make(chan string, 4)}
	go l.listen(c)
	e := &Env{lab: l}
	e.traceNAT(987654321, "127.0.0.1", 6, 0)
	if event := <-l.events; strings.Contains(event, "987654321") || !strings.Contains(event, "rpc=6 source="+l.tag([]byte("127.0.0.1"))) {
		t.Fatal(event)
	}
	s, err := net.Dial("udp4", c.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var prev string
	for range 2 {
		if _, err := s.Write([]byte("private")); err != nil {
			t.Fatal(err)
		}
		select {
		case event := <-l.events:
			_, value, _ := strings.Cut(event, "udp ")
			if !strings.Contains(value, "bytes=7") || strings.Contains(value, "private") || strings.Contains(value, "127.0.") || prev != "" && prev != value {
				t.Fatal(event)
			}
			prev = value
		case <-time.After(time.Second):
			t.Fatal("missing event")
		}
	}
	s.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := s.Read(make([]byte, 1)); err == nil {
		t.Fatal("listener replied")
	}
}

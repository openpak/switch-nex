package protocols

import (
	"bytes"
	"log"
	"strings"
	"testing"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestDataStoreTraceMetadataOnly(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	req := &rmc.RMCMessage{MethodID: 0x31, CallID: 42, Body: []byte{1, 2, 3, 4, 5, 6, 7, 8, 'A', 'B'}}
	reply := []byte{9, 10, 11, 12, 13, 14, 15, 16, 'X'}
	handler := tracedDataStore(func(*Env, *prudplite.Connection, *rmc.RMCMessage) []byte { return reply })
	if !bytes.Equal(handler(&Env{Name: "test"}, conn(0x0807060504030201), req), reply) {
		t.Fatal("trace changed reply")
	}
	const want = "[test] datastore-trace method=0x31 call=42 req=10B resp=9B\n"
	if !strings.HasSuffix(out.String(), want) {
		t.Fatalf("unexpected trace %q", out.String())
	}
}

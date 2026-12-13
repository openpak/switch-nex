package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/lb"
	"github.com/openpak/switch-nex/internal/lb/lbtest"
	"github.com/openpak/switch-nex/internal/mk8dstore"
	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/rmc"
)

func playSpec(t *testing.T) title {
	for _, spec := range titles {
		if spec.name == mk8d {
			return spec
		}
	}
	t.Fatal("missing MK8D")
	return title{}
}

func playFile(t *testing.T, data string) string {
	path := filepath.Join(t.TempDir(), "groups.json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPlayGroupConfiguration(t *testing.T) {
	spec := playSpec(t)
	svc := newService(spec, "127.0.0.1", newRecall(time.Hour, ""), newIdentity("http://localhost", "k"))
	const valid = `{"mode":"private","group":"friends","consenting_players":["0000000000000001"]}`
	for _, bad := range []string{"[]", "null", "[{}]", "[" + valid + "," + valid + "]", "[" + valid + "] {}",
		`[{"mode":"modded","group":"pack","consenting_players":["0000000000000001"]}]`,
		`[{"mode":"private","group":"pack","consenting_players":["0000000000000000"]}]`,
		`[{"mode":"private","group":"pack","consenting_players":["00000000000000aa","00000000000000AA"]}]`} {
		if svc.configurePlayGroups(spec, playFile(t, bad)) == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	svc.secure.RequireTicket = false
	if svc.configurePlayGroups(spec, playFile(t, "["+valid+"]")) == nil {
		t.Fatal("accepted ticketless configuration")
	}
}

func TestPlayGroupsOnSecureSessions(t *testing.T) {
	spec := playSpec(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token string `json:"id_token"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		pid := map[string]int{"host": 1, "guest": 2, "public": 3, "pack": 4, "other": 5}[in.Token]
		if pid == 0 {
			http.Error(w, "unknown", 401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"pid": pid, "baas_user_id": "nsa-test", "nickname": "Player"})
	}))
	defer server.Close()
	svc := newService(spec, "127.0.0.1", newRecall(time.Hour, ""), newIdentity(server.URL, "k"))
	ids := lbtest.NewIDs()
	ids.Auto = true
	core := &mk8dstore.Scores{C: &lb.Client{LB: lbtest.New(), ID: ids}, T: mk8dstore.MK8DTitle}
	svc.env.MK8D = &mk8dstore.Store{Core: core}
	path := playFile(t, `[
 {"mode":"private","group":"friends","consenting_players":["0000000000000001","0000000000000002"]},
 {"mode":"modded","group":"pack1","consenting_players":["0000000000000004"]},
 {"mode":"modded","group":"pack2","consenting_players":["0000000000000005"]}]`)
	if err := svc.configurePlayGroups(spec, path); err != nil {
		t.Fatal(err)
	}
	auth, err := listenTitle("127.0.0.1:0", testTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	defer auth.Close()
	secure, err := listenTitle("127.0.0.1:0", testTLS(t))
	if err != nil {
		t.Fatal(err)
	}
	defer secure.Close()
	svc.serve(auth, secure)
	login := func(token string) *client {
		key := titleAccessKey(t, mk8d)
		a := dial(t, auth.Addr().String(), key)
		a.handshake(nil)
		w := rmc.NewWriter()
		w.String("same-untrusted-name")
		w.Raw(authInfoHolder(token))
		resp := a.call(0x0A, 2, w.Bytes())
		if resp.IsError {
			t.Fatalf("login %s: %x", token, resp.ErrorCode)
		}
		a.readLoginExResult(resp.Body)
		a.openTicket()
		c := dial(t, secure.Addr().String(), key)
		c.pid, c.ticket, c.sessionKey = a.pid, a.ticket, a.sessionKey
		c.handshake(c.secureConnectPayload(1))
		return c
	}
	host, guest, public, pack, other := login("host"), login("guest"), login("public"), login("pack"), login("other")
	if r := host.call(ProtoMatchmakeExt, 6, sessionHolderBytes(4, 3, 77)); r.IsError || len(host.pushes) != 1 {
		t.Fatal("private create or push failed")
	}
	lookup := func(c *client, want int) uint32 {
		w := rmc.NewWriter()
		w.List(1)
		w.U64(host.pid)
		w.Bool(false)
		resp := c.call(ProtoMatchmakeExt, 0x3c, w.Bytes())
		r := rmc.NewReader(resp.Body)
		n, err := r.ListHeader()
		if resp.IsError || err != nil || int(n) != want {
			t.Fatalf("lookup got %d want %d, err=%v", n, want, err)
		}
		if n == 0 {
			return 0
		}
		r.StructHeader()
		r.U64()
		gid, _ := r.U32()
		return gid
	}
	gid := lookup(guest, 1)
	for _, outsider := range []*client{public, pack, other} {
		lookup(outsider, 0)
		if r := outsider.call(ProtoMatchmakeExt, 7, u32le(gid)); !r.IsError || r.ErrorCode != rmc.ResultSessionVoid {
			t.Fatal("direct join crossed groups")
		}
	}
	if r := guest.call(ProtoMatchmakeExt, 7, u32le(gid)); r.IsError {
		t.Fatal("same-group join failed")
	}
	for i, c := range []*client{host, public, pack, other} {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) {
			p.U32(7)
			p.U32(uint32(90000 + i))
			p.U8(0)
			p.U8(0)
			p.List(0)
			p.U64(0)
		})
		method := uint32(1)
		if c == other || c == host {
			method = 0x13
			w.QBuffer([]byte("pack"))
		} else {
			w.U64(0)
		}
		if r := c.call(0x70, method, w.Bytes()); r.IsError {
			t.Fatalf("score %d refused", i)
		}
	}
	for i, b := range []protocols.CourseBoard{core, svc.env.ForPlayer(4).ModdedCourses, svc.env.ForPlayer(5).ModdedCourses} {
		rows, total, err := b.Ranking(context.Background(), protocols.RankQuery{Category: 7, GroupIndex: 0xff, Length: 5})
		if err != nil || total != 1 || len(rows) != 1 || rows[0].Score != uint32(90001+i) {
			t.Fatalf("board %d: %+v total=%d err=%v", i, rows, total, err)
		}
	}
}

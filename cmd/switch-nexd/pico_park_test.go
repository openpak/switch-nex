package main

import (
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func picoCriteria(code string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.List(0)
		for range 4 {
			w.String("")
		}
		w.Bool(true)
		w.Bool(false)
		w.Bool(false)
		w.U32(0)
		w.U16(1)
		w.StructOf(0, func(w *rmc.Writer) { w.List(0) })
		w.Bool(false)
		w.Bool(false)
		w.U32(0)
		w.String(code)
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(0)
			w.U32(10)
		})
	})
	return w.Bytes()
}

func TestPicoParkPrivateRetryAndLastSeat(t *testing.T) {
	auth, secure, _ := start(t, "pico-park")
	key := titleAccessKey(t, "pico-park")
	host := secureSession(t, auth, secure, key, "host")
	visitor := secureSession(t, auth, secure, key, "visitor")
	other := secureSession(t, auth, secure, key, "other")
	create := func(c *client, code string) uint32 {
		t.Helper()
		resp := c.call(ProtoMatchmakeExt, 0x06, sessionHolderWithCode(2, 3, 77, code))
		_, base, err := rmc.NewReader(resp.Body).Struct()
		if resp.IsError || err != nil {
			t.Fatalf("create: %#x, %v", resp.ErrorCode, err)
		}
		gid, err := base.U32()
		if err != nil || gid == 0 {
			t.Fatalf("created gid=%d, %v", gid, err)
		}
		return gid
	}
	browse := func(c *client, criteria []byte, want uint32) {
		t.Helper()
		resp := c.call(ProtoMatchmakeExt, 0x34, criteria)
		r := rmc.NewReader(resp.Body)
		n, err := r.ListHeader()
		if resp.IsError || err != nil || n > 1 || (n == 0) != (want == 0) {
			t.Fatalf("browse for gid=%d: count=%d error=%#x %v", want, n, resp.ErrorCode, err)
		}
		if n == 0 {
			return
		}
		_, base, err := r.Struct()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := base.U32(); err != nil || got != want {
			t.Fatalf("browse got gid=%d, want %d, err=%v", got, want, err)
		}
	}
	private := picoCriteria("1234567")
	room := create(host, "1234567")
	public := create(other, "")
	browse(visitor, picoCriteria(""), public)
	browse(visitor, private[:9], 0)
	browse(visitor, picoCriteria("1234568"), 0)
	browse(visitor, private, room)
	browse(other, private, room)
	for range 2 { // a retransmitted join must still get the session key
		if resp := visitor.call(ProtoMatchmakeExt, 0x1E, u32le(room)); resp.IsError {
			t.Fatalf("join: %#x", resp.ErrorCode)
		}
	}
	browse(other, private, 0)
	if resp := other.call(ProtoMatchmakeExt, 0x1E, u32le(room)); !resp.IsError || resp.ErrorCode != rmc.ResultSessionVoid {
		t.Fatalf("last seat already taken: %+v", resp)
	}
	browse(visitor, picoCriteria(""), public)
}

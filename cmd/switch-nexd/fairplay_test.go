// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func TestFairPlayLogin(t *testing.T) {
	for _, tc := range []struct {
		reply, version string
		want           uint32
	}{
		{`{"Flag":true}`, "", 0},
		{`{"Enforce":true}`, "", rmc.ResultAppVersionOld},
		{`{"Enforce":true}`, "00150000", 0},
		{`{"Enforce":true,"Restricted":true}`, "00150000", rmc.ResultAccountDisabled},
		{"unavailable", "00150000", 0},
	} {
		remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tc.reply)) }))
		t.Setenv("FAIRPLAY_URL", remote.URL)
		t.Setenv("FAIRPLAY_INGEST_KEY", "key")
		got := loginPolicy(mk8d, "acct", "0100152000022000", tc.version, "", false)
		remote.Close()
		if got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
}

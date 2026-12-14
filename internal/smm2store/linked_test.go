package smm2store

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openpak/switch-nex/protocols"
)

func TestLinkedMakers(t *testing.T) {
	a := &API{Key: "test"}
	h := a.Handler()
	call := func(key, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/linked-makers", strings.NewReader(body))
		r.Header.Set("X-Internal-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want || (want == 200 && w.Header().Get("Cache-Control") != "private, no-store") {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
		return strings.TrimSpace(w.Body.String())
	}
	const body = `{"account_id":"a"}`
	call("", body, 401)
	call("test", body, 503)
	call("test", body+body, 400)
	call("test", `{"account_id":""}`, 400)
	a.SwitchPIDs = func(_ context.Context, id string) ([]uint64, error) {
		switch id {
		case "a":
			return []uint64{123, 0, 123, 456}, nil
		case "b":
			return nil, nil
		default:
			return nil, errors.New("private details")
		}
	}
	if got := call("test", body, 200); got != `{"makers":["`+protocols.SMM2MakerCode(123)+`","`+protocols.SMM2MakerCode(456)+`"]}` {
		t.Fatal(got)
	}
	if got := call("test", `{"account_id":"b"}`, 200); got != `{"makers":[]}` {
		t.Fatal(got)
	}
	if got := call("test", `{"account_id":"c"}`, 503); strings.Contains(got, "private") {
		t.Fatal(got)
	}
}

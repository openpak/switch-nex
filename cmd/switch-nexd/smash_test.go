package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
)

func TestSmashActivityEmitter(t *testing.T) {
	var (
		gotKey     string
		gotPayload map[string]string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/v1/activity" || r.Method != http.MethodPost {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		gotKey = r.Header.Get("X-Internal-Key")
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	emit := newSmashActivityEmitter(srv.URL, "act-secret", "https://smash.openpak.org/", srv.Client())
	emit(coredatastore.SmashSharedItem{
		OwnerAccount: "acct-uuid",
		ShareCode:    "00000ABC",
		Meta: coredatastore.MetaInfo{
			DataID:      1234,
			DataType:    coredatastore.SmashDataTypeStage,
			Name:        "Sky Temple",
			Permission:  coredatastore.Permission{Permission: coredatastore.PermPublic},
			CreatedTime: time.Date(2026, 12, 16, 20, 0, 0, 0, time.UTC),
		},
	})

	if gotKey != "act-secret" {
		t.Fatalf("X-Internal-Key = %q, want act-secret", gotKey)
	}
	if gotPayload["event_id"] != "smash:ssbu:1234" ||
		gotPayload["account_id"] != "acct-uuid" ||
		gotPayload["category"] != "smash" ||
		gotPayload["subject"] != "Stage: Sky Temple" ||
		gotPayload["link"] != "https://smash.openpak.org/item/00000ABC" {
		t.Fatalf("unexpected payload: %+v", gotPayload)
	}

	// Private or unlinked uploads do not emit activity.
	gotKey = ""
	emit(coredatastore.SmashSharedItem{
		OwnerAccount: "acct-uuid",
		Meta: coredatastore.MetaInfo{
			DataID:     999,
			Permission: coredatastore.Permission{Permission: coredatastore.PermPrivate},
		},
	})
	if gotKey != "" {
		t.Fatal("private item should not emit activity")
	}
}

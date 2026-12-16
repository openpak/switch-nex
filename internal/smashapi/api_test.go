package smashapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
)

type fakeReader struct {
	items []coredatastore.SmashSharedItem
	body  map[string][]byte
	lastQ coredatastore.SmashPublicQuery
}

func (f *fakeReader) PublicSmashList(_ context.Context, q coredatastore.SmashPublicQuery) ([]coredatastore.SmashSharedItem, int, error) {
	f.lastQ = q
	var out []coredatastore.SmashSharedItem
	for _, it := range f.items {
		if q.DataType >= 0 && int(it.Meta.DataType) != q.DataType {
			continue
		}
		if q.OwnerPID != 0 && it.Meta.OwnerID != q.OwnerPID {
			continue
		}
		out = append(out, it)
	}
	return out, len(out), nil
}

func (f *fakeReader) PublicSmashByCode(_ context.Context, code string) (coredatastore.SmashSharedItem, bool, error) {
	for _, it := range f.items {
		if it.ShareCode == code {
			return it, true, nil
		}
	}
	return coredatastore.SmashSharedItem{}, false, nil
}

func (f *fakeReader) PublicSmashBody(_ context.Context, code string) (coredatastore.SmashSharedItem, io.ReadCloser, error) {
	it, ok, _ := f.PublicSmashByCode(context.Background(), code)
	if !ok {
		return coredatastore.SmashSharedItem{}, nil, coredatastore.ErrNoBody
	}
	b, has := f.body[code]
	if !has {
		return it, nil, coredatastore.ErrNoBody
	}
	return it, io.NopCloser(bytes.NewReader(b)), nil
}

func TestSmashAPIAuthAndEndpoints(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	st := &fakeReader{
		items: []coredatastore.SmashSharedItem{
			{
				Meta: coredatastore.MetaInfo{
					DataID:      42,
					OwnerID:     1001,
					Size:        5,
					Name:        "Final Destination",
					DataType:    coredatastore.SmashDataTypeReplay,
					CreatedTime: now,
					UpdatedTime: now,
					Tags:        []string{"lang:en"},
				},
				ShareCode: "00000018",
				Share: coredatastore.SmashShareMeta{
					PosterNickname: "Alice",
					Fighters:       []uint8{6, 63},
					Attributes:     map[string]any{"country": "US"},
				},
				Likes:   7,
				HasBody: true,
			},
		},
		body: map[string][]byte{"00000018": []byte("hello")},
	}
	api := &API{Store: st, Key: "secret-key"}
	h := api.Handler()

	// Unauthenticated /healthz succeeds; /v1/items fails with 401.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("/healthz status = %d", w.Code)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/items", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("missing key status = %d, want 401", w.Code)
	}
	// Empty Key refuses every request.
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/items", nil)
	req.Header.Set("X-Internal-Key", "")
	(&API{Store: st, Key: ""}).Handler().ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("empty configured key status = %d, want 401", w.Code)
	}

	authed := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("X-Internal-Key", "secret-key")
		h.ServeHTTP(rec, r)
		return rec
	}

	// List filtered by type=replay & sort=hot.
	w = authed("/v1/items?type=replay&sort=hot&limit=25&offset=5")
	if w.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", w.Code, w.Body.String())
	}
	if st.lastQ.DataType != int(coredatastore.SmashDataTypeReplay) || st.lastQ.Sort != "hot" || st.lastQ.Limit != 25 || st.lastQ.Offset != 5 {
		t.Fatalf("unexpected query: %+v", st.lastQ)
	}
	var listResp struct {
		Total int    `json:"total"`
		Items []Item `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].ID != "00000018" || listResp.Items[0].Category != "replay" || listResp.Items[0].Likes != 7 {
		t.Fatalf("unexpected list response: %+v", listResp)
	}

	// Single item + 404.
	w = authed("/v1/items/00000018")
	if w.Code != http.StatusOK {
		t.Fatalf("getItem status = %d", w.Code)
	}
	if got := authed("/v1/items/ZZZZZZZZ"); got.Code != http.StatusNotFound {
		t.Fatalf("missing item status = %d, want 404", got.Code)
	}

	// Body download + headers.
	w = authed("/v1/items/00000018/body")
	if w.Code != http.StatusOK || w.Body.String() != "hello" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("body response: code=%d headers=%v body=%q", w.Code, w.Header(), w.Body.String())
	}

	// Bad parameters return 400.
	for _, badPath := range []string{"/v1/items?type=bad", "/v1/items?sort=bad", "/v1/items?limit=abc", "/v1/items?offset=-1", "/v1/items?updated_since=nope", "/v1/items?owner=abc"} {
		if got := authed(badPath); got.Code != http.StatusBadRequest {
			t.Fatalf("%s -> %d, want 400", badPath, got.Code)
		}
	}
}

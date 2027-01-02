package smm2store

import (
	"crypto/hmac"
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/openpak/switch-nex/protocols"
)

// Course World truncates thumbnail URLs at 255 bytes. Sign a compact path
// and fetch the corresponding object internally with the full S3 signature.
func (b *Blobs) previewSignature(path string) string {
	return base64.RawURLEncoding.EncodeToString(hmacSHA([]byte(b.cfg.Secret), "smm2-preview-v1\n"+path))
}

func (a *API) preview(w http.ResponseWriter, r *http.Request) {
	b := a.Blobs
	expiry, err := strconv.ParseInt(r.PathValue("expires"), 10, 64)
	sig := r.PathValue("signature")
	path := strings.TrimSuffix(r.URL.Path, "/"+sig)
	if err != nil || expiry <= b.now().Unix() || !hmac.Equal([]byte(sig), []byte(b.previewSignature(path))) {
		http.Error(w, "invalid or expired preview", http.StatusForbidden)
		return
	}
	id, idErr := strconv.ParseUint(r.PathValue("course"), 10, 64)
	kind, kindErr := strconv.ParseUint(r.PathValue("kind"), 10, 8)
	if idErr != nil || id == 0 || kindErr != nil || (kind != protocols.SMM2RelOneScreen && kind != protocols.SMM2RelEntire) {
		http.NotFound(w, r)
		return
	}
	key := protocols.SMM2RelationKey(id, uint8(kind))
	a.servePreviewBlob(w, r, key, "image/jpeg")
}

func (a *API) previewComment(w http.ResponseWriter, r *http.Request) {
	b := a.Blobs
	expiry, err := strconv.ParseInt(r.PathValue("expires"), 10, 64)
	sig := r.PathValue("signature")
	path := strings.TrimSuffix(r.URL.Path, "/"+sig)
	if err != nil || expiry <= b.now().Unix() || !hmac.Equal([]byte(sig), []byte(b.previewSignature(path))) {
		http.Error(w, "invalid or expired preview", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !protocols.SMM2ValidCommentID(id) {
		http.NotFound(w, r)
		return
	}
	a.servePreviewBlob(w, r, protocols.SMM2CommentPictureKey(id), "")
}

func (a *API) previewWorld(w http.ResponseWriter, r *http.Request) {
	b := a.Blobs
	expiry, err := strconv.ParseInt(r.PathValue("expires"), 10, 64)
	sig := r.PathValue("signature")
	path := strings.TrimSuffix(r.URL.Path, "/"+sig)
	if err != nil || expiry <= b.now().Unix() || !hmac.Equal([]byte(sig), []byte(b.previewSignature(path))) {
		http.Error(w, "invalid or expired preview", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !protocols.SMM2ValidWorldThumbnailID(id) {
		http.NotFound(w, r)
		return
	}
	a.servePreviewBlob(w, r, protocols.SMM2WorldThumbnailKey(id), "image/jpeg")
}

func (a *API) previewEvent(w http.ResponseWriter, r *http.Request) {
	b := a.Blobs
	expiry, err := strconv.ParseInt(r.PathValue("expires"), 10, 64)
	sig := r.PathValue("signature")
	path := strings.TrimSuffix(r.URL.Path, "/"+sig)
	if err != nil || expiry <= b.now().Unix() || !hmac.Equal([]byte(sig), []byte(b.previewSignature(path))) {
		http.Error(w, "invalid or expired preview", http.StatusForbidden)
		return
	}
	id, idErr := strconv.ParseUint(r.PathValue("course"), 10, 64)
	file := r.PathValue("file")
	if idErr != nil || id == 0 || (file != "thumb_1.jpg" && file != "thumb_2.jpg") {
		http.NotFound(w, r)
		return
	}
	a.servePreviewBlob(w, r, "event/"+strconv.FormatUint(id, 10)+"/"+file, "image/jpeg")
}

func (a *API) servePreviewBlob(w http.ResponseWriter, r *http.Request, key, forcedContentType string) {
	b := a.Blobs
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, b.internalGet(key), nil)
	if err != nil {
		http.Error(w, "preview unavailable", 502)
		return
	}
	resp, err := b.http.Do(req)
	if err != nil {
		http.Error(w, "preview unavailable", 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.ContentLength <= 0 || resp.ContentLength > 2<<20 {
		http.NotFound(w, r)
		return
	}
	ct := forcedContentType
	if ct == "" {
		ct = resp.Header.Get("Content-Type")
	}
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	io.CopyN(w, resp.Body, resp.ContentLength)
}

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
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	io.CopyN(w, resp.Body, resp.ContentLength)
}

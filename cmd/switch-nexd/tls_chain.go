package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func appendMatchingCA(cert *tls.Certificate, leaf *x509.Certificate, pemData []byte, source string) bool {
	for len(pemData) > 0 {
		var block *pem.Block
		block, pemData = pem.Decode(pemData)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		ca, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			continue
		}
		if bytes.Equal(ca.RawSubject, leaf.RawIssuer) && leaf.CheckSignatureFrom(ca) == nil {
			cert.Certificate = append(cert.Certificate, ca.Raw)
			log.Printf("tls: appended issuer CA %q from %s (chain len=%d)", ca.Subject.CommonName, source, len(cert.Certificate))
			return true
		}
	}
	return false
}

// loadTLSCertWithCA loads the server TLS certificate/key pair and, when the
// leaf PEM omits its issuer CA, appends the matching OpenPak Network CA
// certificate from disk (NEX_TLS_CA_FILE, sibling ca.pem, /data/ca/ca.pem) or
// from nx-baas's internal API (GET <nxInternalURL>/internal/switch/ca) so
// Switch recomp clients performing SPKI issuer-chain pinning against
// /api/recomp/v1/tls-pins receive the full [leaf, CA] chain.
func loadTLSCertWithCA(certFile, keyFile, nxInternalURL, nxInternalKey string) (tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return cert, err
	}
	if len(cert.Certificate) != 1 {
		return cert, nil
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return cert, nil
	}
	candidates := []string{
		strings.TrimSpace(os.Getenv("NEX_TLS_CA_FILE")),
		filepath.Join(filepath.Dir(certFile), "ca.pem"),
		"/data/ca/ca.pem",
	}
	for _, p := range candidates {
		if p == "" {
			continue
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if appendMatchingCA(&cert, leaf, raw, p) {
			return cert, nil
		}
	}
	baseURL := strings.TrimRight(strings.TrimSpace(nxInternalURL), "/")
	if baseURL != "" {
		req, err := http.NewRequest(http.MethodGet, baseURL+"/internal/switch/ca", nil)
		if err == nil {
			if k := strings.TrimSpace(nxInternalKey); k != "" {
				req.Header.Set("X-Internal-Key", k)
			}
			cl := &http.Client{Timeout: 3 * time.Second}
			resp, err := cl.Do(req)
			if err == nil {
				raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK && appendMatchingCA(&cert, leaf, raw, baseURL+"/internal/switch/ca") {
					return cert, nil
				}
			}
		}
	}
	return cert, nil
}

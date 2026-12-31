package main

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// loadTLSCertWithCA loads the server TLS certificate/key pair and, when the
// leaf PEM omits its issuer CA, appends the matching OpenPak Network CA
// certificate so Switch recomp clients performing SPKI issuer-chain pinning
// against /api/recomp/v1/tls-pins receive the full chain ([leaf, CA]).
func loadTLSCertWithCA(certFile, keyFile string) (tls.Certificate, error) {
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
		for len(raw) > 0 {
			var block *pem.Block
			block, raw = pem.Decode(raw)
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
				log.Printf("tls: appended issuer CA %q from %s (chain len=%d)", ca.Subject.CommonName, p, len(cert.Certificate))
				return cert, nil
			}
		}
	}
	return cert, nil
}

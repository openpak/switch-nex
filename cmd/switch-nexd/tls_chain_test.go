package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func makeTestLeafAndCA(t *testing.T) (leafPEM, leafKeyPEM, caPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "OpenPak Test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "*.s.n.srv.nintendo.net"},
		DNSNames:     []string{"*.s.n.srv.nintendo.net"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKeyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

func TestLoadTLSCertWithCAAppendsIssuer(t *testing.T) {
	dir := t.TempDir()
	leafPEM, leafKeyPEM, caPEM := makeTestLeafAndCA(t)

	certPath := filepath.Join(dir, "nex.pem")
	keyPath := filepath.Join(dir, "nex.key")
	if err := os.WriteFile(certPath, leafPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, leafKeyPEM, 0600); err != nil {
		t.Fatal(err)
	}

	// 1. Fetch CA from nx-baas internal endpoint when ca.pem is not mounted on disk.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/switch/ca" || r.Header.Get("X-Internal-Key") != "secret-key" {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(caPEM)
	}))
	defer srv.Close()

	got, err := loadTLSCertWithCA(certPath, keyPath, srv.URL, "secret-key")
	if err != nil {
		t.Fatalf("loadTLSCertWithCA (internal HTTP): %v", err)
	}
	if len(got.Certificate) != 2 {
		t.Fatalf("HTTP chain len = %d, want 2", len(got.Certificate))
	}

	// 2. Sibling ca.pem on disk also works without HTTP.
	if err := os.WriteFile(filepath.Join(dir, "ca.pem"), caPEM, 0600); err != nil {
		t.Fatal(err)
	}
	got, err = loadTLSCertWithCA(certPath, keyPath, "", "")
	if err != nil {
		t.Fatalf("loadTLSCertWithCA (disk): %v", err)
	}
	if len(got.Certificate) != 2 {
		t.Fatalf("disk chain len = %d, want 2", len(got.Certificate))
	}
}

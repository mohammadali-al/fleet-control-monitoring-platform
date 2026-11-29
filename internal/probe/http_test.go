package probe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHTTPProbeSkipsTLSVerify(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	res := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL}, 2*time.Second)
	if !res.OK || res.Status != 200 || res.Error != "" {
		t.Fatalf("self-signed https probe = %+v, want OK status 200", res)
	}
	if res.Latency <= 0 {
		t.Errorf("latency = %v, want > 0", res.Latency)
	}
	if res.TLS == nil {
		t.Fatal("expected TLS info to be captured")
	}
	if !strings.HasPrefix(res.TLS.Version, "TLS 1.") || res.TLS.Cipher == "" {
		t.Errorf("unexpected TLS session details = %+v", res.TLS)
	}
	if res.TLS.Subject == "" || res.TLS.Issuer == "" || res.TLS.NotAfter.IsZero() {
		t.Errorf("missing certificate details = %+v", res.TLS)
	}
}

func TestHTTPProbeExpiredCert(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "expired.test"},
		NotBefore:    time.Now().Add(-48 * time.Hour),
		NotAfter:     time.Now().Add(-1 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"expired.test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  key,
		}},
	}
	srv.StartTLS()
	defer srv.Close()

	res := NewHTTP().Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL}, 2*time.Second)
	if !res.OK || res.Status != 200 || res.Error != "" {
		t.Fatalf("expired cert probe = %+v, want OK status 200", res)
	}
	if res.TLS == nil || !res.TLS.NotAfter.Before(time.Now()) || res.TLS.Subject != "CN=expired.test" {
		t.Errorf("TLS info = %+v, want expired CN=expired.test", res.TLS)
	}
}

func TestHTTPProbePreservesAndClonesTLSConfig(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	callerCfg := &tls.Config{MinVersion: tls.VersionTLS13}
	p := &HTTP{TLSConfig: callerCfg}

	res := p.Probe(context.Background(), Target{Type: TypeHTTP, Address: srv.URL}, 2*time.Second)
	if !res.OK || res.Status != 200 {
		t.Fatalf("probe with caller TLSConfig = %+v", res)
	}
	if res.TLS == nil || res.TLS.Version != "TLS 1.3" {
		t.Errorf("TLS version = %+v, want TLS 1.3", res.TLS)
	}
	if callerCfg.InsecureSkipVerify {
		t.Errorf("caller TLSConfig.InsecureSkipVerify was mutated")
	}
}

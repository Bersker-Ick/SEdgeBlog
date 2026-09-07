package runner

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMutualTLSBindsCertificateToInstance(t *testing.T) {
	c, _, _ := setup(t)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "runner-test-ca"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	clientKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	certTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "site-a"}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, certTemplate, ca, &clientKey.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := x509.ParseCertificate(der)
	digest := sha256.Sum256(parsed.RawSubjectPublicKeyInfo)
	c.cfg.RequireClientCertificate = true
	c.cfg.ClientCertificateSPKI = map[string]string{"site-a": hex.EncodeToString(digest[:]), "site-b": strings.Repeat("0", 64)}
	server := httptest.NewUnstartedServer(c.Handler())
	server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool}
	server.StartTLS()
	defer server.Close()
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.Certificates = []tls.Certificate{{Certificate: [][]byte{der, caDER}, PrivateKey: clientKey}}
	client := &http.Client{Transport: transport}
	defer transport.CloseIdleConnections()
	for _, row := range []struct {
		instance, token string
		status          int
	}{{"site-a", strings.Repeat("x", 32), 200}, {"site-b", strings.Repeat("y", 32), 403}, {"site-a", "incorrect", 401}} {
		req, _ := http.NewRequest("GET", server.URL+"/v2/health", nil)
		req.Header.Set("X-Sedge-Instance", row.instance)
		req.Header.Set("Authorization", "Bearer "+row.token)
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, response.Body)
		response.Body.Close()
		if response.StatusCode != row.status {
			t.Fatalf("%s got %d want %d", row.instance, response.StatusCode, row.status)
		}
	}
	req, _ := http.NewRequest("GET", server.URL+"/v2/health", nil)
	req.Header.Set("X-Sedge-Instance", "site-a")
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("x", 32))
	if response, err := server.Client().Do(req); err == nil {
		response.Body.Close()
		t.Fatal("mTLS accepted no client certificate")
	}
}

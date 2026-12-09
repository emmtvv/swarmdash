package pki

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func derivedServer(t *testing.T, secret string) *httptest.Server {
	t.Helper()
	cfg, err := DerivedAgentServerConfig(secret)
	if err != nil {
		t.Fatalf("DerivedAgentServerConfig: %v", err)
	}
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	ts.TLS = cfg
	ts.StartTLS()
	t.Cleanup(ts.Close)
	return ts
}

func get(t *testing.T, url string, cfg *tls.Config) error {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Fatalf("body = %q, want ok", body)
	}
	return nil
}

func TestDerivedTLSMatchingSecret(t *testing.T) {
	ts := derivedServer(t, "s3cret")
	cfg, err := DerivedAdminClientConfig("s3cret")
	if err != nil {
		t.Fatalf("DerivedAdminClientConfig: %v", err)
	}
	if err := get(t, ts.URL, cfg); err != nil {
		t.Fatalf("handshake with matching secret failed: %v", err)
	}
	// A second request may resume the session; the pin must still hold.
	if err := get(t, ts.URL, cfg); err != nil {
		t.Fatalf("second request failed: %v", err)
	}
}

func TestDerivedTLSWrongSecret(t *testing.T) {
	ts := derivedServer(t, "s3cret")
	cfg, err := DerivedAdminClientConfig("other")
	if err != nil {
		t.Fatalf("DerivedAdminClientConfig: %v", err)
	}
	if err := get(t, ts.URL, cfg); err == nil {
		t.Fatal("handshake with a different cluster secret succeeded")
	}
}

func TestDerivedTLSNoClientCert(t *testing.T) {
	ts := derivedServer(t, "s3cret")
	cfg := &tls.Config{InsecureSkipVerify: true} //nolint:gosec // test: no client cert
	if err := get(t, ts.URL, cfg); err == nil {
		t.Fatal("handshake without a client certificate succeeded")
	}
}

func TestDerivedTLSEmptySecret(t *testing.T) {
	if _, err := DerivedAgentServerConfig(""); err == nil {
		t.Fatal("DerivedAgentServerConfig(\"\") succeeded")
	}
	if _, err := DerivedAdminClientConfig(""); err == nil {
		t.Fatal("DerivedAdminClientConfig(\"\") succeeded")
	}
}

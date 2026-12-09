package pki

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"time"
)

// Zero-config TLS between admin and agent, the default when no
// `swarmdash tls init` certificates are configured.
//
// Both sides derive the same two Ed25519 keypairs from the cluster secret
// they already share (one for the agent's server identity, one for admin's
// client identity), each serves a throwaway self-signed certificate
// carrying its key, and each pins the other side's public key instead of
// verifying a chain. The result is an encrypted, mutually authenticated
// channel - the cluster secret never crosses the wire, and someone who
// doesn't know it can neither read the traffic, impersonate an agent, nor
// complete a handshake with one - with nothing to generate or distribute.
//
// It does not change who holds the credential: every agent still has the
// cluster secret. CA mode (`swarmdash tls init`) is the step up from here,
// where agents hold only a server certificate and the CA cert, never
// anything that lets them command another agent - see docs/hardening.md.

const (
	derivedAgentInfo = "swarmdash agent tls v1: agent server key"
	derivedAdminInfo = "swarmdash agent tls v1: admin client key"
)

func derivedKey(clusterSecret, info string) (ed25519.PrivateKey, error) {
	if clusterSecret == "" {
		return nil, errors.New("cluster secret is empty")
	}
	seed, err := hkdf.Key(sha256.New, []byte(clusterSecret), nil, info, ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

// selfSigned wraps key in a short-lived-process, self-signed certificate.
// Nothing verifies its chain, validity window or names (the peer pins the
// public key), so it only has to be well-formed.
func selfSigned(key ed25519.PrivateKey, cn string, usage x509.ExtKeyUsage) (tls.Certificate, error) {
	template := &x509.Certificate{
		SerialNumber: newSerial(),
		Subject:      pkix.Name{CommonName: cn},
		DNSNames:     []string{cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{usage},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// pinPeer returns a VerifyConnection callback accepting only a peer whose
// leaf certificate carries want. VerifyConnection (unlike
// VerifyPeerCertificate) also runs on resumed sessions.
func pinPeer(want ed25519.PublicKey, role string) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return fmt.Errorf("%s presented no certificate", role)
		}
		got, ok := cs.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
		if !ok || !bytes.Equal(got, want) {
			return fmt.Errorf("%s certificate does not match the cluster secret (is SWARMDASH_CLUSTER_SECRET the same on admin and every agent?)", role)
		}
		return nil
	}
}

// DerivedAgentServerConfig is the agent's listener config in zero-config
// TLS mode: it presents the derived agent key and requires a client
// certificate carrying the derived admin key.
func DerivedAgentServerConfig(clusterSecret string) (*tls.Config, error) {
	agentKey, err := derivedKey(clusterSecret, derivedAgentInfo)
	if err != nil {
		return nil, err
	}
	adminKey, err := derivedKey(clusterSecret, derivedAdminInfo)
	if err != nil {
		return nil, err
	}
	cert, err := selfSigned(agentKey, AgentServerName, x509.ExtKeyUsageServerAuth)
	if err != nil {
		return nil, fmt.Errorf("create agent certificate: %w", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		// The chain isn't verified (it's self-signed by design);
		// VerifyConnection pins the key instead.
		ClientAuth:       tls.RequireAnyClientCert,
		VerifyConnection: pinPeer(adminKey.Public().(ed25519.PublicKey), "admin"),
		MinVersion:       tls.VersionTLS13,
	}, nil
}

// DerivedAdminClientConfig is admin's dialer config in zero-config TLS
// mode: it presents the derived admin key and accepts only an agent
// presenting the derived agent key.
func DerivedAdminClientConfig(clusterSecret string) (*tls.Config, error) {
	agentKey, err := derivedKey(clusterSecret, derivedAgentInfo)
	if err != nil {
		return nil, err
	}
	adminKey, err := derivedKey(clusterSecret, derivedAdminInfo)
	if err != nil {
		return nil, err
	}
	cert, err := selfSigned(adminKey, "swarmdash-admin", x509.ExtKeyUsageClientAuth)
	if err != nil {
		return nil, fmt.Errorf("create admin certificate: %w", err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{cert},
		// Chain/hostname verification is replaced by VerifyConnection's
		// key pin: agents are dialed by IP and their certs are
		// self-signed, so there is no chain to verify. Not an insecure
		// skip - a peer without the derived key is rejected.
		InsecureSkipVerify: true, //nolint:gosec // see above: key pinned in VerifyConnection
		VerifyConnection:   pinPeer(agentKey.Public().(ed25519.PublicKey), "agent"),
		ServerName:         AgentServerName,
		MinVersion:         tls.VersionTLS13,
	}, nil
}

package security

import (
	"context"
	"crypto/tls"
	"time"
)

// EnrollmentToken represents a short-lived single-use onboarding secret.
type EnrollmentToken struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	Used      bool      `json:"used"`
}

// NodeIdentity encapsulates a node's mTLS certificate bundle and pinned fingerprint.
type NodeIdentity struct {
	NodeID          string
	CertPEM         []byte
	KeyPEM          []byte
	CACertPEM       []byte
	CertFingerprint string // Lowercase SHA-256 hex of leaf certificate DER
}

// HubCA manages antportd's built-in lightweight Root CA and node enrollment tokens.
type HubCA interface {
	// EnsureRootCA loads an existing Root CA from dataDir or generates a new one.
	EnsureRootCA(ctx context.Context) error
	// CreateToken issues a single-use enrollment token valid for ttl.
	CreateToken(ctx context.Context, ttl time.Duration) (EnrollmentToken, error)
	// EnrollNode validates the token and signs the node's CSR, returning leaf + CA PEM.
	EnrollNode(ctx context.Context, token, nodeID string, csrPEM []byte) (certPEM, caPEM []byte, err error)
	// ServerTLSConfig returns a strict mTLS tls.Config for antportd's gRPC ControlService.
	ServerTLSConfig() (*tls.Config, error)
	// CACertPEM returns the Root CA public PEM for distribution.
	CACertPEM() []byte
}

// AgentIdentityProvider manages ant-agent's local private key, CSR generation, and mTLS configs.
type AgentIdentityProvider interface {
	// LoadOrCreateCSR loads an existing enrolled NodeIdentity, or creates a keypair + CSR for onboarding.
	LoadOrCreateCSR(nodeID, name string) (existing *NodeIdentity, csrPEM []byte, err error)
	// SaveEnrolledCert persists the hub-signed certificate and Root CA.
	SaveEnrolledCert(nodeID string, certPEM, caPEM []byte) (*NodeIdentity, error)
	// HubClientTLSConfig builds the mTLS config used to dial antportd.
	HubClientTLSConfig() (*tls.Config, error)
	// PeerServerTLSConfig builds the mTLS config used by ant-agent's A2A QUIC listener.
	PeerServerTLSConfig(verifyPeer func(fingerprint string) error) (*tls.Config, error)
	// PeerClientTLSConfig builds the mTLS config pinning an expected peer fingerprint.
	PeerClientTLSConfig(expectedFingerprint string) (*tls.Config, error)
}

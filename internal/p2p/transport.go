package p2p

import (
	"context"
	"time"

	"antport/pkg/protocol"
)

// PeerEndpoint describes a remote ant-agent reachable over the LAN for A2A QUIC transport.
type PeerEndpoint struct {
	NodeID          string
	Addrs           []string // Candidate LAN ip:port addresses sorted by preference
	CertFingerprint string   // Expected SHA-256 fingerprint of remote leaf certificate
}

// RouteAuth authorizes a specific incoming or outgoing A2A route session.
type RouteAuth struct {
	RouteID         uint32
	Epoch           uint16
	PeerNodeID      string
	PeerFingerprint string
	SessionToken    []byte
}

// FrameHandler receives incoming decoded frames from a peer ant-agent.
type FrameHandler func(ctx context.Context, peerNodeID string, hdr protocol.Header, payload []byte)

// PeerSession represents an active direct QUIC session to a specific remote ant-agent.
type PeerSession interface {
	PeerNodeID() string
	RemoteAddr() string
	RTT() time.Duration
	// SendReliable transmits ordered frames (keystrokes, mouse clicks, wheel, RELEASE_ALL).
	SendReliable(ctx context.Context, hdr protocol.Header, payload []byte) error
	// SendDatagram transmits low-latency unordered frames (mouse relative motion, audio frames).
	SendDatagram(hdr protocol.Header, payload []byte) error
	Close() error
}

// Transport manages ant-agent's Agent-to-Agent direct QUIC listener, connection pool,
// Happy-Eyeballs multi-NIC dialing, and route-level authorization.
type Transport interface {
	// Start opens the local QUIC UDP listener and starts accepting authorized peer connections.
	Start(ctx context.Context, listenAddr string, onFrame FrameHandler) error
	// AdvertisedAddrs returns ranked LAN candidate ip:port addresses for hub registration.
	AdvertisedAddrs() []string
	// AuthorizeIncoming registers or updates an accepted inbound route (called on Sink START/HANDOVER).
	AuthorizeIncoming(auth RouteAuth) error
	// RegisterOutboundKey installs the per-route AEAD key for encrypted UDP datagrams (called on Source START).
	RegisterOutboundKey(routeID uint32, epoch uint16, sessionToken []byte) error
	// RevokeIncoming stops accepting frames for routeID (called on Sink STOP).
	RevokeIncoming(routeID uint32)
	// DialOrReuse returns a pooled mTLS-verified QUIC session using parallel LAN address probing.
	DialOrReuse(ctx context.Context, peer PeerEndpoint) (PeerSession, error)
	// Close shuts down the listener and all active peer sessions.
	Close() error
}

package p2p

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"antport/internal/security"
	"antport/pkg/protocol"
)

const (
	maxDatagramSize = 1500
	probeStagger    = 50 * time.Millisecond
)

var (
	ErrUnauthorizedRoute = errors.New("p2p: unauthorized route or stale epoch")
	ErrNoCandidateAddrs  = errors.New("p2p: no reachable peer candidate addresses")
	ErrSessionClosed     = errors.New("p2p: peer session closed")
)

type a2aTransport struct {
	nodeID   string
	identity security.AgentIdentityProvider
	logger   *slog.Logger

	mu       sync.RWMutex
	listener net.Listener
	udpConn  *net.UDPConn
	bindIP   net.IP
	port     int
	onFrame  FrameHandler

	authRoutes map[uint32]RouteAuth
	sessions   map[string]*a2aSession
	// udpByRoute maps RouteID -> active AEAD cipher for zero-HOL datagram encryption/decryption.
	udpByRoute map[uint32]routeCipher
	closed     atomic.Bool
	wg         sync.WaitGroup
}

type routeCipher struct {
	aead            cipher.AEAD
	peerFingerprint string
	epoch           uint16
	peerNodeID      string
	peerUDPAddr     *net.UDPAddr
}

// NewTransport constructs an Agent-to-Agent direct mTLS TCP + AES-GCM UDP transport.
// Reliable ordered frames (keys, buttons, wheel, RELEASE_ALL) travel over TCP_NODELAY mTLS 1.3;
// low-latency unordered frames (relative mouse motion, audio) travel over AES-256-GCM UDP datagrams.
func NewTransport(nodeID string, identity security.AgentIdentityProvider, logger *slog.Logger) Transport {
	if logger == nil {
		logger = slog.Default()
	}
	return &a2aTransport{
		nodeID:     nodeID,
		identity:   identity,
		logger:     logger,
		authRoutes: make(map[uint32]RouteAuth),
		sessions:   make(map[string]*a2aSession),
		udpByRoute: make(map[uint32]routeCipher),
	}
}

func (t *a2aTransport) Start(ctx context.Context, listenAddr string, onFrame FrameHandler) error {
	tlsCfg, err := t.identity.PeerServerTLSConfig(func(fp string) error {
		// Route-level pinning is enforced on HELLO_AUTH and every incoming frame;
		// at TLS layer we already verify the Hub Root CA chain.
		return nil
	})
	if err != nil {
		return err
	}

	ln, err := tls.Listen("tcp", listenAddr, tlsCfg)
	if err != nil {
		return fmt.Errorf("p2p listen tcp %s: %w", listenAddr, err)
	}
	tcpAddr := ln.Addr().(*net.TCPAddr)

	udpAddr := &net.UDPAddr{IP: tcpAddr.IP, Port: tcpAddr.Port}
	udpConn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("p2p listen udp %s: %w", udpAddr.String(), err)
	}

	t.mu.Lock()
	t.listener = ln
	t.udpConn = udpConn
	t.bindIP = tcpAddr.IP
	t.port = tcpAddr.Port
	t.onFrame = onFrame
	t.mu.Unlock()

	t.wg.Add(2)
	go t.acceptLoop(ctx, ln)
	go t.udpReadLoop(ctx, udpConn)

	go func() {
		<-ctx.Done()
		_ = t.Close()
	}()
	return nil
}

func (t *a2aTransport) AdvertisedAddrs() []string {
	t.mu.RLock()
	bindIP := t.bindIP
	port := t.port
	t.mu.RUnlock()
	if port <= 0 {
		return nil
	}
	if bindIP != nil && bindIP.IsLoopback() {
		return []string{net.JoinHostPort(bindIP.String(), strconv.Itoa(port))}
	}
	type candidate struct {
		ip    string
		score int
	}
	var cands []candidate
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			name := strings.ToLower(iface.Name)
			score := 10
			switch {
			case strings.Contains(name, "vethernet") || strings.Contains(name, "wsl") || strings.Contains(name, "hyper-v") ||
				strings.Contains(name, "vmware") || strings.Contains(name, "virtualbox") ||
				strings.Contains(name, "docker") || strings.Contains(name, "br-") || strings.Contains(name, "veth") ||
				strings.Contains(name, "tailscale") || strings.Contains(name, "tun") || strings.Contains(name, "tap") ||
				strings.Contains(name, "wg") || strings.Contains(name, "utun") || strings.Contains(name, "zerotier"):
				score = 50
			case strings.Contains(name, "eth") || strings.Contains(name, "en") || strings.Contains(name, "ethernet"):
				score = 1
			case strings.Contains(name, "wlan") || strings.Contains(name, "wi-fi") || strings.Contains(name, "wifi"):
				score = 2
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				ipNet, ok := addr.(*net.IPNet)
				if !ok || ipNet.IP == nil {
					continue
				}
				ip4 := ipNet.IP.To4()
				if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
					continue
				}
				ipScore := score
				// Deprioritize RFC6598 CGNAT / Tailscale 100.64.0.0/10 below LAN RFC1918.
				if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 && ipScore < 40 {
					ipScore = 40
				}
				cands = append(cands, candidate{ip: ip4.String(), score: ipScore})
			}
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score < cands[j].score
		}
		return cands[i].ip < cands[j].ip
	})
	out := make([]string, 0, len(cands)+1)
	for _, c := range cands {
		out = append(out, net.JoinHostPort(c.ip, strconv.Itoa(port)))
	}
	if len(out) == 0 {
		out = append(out, net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	}
	return out
}

func (t *a2aTransport) AuthorizeIncoming(auth RouteAuth) error {
	aead, err := newRouteAEAD(auth.SessionToken)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.authRoutes[auth.RouteID] = auth
	rc := t.udpByRoute[auth.RouteID]
	rc.aead = aead
	rc.epoch = auth.Epoch
	rc.peerFingerprint = strings.ToLower(auth.PeerFingerprint)
	rc.peerNodeID = auth.PeerNodeID
	t.udpByRoute[auth.RouteID] = rc
	return nil
}

func (t *a2aTransport) RevokeIncoming(routeID uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.authRoutes, routeID)
	delete(t.udpByRoute, routeID)
}

func (t *a2aTransport) RegisterOutboundKey(routeID uint32, epoch uint16, sessionToken []byte) error {
	aead, err := newRouteAEAD(sessionToken)
	if err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	rc := t.udpByRoute[routeID]
	rc.aead = aead
	rc.epoch = epoch
	t.udpByRoute[routeID] = rc
	return nil
}

func (t *a2aTransport) DialOrReuse(ctx context.Context, peer PeerEndpoint) (PeerSession, error) {
	t.mu.RLock()
	if existing, ok := t.sessions[peer.NodeID]; ok && !existing.closed.Load() {
		t.mu.RUnlock()
		return existing, nil
	}
	t.mu.RUnlock()

	if len(peer.Addrs) == 0 {
		return nil, ErrNoCandidateAddrs
	}
	tlsCfg, err := t.identity.PeerClientTLSConfig(peer.CertFingerprint)
	if err != nil {
		return nil, err
	}

	type dialResult struct {
		conn *tls.Conn
		addr string
		rtt  time.Duration
		err  error
	}
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	ch := make(chan dialResult, len(peer.Addrs))
	for idx, addr := range peer.Addrs {
		go func(delay time.Duration, target string) {
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-dialCtx.Done():
					timer.Stop()
					return
				}
			}
			start := time.Now()
			d := &net.Dialer{Timeout: 2 * time.Second}
			rawConn, err := d.DialContext(dialCtx, "tcp", target)
			if err != nil {
				ch <- dialResult{addr: target, err: err}
				return
			}
			if tc, ok := rawConn.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
			}
			tlsConn := tls.Client(rawConn, tlsCfg)
			if err := tlsConn.HandshakeContext(dialCtx); err != nil {
				_ = tlsConn.Close()
				ch <- dialResult{addr: target, err: err}
				return
			}
			ch <- dialResult{conn: tlsConn, addr: target, rtt: time.Since(start)}
		}(time.Duration(idx)*probeStagger, addr)
	}

	var winner *dialResult
	var lastErr error
	for i := 0; i < len(peer.Addrs); i++ {
		select {
		case res := <-ch:
			if res.err == nil && winner == nil {
				r := res
				winner = &r
				cancel()
			} else if res.conn != nil {
				_ = res.conn.Close()
			} else if res.err != nil {
				lastErr = res.err
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if winner != nil {
			break
		}
	}
	if winner == nil {
		if lastErr == nil {
			lastErr = ErrNoCandidateAddrs
		}
		return nil, lastErr
	}

	udpAddr, err := net.ResolveUDPAddr("udp", winner.addr)
	if err != nil {
		_ = winner.conn.Close()
		return nil, err
	}

	t.mu.RLock()
	udpConn := t.udpConn
	t.mu.RUnlock()

	sess := &a2aSession{
		transport:  t,
		peerNodeID: peer.NodeID,
		remoteAddr: winner.addr,
		udpAddr:    udpAddr,
		conn:       winner.conn,
		udpConn:    udpConn,
	}
	sess.rttNano.Store(int64(winner.rtt))

	t.mu.Lock()
	if prev, ok := t.sessions[peer.NodeID]; ok {
		_ = prev.Close()
	}
	t.sessions[peer.NodeID] = sess
	t.mu.Unlock()

	t.wg.Add(1)
	go t.readSessionStream(ctx, sess, peer.CertFingerprint, false)
	return sess, nil
}

func (t *a2aTransport) acceptLoop(ctx context.Context, ln net.Listener) {
	defer t.wg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if t.closed.Load() || ctx.Err() != nil {
				return
			}
			continue
		}
		tlsConn, ok := conn.(*tls.Conn)
		if !ok {
			_ = conn.Close()
			continue
		}
		go t.handleInboundConn(ctx, tlsConn)
	}
}

func (t *a2aTransport) handleInboundConn(ctx context.Context, tlsConn *tls.Conn) {
	if err := tlsConn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		_ = tlsConn.Close()
		return
	}
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		return
	}
	_ = tlsConn.SetDeadline(time.Time{})
	state := tlsConn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		_ = tlsConn.Close()
		return
	}
	leaf := state.PeerCertificates[0]
	fp := security.CertFingerprint(leaf.Raw)
	peerNodeID := leaf.Subject.CommonName

	sess := &a2aSession{
		transport:  t,
		peerNodeID: peerNodeID,
		remoteAddr: tlsConn.RemoteAddr().String(),
		conn:       tlsConn,
	}
	t.wg.Add(1)
	t.readSessionStream(ctx, sess, fp, true)
}

func (t *a2aTransport) readSessionStream(ctx context.Context, sess *a2aSession, peerFP string, inbound bool) {
	defer t.wg.Done()
	defer sess.Close()

	var hdrBuf [protocol.HeaderSize]byte
	for {
		if _, err := io.ReadFull(sess.conn, hdrBuf[:]); err != nil {
			return
		}
		hdr, err := protocol.DecodeHeader(hdrBuf[:])
		if err != nil {
			t.logger.Warn("invalid a2a frame header", "peer", sess.peerNodeID, "err", err)
			return
		}
		payload := make([]byte, hdr.PayloadLength)
		if hdr.PayloadLength > 0 {
			if _, err := io.ReadFull(sess.conn, payload); err != nil {
				return
			}
		}

		// Handle control sub-frames.
		if hdr.Type == protocol.FrameTypeCtrl {
			switch hdr.SubType {
			case protocol.CtrlSubTypeHelloAuth:
				if !inbound {
					continue
				}
				t.mu.RLock()
				auth, ok := t.authRoutes[hdr.RouteID]
				t.mu.RUnlock()
				if !ok || hdr.Epoch < auth.Epoch || !strings.EqualFold(peerFP, auth.PeerFingerprint) {
					t.logger.Warn("rejected unauthorized a2a HELLO_AUTH", "route_id", hdr.RouteID, "peer", sess.peerNodeID)
					return
				}
				if subtle.ConstantTimeCompare(payload, auth.SessionToken) != 1 {
					t.logger.Warn("rejected a2a bad session token", "route_id", hdr.RouteID, "peer", sess.peerNodeID)
					return
				}
				continue
			case protocol.CtrlSubTypePing:
				pong := hdr
				pong.SubType = protocol.CtrlSubTypePong
				_ = sess.SendReliable(ctx, pong, nil)
				continue
			case protocol.CtrlSubTypePong:
				if hdr.TimestampUS > 0 {
					rtt := time.Duration(uint64(time.Now().UnixMicro())-hdr.TimestampUS) * time.Microsecond
					if rtt > 0 && rtt < 5*time.Second {
						sess.rttNano.Store(int64(rtt))
					}
				}
				// Always forward PONG to the runtime handler so the Dead-Man Switch watchdog stays alive.
				t.mu.RLock()
				handler := t.onFrame
				t.mu.RUnlock()
				if handler != nil {
					handler(ctx, sess.peerNodeID, hdr, payload)
				}
				continue
			}
		}

		if inbound {
			t.mu.RLock()
			auth, ok := t.authRoutes[hdr.RouteID]
			handler := t.onFrame
			t.mu.RUnlock()
			if !ok || hdr.Epoch < auth.Epoch || !strings.EqualFold(peerFP, auth.PeerFingerprint) {
				continue
			}
			if handler != nil {
				handler(ctx, sess.peerNodeID, hdr, payload)
			}
		} else {
			t.mu.RLock()
			handler := t.onFrame
			t.mu.RUnlock()
			if handler != nil {
				handler(ctx, sess.peerNodeID, hdr, payload)
			}
		}
	}
}

func (t *a2aTransport) udpReadLoop(ctx context.Context, conn *net.UDPConn) {
	defer t.wg.Done()
	buf := make([]byte, maxDatagramSize)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			if t.closed.Load() || ctx.Err() != nil {
				return
			}
			continue
		}
		// Wire format: [routeID(4B) | epoch(2B) | seq(4B) | nonce(12B) | ciphertext+tag]
		if n < 22+protocol.HeaderSize {
			continue
		}
		routeID := binary.BigEndian.Uint32(buf[0:4])
		epoch := binary.BigEndian.Uint16(buf[4:6])
		nonce := buf[10:22]
		ciphertext := buf[22:n]

		t.mu.RLock()
		rc, ok := t.udpByRoute[routeID]
		handler := t.onFrame
		t.mu.RUnlock()
		if !ok || rc.aead == nil || epoch < rc.epoch {
			continue
		}
		plain, err := rc.aead.Open(nil, nonce, ciphertext, buf[0:10])
		if err != nil {
			continue
		}
		hdr, err := protocol.DecodeHeader(plain)
		if err != nil || int(hdr.PayloadLength)+protocol.HeaderSize > len(plain) {
			continue
		}
		if hdr.RouteID != routeID || hdr.Epoch < rc.epoch {
			continue
		}
		if handler != nil {
			handler(ctx, rc.peerNodeID, hdr, plain[protocol.HeaderSize:protocol.HeaderSize+int(hdr.PayloadLength)])
		}
	}
}

func (t *a2aTransport) Close() error {
	if !t.closed.CompareAndSwap(false, true) {
		return nil
	}
	t.mu.Lock()
	ln := t.listener
	uc := t.udpConn
	sessions := make([]*a2aSession, 0, len(t.sessions))
	for _, s := range t.sessions {
		sessions = append(sessions, s)
	}
	t.sessions = make(map[string]*a2aSession)
	t.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	if uc != nil {
		_ = uc.Close()
	}
	for _, s := range sessions {
		_ = s.Close()
	}
	return nil
}

type a2aSession struct {
	transport  *a2aTransport
	peerNodeID string
	remoteAddr string
	udpAddr    *net.UDPAddr
	conn       *tls.Conn
	udpConn    *net.UDPConn
	writeMu    sync.Mutex
	rttNano    atomic.Int64
	closed     atomic.Bool
}

func (s *a2aSession) PeerNodeID() string { return s.peerNodeID }
func (s *a2aSession) RemoteAddr() string { return s.remoteAddr }
func (s *a2aSession) RTT() time.Duration { return time.Duration(s.rttNano.Load()) }

func (s *a2aSession) SendReliable(ctx context.Context, hdr protocol.Header, payload []byte) error {
	_ = ctx
	if s.closed.Load() {
		return ErrSessionClosed
	}
	hdr.Version = protocol.WireVersion
	hdr.PayloadLength = uint16(len(payload))
	var frame bytes.Buffer
	frame.Grow(protocol.HeaderSize + len(payload))
	var hdrBuf [protocol.HeaderSize]byte
	if err := hdr.Encode(hdrBuf[:]); err != nil {
		return err
	}
	frame.Write(hdrBuf[:])
	if len(payload) > 0 {
		frame.Write(payload)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_, err := s.conn.Write(frame.Bytes())
	return err
}

func (s *a2aSession) SendDatagram(hdr protocol.Header, payload []byte) error {
	if s.closed.Load() {
		return ErrSessionClosed
	}
	if s.udpConn == nil || s.udpAddr == nil {
		return s.SendReliable(context.Background(), hdr, payload)
	}
	s.transport.mu.RLock()
	rc, ok := s.transport.udpByRoute[hdr.RouteID]
	s.transport.mu.RUnlock()
	if !ok || rc.aead == nil {
		// Fallback to reliable stream when session key is not yet installed.
		return s.SendReliable(context.Background(), hdr, payload)
	}

	hdr.Version = protocol.WireVersion
	hdr.PayloadLength = uint16(len(payload))
	plain := make([]byte, protocol.HeaderSize+len(payload))
	if err := hdr.Encode(plain[:protocol.HeaderSize]); err != nil {
		return err
	}
	copy(plain[protocol.HeaderSize:], payload)

	// Packet prefix = [routeID(4) | epoch(2) | seq(4) | nonce(12)]
	pkt := make([]byte, 22, 22+len(plain)+rc.aead.Overhead())
	binary.BigEndian.PutUint32(pkt[0:4], hdr.RouteID)
	binary.BigEndian.PutUint16(pkt[4:6], hdr.Epoch)
	binary.BigEndian.PutUint32(pkt[6:10], hdr.Seq)
	copy(pkt[10:20], pkt[0:10])
	pkt[20] = 0xA2
	pkt[21] = 0xA0

	pkt = rc.aead.Seal(pkt, pkt[10:22], plain, pkt[0:10])
	_, err := s.udpConn.WriteToUDP(pkt, s.udpAddr)
	return err
}

func (s *a2aSession) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.transport.mu.Lock()
	if cur, ok := s.transport.sessions[s.peerNodeID]; ok && cur == s {
		delete(s.transport.sessions, s.peerNodeID)
	}
	s.transport.mu.Unlock()
	return s.conn.Close()
}

func newRouteAEAD(sessionToken []byte) (cipher.AEAD, error) {
	if len(sessionToken) < 32 {
		return nil, errors.New("p2p: session token must be >= 32 bytes for AES-256-GCM")
	}
	block, err := aes.NewCipher(sessionToken[:32])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

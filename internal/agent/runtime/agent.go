package runtime

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"antport/internal/agent/hid"
	"antport/internal/agent/hid/keymap"
	"antport/internal/config"
	"antport/internal/controlwire"
	"antport/internal/hub/domain"
	"antport/internal/p2p"
	"antport/internal/security"
	"antport/pkg/protocol"
)

// Enroll joins an antportd Hub using a one-time bootstrap token and persists the node certificate.
func Enroll(ctx context.Context, hubAddr, token, nodeID, nodeName string, identity security.AgentIdentityProvider) (*security.NodeIdentity, error) {
	existing, csrPEM, err := identity.LoadOrCreateCSR(nodeID, nodeName)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}

	d := &net.Dialer{Timeout: 5 * time.Second}
	rawConn, err := d.DialContext(ctx, "tcp", hubAddr)
	if err != nil {
		return nil, fmt.Errorf("connect hub %s: %w", hubAddr, err)
	}
	defer rawConn.Close()

	// Enrollment runs before the agent trusts the Hub CA; the one-time token authenticates bootstrap.
	tlsConn := tls.Client(rawConn, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("tls handshake hub: %w", err)
	}
	if err := controlwire.WriteJSON(tlsConn, controlwire.Preamble{Kind: controlwire.ConnKindEnroll}); err != nil {
		return nil, err
	}
	if err := controlwire.WriteJSON(tlsConn, controlwire.EnrollRequest{
		Token:  token,
		NodeID: nodeID,
		Name:   nodeName,
		OSType: runtime.GOOS,
		CSRPEM: csrPEM,
	}); err != nil {
		return nil, err
	}
	var resp controlwire.EnrollResponse
	if err := controlwire.ReadJSON(tlsConn, &resp); err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, fmt.Errorf("enrollment rejected: %s", resp.Error)
	}
	return identity.SaveEnrolledCert(resp.NodeID, resp.NodeCertPEM, resp.CACertPEM)
}

type mTLSControlClient struct {
	identity   security.AgentIdentityProvider
	logger     *slog.Logger
	directives chan RouteDirective
	hotkeys    chan controlwire.HotkeyConfigPayload

	mu      sync.Mutex
	conn    *tls.Conn
	writeMu sync.Mutex
	closed  atomic.Bool
}

// NewControlClient builds a ControlClient speaking mTLS controlwire to antportd.
func NewControlClient(identity security.AgentIdentityProvider, logger *slog.Logger) ControlClient {
	if logger == nil {
		logger = slog.Default()
	}
	return &mTLSControlClient{
		identity:   identity,
		logger:     logger,
		directives: make(chan RouteDirective, 32),
		hotkeys:    make(chan controlwire.HotkeyConfigPayload, 8),
	}
}

func (c *mTLSControlClient) Connect(ctx context.Context, hubAddr string) error {
	tlsCfg, err := c.identity.HubClientTLSConfig()
	if err != nil {
		return err
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	rawConn, err := d.DialContext(ctx, "tcp", hubAddr)
	if err != nil {
		return err
	}
	tlsConn := tls.Client(rawConn, tlsCfg)
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		_ = tlsConn.Close()
		return err
	}
	if err := controlwire.WriteJSON(tlsConn, controlwire.Preamble{Kind: controlwire.ConnKindControl}); err != nil {
		_ = tlsConn.Close()
		return err
	}

	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
	}
	c.conn = tlsConn
	c.mu.Unlock()

	go c.readLoop(ctx, tlsConn)
	return nil
}

func (c *mTLSControlClient) writeMsg(msg controlwire.AgentMessage) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errors.New("control client not connected")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	return controlwire.WriteJSON(conn, msg)
}

func (c *mTLSControlClient) Register(ctx context.Context, node domain.AgentNode) error {
	_ = ctx
	return c.writeMsg(controlwire.AgentMessage{
		Type: controlwire.MsgRegisterAgent,
		Register: &controlwire.RegisterAgentPayload{
			NodeID:          node.NodeID,
			Name:            node.Name,
			OSType:          node.OSType,
			LocationTag:     node.LocationTag,
			DataPlaneAddrs:  node.DataPlaneAddrs,
			CertFingerprint: node.CertFingerprint,
			Endpoints:       node.Endpoints,
		},
	})
}

func (c *mTLSControlClient) SendHeartbeat(activeRoutes int32, routeRTTs map[uint32]int32) error {
	return c.writeMsg(controlwire.AgentMessage{
		Type: controlwire.MsgHeartbeat,
		Heartbeat: &controlwire.HeartbeatPayload{
			SentUnixUS:     time.Now().UnixMicro(),
			ActiveRoutes:   activeRoutes,
			RoutePeerRTTUS: routeRTTs,
		},
	})
}

func (c *mTLSControlClient) SyncEndpoints(ctx context.Context, fullReplace bool, upsert []domain.Endpoint, removeIDs []string) error {
	_ = ctx
	return c.writeMsg(controlwire.AgentMessage{
		Type: controlwire.MsgEndpointSync,
		EndpointSync: &controlwire.EndpointSyncPayload{
			FullReplace: fullReplace,
			Upsert:      upsert,
			RemoveIDs:   removeIDs,
		},
	})
}

func (c *mTLSControlClient) SendHotkeySwitch(ctx context.Context, sourceEndpointID, slot string) error {
	_ = ctx
	return c.writeMsg(controlwire.AgentMessage{
		Type: controlwire.MsgHotkeySwitch,
		HotkeySwitch: &controlwire.HotkeySwitchPayload{
			SourceEndpointID: sourceEndpointID,
			TargetSlot:       slot,
		},
	})
}

func (c *mTLSControlClient) SendRouteAck(ctx context.Context, routeID uint32, epoch uint16, ok bool, activeAddr string, peerRTTUS int32, errMsg string) error {
	_ = ctx
	return c.writeMsg(controlwire.AgentMessage{
		Type: controlwire.MsgRouteAck,
		RouteAck: &controlwire.RouteAckPayload{
			RouteID:    routeID,
			Epoch:      epoch,
			OK:         ok,
			ActiveAddr: activeAddr,
			PeerRTTUS:  peerRTTUS,
			ErrorMsg:   errMsg,
		},
	})
}

func (c *mTLSControlClient) Directives() <-chan RouteDirective { return c.directives }
func (c *mTLSControlClient) HotkeyConfigs() <-chan controlwire.HotkeyConfigPayload {
	return c.hotkeys
}

func (c *mTLSControlClient) readLoop(ctx context.Context, conn *tls.Conn) {
	defer func() {
		_ = conn.Close()
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		c.mu.Unlock()
	}()
	for {
		var cmd controlwire.HubCommand
		if err := controlwire.ReadJSON(conn, &cmd); err != nil {
			if ctx.Err() == nil && !c.closed.Load() {
				c.logger.Warn("control stream closed", "err", err)
			}
			return
		}
		switch cmd.Type {
		case controlwire.CmdRouteDirective:
			if cmd.RouteDirective == nil {
				continue
			}
			d := cmd.RouteDirective
			dir := RouteDirective{
				Action:          d.Action,
				RouteID:         d.RouteID,
				Epoch:           d.Epoch,
				LocalEndpointID: d.LocalEndpointID,
				MediaType:       d.MediaType,
				LocalDirection:  d.LocalDirection,
				Peer: p2p.PeerEndpoint{
					NodeID:          d.PeerNodeID,
					Addrs:           d.PeerAddrs,
					CertFingerprint: d.PeerFingerprint,
				},
				SessionToken:    d.SessionToken,
				ModifierProfile: d.ModifierProfile,
			}
			select {
			case c.directives <- dir:
			default:
			}
		case controlwire.CmdHotkeyConfig:
			if cmd.HotkeyConfig != nil {
				select {
				case c.hotkeys <- *cmd.HotkeyConfig:
				default:
				}
			}
		}
	}
}

func (c *mTLSControlClient) Close() error {
	if !c.closed.CompareAndSwap(false, true) {
		return nil
	}
	c.mu.Lock()
	conn := c.conn
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}

// AgentOptions bundles dependencies for constructing a unified ant-agent Runtime.
type AgentOptions struct {
	Config    config.AgentConfig
	Identity  *security.NodeIdentity
	Provider  security.AgentIdentityProvider
	Transport p2p.Transport
	Control   ControlClient
	HIDSource hid.Source
	HIDSink   hid.Sink
	Logger    *slog.Logger
}

type outboundRoute struct {
	routeID      uint32
	epoch        uint16
	endpointID   string
	session      p2p.PeerSession
	sessionToken []byte
	seq          atomic.Uint32
	lastPongNano atomic.Int64
}

type inboundRoute struct {
	routeID uint32
	epoch   uint16
	profile domain.ModifierProfile
	lastRx  atomic.Int64
}

type unifiedRuntime struct {
	opts       AgentOptions
	logger     *slog.Logger
	hotkey     hid.HotkeyInterceptor
	stateGuard hid.StateGuard
	endpoints  []domain.Endpoint

	mu          sync.RWMutex
	activeOut   *outboundRoute
	activeIn    map[uint32]*inboundRoute
	srcEventCh  chan protocol.HIDEvent
	stopCancel  context.CancelFunc
}

// NewRuntime builds a unified ant-agent Runtime hosting both logical Worker and logical Client.
func NewRuntime(opts AgentOptions) Runtime {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	hk := hid.NewHotkeyInterceptor()
	if opts.Config.EscapeHotkey != "" {
		_ = hk.SetEscapeHotkey(opts.Config.EscapeHotkey)
	}
	var guard hid.StateGuard
	if opts.HIDSink != nil {
		guard = hid.NewStateGuard(opts.HIDSink)
	}

	var eps []domain.Endpoint
	if opts.HIDSource != nil {
		d := opts.HIDSource.Descriptor()
		eps = append(eps, domain.Endpoint{
			EndpointID:  fmt.Sprintf("%s/worker/%s", opts.Identity.NodeID, d.LocalID),
			NodeID:      opts.Identity.NodeID,
			DeviceID:    fmt.Sprintf("%s-%s", opts.Identity.NodeID, d.DeviceID),
			Name:        d.Name,
			LogicalRole: domain.RoleWorker,
			MediaType:   domain.MediaHID,
			Direction:   domain.DirectionSource,
			Transport:   d.Transport,
			State:       "IDLE",
		})
	}
	if opts.HIDSink != nil {
		d := opts.HIDSink.Descriptor()
		eps = append(eps, domain.Endpoint{
			EndpointID:  fmt.Sprintf("%s/client/%s", opts.Identity.NodeID, d.LocalID),
			NodeID:      opts.Identity.NodeID,
			DeviceID:    fmt.Sprintf("%s-%s", opts.Identity.NodeID, d.DeviceID),
			Name:        d.Name,
			LogicalRole: domain.RoleClient,
			MediaType:   domain.MediaHID,
			Direction:   domain.DirectionSink,
			Transport:   d.Transport,
			State:       "IDLE",
		})
	}

	return &unifiedRuntime{
		opts:       opts,
		logger:     opts.Logger,
		hotkey:     hk,
		stateGuard: guard,
		endpoints:  eps,
		activeIn:   make(map[uint32]*inboundRoute),
		srcEventCh: make(chan protocol.HIDEvent, 256),
	}
}

func (r *unifiedRuntime) LocalEndpoints() []domain.Endpoint {
	out := make([]domain.Endpoint, len(r.endpoints))
	copy(out, r.endpoints)
	return out
}

func (r *unifiedRuntime) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	r.stopCancel = cancel

	// Start A2A direct listener before registering advertised LAN addresses with antportd.
	if err := r.opts.Transport.Start(runCtx, r.opts.Config.P2PListenAddr, r.handleIncomingFrame); err != nil {
		cancel()
		return err
	}
	addrs := r.opts.Transport.AdvertisedAddrs()
	r.logger.Info("A2A direct listener started", "addrs", addrs)

	// Start logical Worker HID capture loop (remains non-blocking until Grab(true) is active).
	if r.opts.HIDSource != nil {
		go func() {
			if err := r.opts.HIDSource.Events(runCtx, r.srcEventCh); err != nil && runCtx.Err() == nil {
				r.logger.Warn("HID source loop exited", "err", err)
			}
		}()
		go r.outboundForwardLoop(runCtx)
	}

	// Start Dead-Man Switch watchdog (auto-ungrab if peer stops responding; auto-release if sink stream stalls).
	go r.watchdogLoop(runCtx)

	// Connect to antportd Hub control plane.
	if err := r.opts.Control.Connect(runCtx, r.opts.Config.HubAddress); err != nil {
		r.logger.Error("initial hub connect failed", "hub", r.opts.Config.HubAddress, "err", err)
		return err
	}
	node := domain.AgentNode{
		NodeID:          r.opts.Identity.NodeID,
		Name:            r.opts.Config.NodeName,
		OSType:          domain.OSType(runtime.GOOS),
		LocationTag:     r.opts.Config.LocationTag,
		DataPlaneAddrs:  addrs,
		CertFingerprint: r.opts.Identity.CertFingerprint,
		Endpoints:       r.LocalEndpoints(),
	}
	if err := r.opts.Control.Register(runCtx, node); err != nil {
		return err
	}

	go r.directiveLoop(runCtx)
	go r.heartbeatLoop(runCtx)
	return nil
}

func (r *unifiedRuntime) ApplyDirective(ctx context.Context, d RouteDirective) error {
	r.logger.Info("applying route directive", "action", d.Action, "route_id", d.RouteID, "epoch", d.Epoch, "dir", d.LocalDirection)
	switch d.LocalDirection {
	case domain.DirectionSink:
		return r.applySinkDirective(ctx, d)
	case domain.DirectionSource:
		return r.applySourceDirective(ctx, d)
	default:
		return nil
	}
}

func (r *unifiedRuntime) applySinkDirective(ctx context.Context, d RouteDirective) error {
	switch d.Action {
	case "START", "HANDOVER":
		if err := r.opts.Transport.AuthorizeIncoming(p2p.RouteAuth{
			RouteID:         d.RouteID,
			Epoch:           d.Epoch,
			PeerNodeID:      d.Peer.NodeID,
			PeerFingerprint: d.Peer.CertFingerprint,
			SessionToken:    d.SessionToken,
		}); err != nil {
			_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
			return err
		}
		r.mu.Lock()
		ir := &inboundRoute{routeID: d.RouteID, epoch: d.Epoch, profile: d.ModifierProfile}
		ir.lastRx.Store(time.Now().UnixNano())
		r.activeIn[d.RouteID] = ir
		r.mu.Unlock()
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, true, "", 0, "")
		return nil
	case "STOP":
		r.opts.Transport.RevokeIncoming(d.RouteID)
		r.mu.Lock()
		delete(r.activeIn, d.RouteID)
		r.mu.Unlock()
		if r.stateGuard != nil {
			_ = r.stateGuard.ForceReleaseAll()
		}
		return nil
	}
	return nil
}

func (r *unifiedRuntime) applySourceDirective(ctx context.Context, d RouteDirective) error {
	switch d.Action {
	case "START":
		if r.opts.HIDSource == nil {
			err := errors.New("agent has no HID source enabled")
			_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
			return err
		}
		if err := r.opts.Transport.RegisterOutboundKey(d.RouteID, d.Epoch, d.SessionToken); err != nil {
			_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
			return err
		}
		sess, err := r.opts.Transport.DialOrReuse(ctx, d.Peer)
		if err != nil {
			_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
			return err
		}
		// Authenticate this route over the reliable A2A stream before grabbing local input.
		if err := sess.SendReliable(ctx, protocol.Header{
			Type:        protocol.FrameTypeCtrl,
			Flags:       protocol.FlagDiscontinuity,
			Epoch:       d.Epoch,
			RouteID:     d.RouteID,
			SubType:     protocol.CtrlSubTypeHelloAuth,
			TimestampUS: uint64(time.Now().UnixMicro()),
		}, d.SessionToken); err != nil {
			_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
			return err
		}

		ob := &outboundRoute{
			routeID:      d.RouteID,
			epoch:        d.Epoch,
			endpointID:   d.LocalEndpointID,
			session:      sess,
			sessionToken: d.SessionToken,
		}
		ob.lastPongNano.Store(time.Now().UnixNano())

		r.mu.Lock()
		r.activeOut = ob
		r.mu.Unlock()

		if err := r.opts.HIDSource.Grab(true); err != nil {
			r.logger.Warn("HIDSource.Grab(true) returned error", "err", err)
		}
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, true, sess.RemoteAddr(), int32(sess.RTT().Microseconds()), "")
		return nil

	case "STOP":
		r.releaseLocalSource("hub STOP directive")
		return nil
	}
	return nil
}

func (r *unifiedRuntime) releaseLocalSource(reason string) {
	r.mu.Lock()
	ob := r.activeOut
	r.activeOut = nil
	r.mu.Unlock()

	if r.opts.HIDSource != nil {
		_ = r.opts.HIDSource.Grab(false)
	}
	if ob != nil && ob.session != nil {
		seq := ob.seq.Add(1)
		_ = ob.session.SendReliable(context.Background(), protocol.Header{
			Type:        protocol.FrameTypeCtrl,
			Flags:       protocol.FlagReleaseAll | protocol.FlagEndOfStream,
			Epoch:       ob.epoch,
			RouteID:     ob.routeID,
			Seq:         seq,
			SubType:     protocol.CtrlSubTypeReleaseAll,
			TimestampUS: uint64(time.Now().UnixMicro()),
		}, nil)
		r.logger.Info("released local HID grab", "route_id", ob.routeID, "reason", reason)
	}
}

func (r *unifiedRuntime) outboundForwardLoop(ctx context.Context) {
	var payloadBuf [protocol.HIDPayloadSize]byte
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-r.srcEventCh:
			if action, consumed := r.hotkey.Inspect(ev); consumed && action != nil {
				r.mu.RLock()
				ob := r.activeOut
				r.mu.RUnlock()
				if action.Kind == "ESCAPE_LOCAL" {
					r.releaseLocalSource("local escape hotkey")
					if ob != nil {
						_ = r.opts.Control.SendHotkeySwitch(ctx, ob.endpointID, "LOCAL")
					}
				} else if action.Kind == "SWITCH_SLOT" && ob != nil {
					_ = r.opts.Control.SendHotkeySwitch(ctx, ob.endpointID, action.Slot)
				}
				continue
			}

			r.mu.RLock()
			ob := r.activeOut
			r.mu.RUnlock()
			if ob == nil || ob.session == nil {
				continue
			}
			if err := ev.Encode(payloadBuf[:]); err != nil {
				continue
			}
			hdr := protocol.Header{
				Type:        protocol.FrameTypeHID,
				Epoch:       ob.epoch,
				RouteID:     ob.routeID,
				Seq:         ob.seq.Add(1),
				TimestampUS: uint64(time.Now().UnixMicro()),
			}
			var err error
			if ev.RequiresReliableStream() {
				err = ob.session.SendReliable(ctx, hdr, payloadBuf[:])
			} else {
				err = ob.session.SendDatagram(hdr, payloadBuf[:])
			}
			if err != nil {
				r.releaseLocalSource("peer send error: " + err.Error())
			}
		}
	}
}

func (r *unifiedRuntime) handleIncomingFrame(ctx context.Context, peerNodeID string, hdr protocol.Header, payload []byte) {
	_ = ctx
	_ = peerNodeID
	if hdr.Type == protocol.FrameTypeCtrl && hdr.SubType == protocol.CtrlSubTypePong {
		r.mu.RLock()
		if r.activeOut != nil && r.activeOut.routeID == hdr.RouteID {
			r.activeOut.lastPongNano.Store(time.Now().UnixNano())
		}
		r.mu.RUnlock()
		return
	}

	r.mu.RLock()
	ir, ok := r.activeIn[hdr.RouteID]
	r.mu.RUnlock()
	if !ok || hdr.Epoch < ir.epoch {
		return
	}
	ir.lastRx.Store(time.Now().UnixNano())

	if hdr.Flags&protocol.FlagReleaseAll != 0 || (hdr.Type == protocol.FrameTypeCtrl && hdr.SubType == protocol.CtrlSubTypeReleaseAll) {
		if r.stateGuard != nil {
			_ = r.stateGuard.ForceReleaseAll()
		}
		return
	}
	if hdr.Type == protocol.FrameTypeHID && r.stateGuard != nil {
		ev, err := protocol.DecodeHIDEvent(payload)
		if err != nil {
			return
		}
		if ev.Kind == protocol.HIDKindKey && ir.profile == domain.ModifierMacSwapCmdCtrl {
			ev.UsageID = keymap.ApplyModifierProfile(ev.UsagePage, ev.UsageID, ir.profile)
		}
		_ = r.stateGuard.Apply(ev)
	}
}

func (r *unifiedRuntime) directiveLoop(ctx context.Context) {
	var hkCh <-chan controlwire.HotkeyConfigPayload
	if cc, ok := r.opts.Control.(*mTLSControlClient); ok {
		hkCh = cc.HotkeyConfigs()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case d := <-r.opts.Control.Directives():
			if err := r.ApplyDirective(ctx, d); err != nil {
				r.logger.Warn("failed to apply directive", "route_id", d.RouteID, "err", err)
			}
		case cfg := <-hkCh:
			if cfg.EscapeHotkey != "" {
				_ = r.hotkey.SetEscapeHotkey(cfg.EscapeHotkey)
			}
			_ = r.hotkey.SetSlots(cfg.Slots)
		}
	}
}

func (r *unifiedRuntime) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	cc, ok := r.opts.Control.(*mTLSControlClient)
	if !ok {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.mu.RLock()
			activeCount := int32(len(r.activeIn))
			rtts := make(map[uint32]int32)
			if r.activeOut != nil && r.activeOut.session != nil {
				activeCount++
				rtts[r.activeOut.routeID] = int32(r.activeOut.session.RTT().Microseconds())
			}
			r.mu.RUnlock()
			_ = cc.SendHeartbeat(activeCount, rtts)
		}
	}
}

func (r *unifiedRuntime) watchdogLoop(ctx context.Context) {
	deadman := r.opts.Config.DeadManTimeout
	if deadman <= 0 {
		deadman = 1500 * time.Millisecond
	}
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.mu.RLock()
			ob := r.activeOut
			r.mu.RUnlock()
			if ob != nil && ob.session != nil {
				_ = ob.session.SendReliable(ctx, protocol.Header{
					Type:        protocol.FrameTypeCtrl,
					Epoch:       ob.epoch,
					RouteID:     ob.routeID,
					SubType:     protocol.CtrlSubTypePing,
					TimestampUS: uint64(time.Now().UnixMicro()),
				}, nil)
				lastPong := time.Unix(0, ob.lastPongNano.Load())
				if time.Since(lastPong) > deadman {
					r.releaseLocalSource("dead-man switch timeout (peer unresponsive)")
				}
			}
		}
	}
}

func (r *unifiedRuntime) Stop(ctx context.Context) error {
	_ = ctx
	r.releaseLocalSource("agent shutdown")
	if r.stateGuard != nil {
		_ = r.stateGuard.ForceReleaseAll()
	}
	if r.stopCancel != nil {
		r.stopCancel()
	}
	if r.opts.HIDSource != nil {
		_ = r.opts.HIDSource.Close()
	}
	if r.opts.HIDSink != nil {
		_ = r.opts.HIDSink.Close()
	}
	_ = r.opts.Transport.Close()
	_ = r.opts.Control.Close()
	return nil
}

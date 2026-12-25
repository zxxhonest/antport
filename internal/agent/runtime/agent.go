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

	"antport/internal/agent/audio"
	"antport/internal/agent/bluetooth"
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
	identity      security.AgentIdentityProvider
	logger        *slog.Logger
	directives    chan RouteDirective
	hotkeys       chan controlwire.HotkeyConfigPayload
	identityCmds  chan controlwire.ClusterIdentitySetPayload
	bondingCmds   chan controlwire.BondingStatePayload
	bondingReqs   chan controlwire.BondingStateRequestPayload
	apActionCmds  chan controlwire.RoamingAPActionPayload
	gattCfgCmds   chan controlwire.GattProbeConfigPayload
	disconnectCh  chan struct{}

	mu        sync.Mutex
	conn      *tls.Conn
	connected atomic.Bool
	writeMu   sync.Mutex
	closed    atomic.Bool
}

// NewControlClient builds a ControlClient speaking mTLS controlwire to antportd.
func NewControlClient(identity security.AgentIdentityProvider, logger *slog.Logger) ControlClient {
	if logger == nil {
		logger = slog.Default()
	}
	return &mTLSControlClient{
		identity:     identity,
		logger:       logger,
		directives:   make(chan RouteDirective, 32),
		hotkeys:      make(chan controlwire.HotkeyConfigPayload, 8),
		identityCmds: make(chan controlwire.ClusterIdentitySetPayload, 8),
		bondingCmds:  make(chan controlwire.BondingStatePayload, 16),
		bondingReqs:  make(chan controlwire.BondingStateRequestPayload, 16),
		apActionCmds: make(chan controlwire.RoamingAPActionPayload, 32),
		gattCfgCmds:  make(chan controlwire.GattProbeConfigPayload, 8),
		disconnectCh: make(chan struct{}, 1),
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
	c.connected.Store(true)
	c.mu.Unlock()
	// Drain any stale disconnect signal from a previous connection.
	select {
	case <-c.disconnectCh:
	default:
	}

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
			NodeID:           node.NodeID,
			Name:             node.Name,
			OSType:           node.OSType,
			LocationTag:      node.LocationTag,
			DataPlaneAddrs:   node.DataPlaneAddrs,
			CertFingerprint:  node.CertFingerprint,
			Endpoints:        node.Endpoints,
			BluetoothDevices: node.BluetoothDevices,
			AudioDevices:     node.AudioDevices,
			BTAdapter:        node.BTAdapter,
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

func (c *mTLSControlClient) SyncEndpointsWithDevices(
	ctx context.Context,
	fullReplace bool,
	upsert []domain.Endpoint,
	removeIDs []string,
	btDevices []domain.BTDeviceInfo,
	audioDevices []domain.AudioDeviceInfo,
) error {
	_ = ctx
	return c.writeMsg(controlwire.AgentMessage{
		Type: controlwire.MsgEndpointSync,
		EndpointSync: &controlwire.EndpointSyncPayload{
			FullReplace:      fullReplace,
			Upsert:           upsert,
			RemoveIDs:        removeIDs,
			BluetoothDevices: btDevices,
			HasBTDevices:     true,
			AudioDevices:     audioDevices,
			HasAudioDevices:  true,
		},
	})
}

func (c *mTLSControlClient) SyncEndpointsWithBT(ctx context.Context, fullReplace bool, upsert []domain.Endpoint, removeIDs []string, btDevices []domain.BTDeviceInfo) error {
	_ = ctx
	return c.writeMsg(controlwire.AgentMessage{
		Type: controlwire.MsgEndpointSync,
		EndpointSync: &controlwire.EndpointSyncPayload{
			FullReplace:      fullReplace,
			Upsert:           upsert,
			RemoveIDs:        removeIDs,
			BluetoothDevices: btDevices,
			HasBTDevices:     true,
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

func (c *mTLSControlClient) SendAPCapability(adapter domain.BTAdapterCapability) error {
	return c.writeMsg(controlwire.AgentMessage{
		Type:         controlwire.MsgAPCapability,
		APCapability: &controlwire.APCapabilityPayload{Adapter: adapter},
	})
}

func (c *mTLSControlClient) SendIdentityResult(res controlwire.APIdentityResultPayload) error {
	return c.writeMsg(controlwire.AgentMessage{
		Type:           controlwire.MsgAPIdentityResult,
		IdentityResult: &res,
	})
}

func (c *mTLSControlClient) SendBidReport(rep controlwire.RoamingBidReportPayload) error {
	return c.writeMsg(controlwire.AgentMessage{
		Type:      controlwire.MsgRoamingBidReport,
		BidReport: &rep,
	})
}

func (c *mTLSControlClient) SendRSSIBatch(items []controlwire.RoamingRSSIItem) error {
	return c.writeMsg(controlwire.AgentMessage{
		Type:      controlwire.MsgRoamingRSSIBatch,
		RSSIBatch: &controlwire.RoamingRSSIBatchPayload{Items: items},
	})
}

func (c *mTLSControlClient) SendBondingUpload(payload controlwire.BondingStatePayload) error {
	return c.writeMsg(controlwire.AgentMessage{
		Type:          controlwire.MsgBondingUpload,
		BondingUpload: &payload,
	})
}

func (c *mTLSControlClient) Directives() <-chan RouteDirective { return c.directives }
func (c *mTLSControlClient) HotkeyConfigs() <-chan controlwire.HotkeyConfigPayload {
	return c.hotkeys
}
func (c *mTLSControlClient) IdentityCommands() <-chan controlwire.ClusterIdentitySetPayload {
	return c.identityCmds
}
func (c *mTLSControlClient) BondingCommands() <-chan controlwire.BondingStatePayload {
	return c.bondingCmds
}
func (c *mTLSControlClient) BondingRequests() <-chan controlwire.BondingStateRequestPayload {
	return c.bondingReqs
}
func (c *mTLSControlClient) APActionCommands() <-chan controlwire.RoamingAPActionPayload {
	return c.apActionCmds
}
func (c *mTLSControlClient) GattProbeConfigs() <-chan controlwire.GattProbeConfigPayload {
	return c.gattCfgCmds
}
func (c *mTLSControlClient) DisconnectEvents() <-chan struct{} {
	return c.disconnectCh
}

func (c *mTLSControlClient) readLoop(ctx context.Context, conn *tls.Conn) {
	defer func() {
		_ = conn.Close()
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
			c.connected.Store(false)
			if !c.closed.Load() {
				select {
				case c.disconnectCh <- struct{}{}:
				default:
				}
			}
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
				SourceDeviceID:  d.SourceDeviceID,
				SourceHIDPath:   d.SourceHIDPath,
				MediaType:       d.MediaType,
				LocalDirection:  d.LocalDirection,
				ShareMode:       d.ShareMode,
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
		case controlwire.CmdClusterIdentitySet:
			if cmd.ClusterIdentitySet != nil {
				select {
				case c.identityCmds <- *cmd.ClusterIdentitySet:
				default:
				}
			}
		case controlwire.CmdBondingStateSync:
			if cmd.BondingStateSync != nil {
				select {
				case c.bondingCmds <- *cmd.BondingStateSync:
				default:
				}
			}
		case controlwire.CmdBondingStateRequest:
			if cmd.BondingStateReq != nil {
				select {
				case c.bondingReqs <- *cmd.BondingStateReq:
				default:
				}
			}
		case controlwire.CmdRoamingAPAction:
			if cmd.RoamingAPAction != nil {
				select {
				case c.apActionCmds <- *cmd.RoamingAPAction:
				default:
				}
			}
		case controlwire.CmdGattProbeConfig:
			if cmd.GattProbeConfig != nil {
				select {
				case c.gattCfgCmds <- *cmd.GattProbeConfig:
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
	deviceID     string
	hidPath      string
	mediaType    domain.MediaType
	shareMode    domain.ShareMode
	session      p2p.PeerSession
	sessionToken []byte
	audioSrc     audio.Source
	audioCancel  context.CancelFunc
	seq          atomic.Uint32
	lastPongNano atomic.Int64
}

type inboundRoute struct {
	routeID   uint32
	epoch     uint16
	mediaType domain.MediaType
	profile   domain.ModifierProfile
	audioSink audio.Sink
	lastRx    atomic.Int64
}

type unifiedRuntime struct {
	opts          AgentOptions
	logger        *slog.Logger
	hotkey        hid.HotkeyInterceptor
	stateGuard    hid.StateGuard
	baseEndpoints []domain.Endpoint

	mu           sync.RWMutex
	btDevices    []domain.BTDeviceInfo
	btEPs        []domain.Endpoint
	btSig        string
	audioDevices []domain.AudioDeviceInfo
	audioEPs     []domain.Endpoint
	audioSig     string
	activeOut    map[uint32]*outboundRoute
	activeIn     map[uint32]*inboundRoute
	srcEventCh        chan protocol.HIDEvent
	lastInjectErrUnix atomic.Int64
	stopCancel        context.CancelFunc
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
		opts:          opts,
		logger:        opts.Logger,
		hotkey:        hk,
		stateGuard:    guard,
		baseEndpoints: eps,
		activeOut:     make(map[uint32]*outboundRoute),
		activeIn:      make(map[uint32]*inboundRoute),
		srcEventCh:    make(chan protocol.HIDEvent, 256),
	}
}

func (r *unifiedRuntime) LocalEndpoints() []domain.Endpoint {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.Endpoint, 0, len(r.baseEndpoints)+len(r.btEPs)+len(r.audioEPs))
	out = append(out, r.baseEndpoints...)
	out = append(out, r.btEPs...)
	out = append(out, r.audioEPs...)
	return out
}

func (r *unifiedRuntime) scanBluetoothOnce() (changed bool, devs []domain.BTDeviceInfo, eps []domain.Endpoint) {
	if r.opts.Config.MockHID {
		return false, nil, nil
	}
	rawDevs, err := bluetooth.ScanConnectedDevices()
	if err != nil {
		return false, nil, nil
	}
	enriched, btEPs := bluetooth.BuildEndpointsForBT(r.opts.Identity.NodeID, rawDevs)
	sig := btSignature(enriched)

	r.mu.Lock()
	changed = sig != r.btSig
	if changed {
		r.btSig = sig
		r.btDevices = enriched
		r.btEPs = btEPs
	}
	r.mu.Unlock()
	return changed, enriched, btEPs
}

func (r *unifiedRuntime) scanAudioOnce() (changed bool, devs []domain.AudioDeviceInfo, eps []domain.Endpoint) {
	if r.opts.Config.MockHID {
		return false, nil, nil
	}
	rawDevs, err := audio.ScanAudioDevicesWithOptions(r.opts.Config.IncludeVirtual)
	if err != nil {
		return false, nil, nil
	}
	enriched, audEPs := audio.BuildEndpointsForAudio(r.opts.Identity.NodeID, rawDevs)
	// On Windows, expose system playback loopback source so other hosts' speakers/headphones can be attached.
	if runtime.GOOS == "windows" {
		audEPs = append(audEPs, domain.Endpoint{
			EndpointID:  fmt.Sprintf("%s/worker/aud-loopback", r.opts.Identity.NodeID),
			NodeID:      r.opts.Identity.NodeID,
			DeviceID:    "system-loopback",
			Name:        "系统音频输出回环 (Loopback)",
			LogicalRole: domain.RoleWorker,
			MediaType:   domain.MediaAudio,
			Direction:   domain.DirectionSource,
			Transport:   "AUDIO_LOOPBACK",
			State:       "IDLE",
			Metadata:    map[string]string{"audio_role": "loopback", "is_default": "true"},
		})
	}
	sig := audioSignature(enriched)

	r.mu.Lock()
	changed = sig != r.audioSig
	if changed {
		r.audioSig = sig
		r.audioDevices = enriched
		r.audioEPs = audEPs
	}
	r.mu.Unlock()
	return changed, enriched, audEPs
}

func btSignature(devs []domain.BTDeviceInfo) string {
	var b string
	for _, d := range devs {
		b += fmt.Sprintf("%s|%s|%s|%v|%s;", d.MAC, d.Name, d.Category, d.Connected, d.HIDPath)
	}
	return b
}

func audioSignature(devs []domain.AudioDeviceInfo) string {
	var b string
	for _, d := range devs {
		b += fmt.Sprintf("%s|%s|%s|%s|%v|%v;", d.DeviceID, d.Name, d.Role, d.Transport, d.IsDefault, d.Connected)
	}
	return b
}

func (r *unifiedRuntime) btScanLoop(ctx context.Context) {
	if r.opts.Config.MockHID {
		return
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			btChanged, _, _ := r.scanBluetoothOnce()
			audChanged, _, _ := r.scanAudioOnce()
			if !btChanged && !audChanged {
				continue
			}
			r.mu.RLock()
			btSnap := append([]domain.BTDeviceInfo(nil), r.btDevices...)
			audSnap := append([]domain.AudioDeviceInfo(nil), r.audioDevices...)
			r.mu.RUnlock()
			r.logger.Info("peripheral device list changed", "bt_count", len(btSnap), "audio_count", len(audSnap))
			if cc, ok := r.opts.Control.(*mTLSControlClient); ok {
				_ = cc.SyncEndpointsWithDevices(ctx, true, r.LocalEndpoints(), nil, btSnap, audSnap)
			} else {
				_ = r.opts.Control.SyncEndpoints(ctx, true, r.LocalEndpoints(), nil)
			}
		}
	}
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

	// Initial Bluetooth + Audio device scan before registering with antportd.
	_, initialBT, _ := r.scanBluetoothOnce()
	_, initialAudio, _ := r.scanAudioOnce()
	if len(initialBT) > 0 {
		r.logger.Info("discovered connected bluetooth devices", "count", len(initialBT))
	}
	if len(initialAudio) > 0 {
		r.logger.Info("discovered audio devices", "count", len(initialAudio))
	}

	// Restore any previously applied cluster BLE identity (e.g., Linux VHCI proxy Public BD_ADDR)
	// before probing capabilities and registering with antportd.
	var btAdapterPtr *domain.BTAdapterCapability
	if !r.opts.Config.MockHID {
		if restoredCap, attempted, rerr := bluetooth.RestorePersistedIdentity(r.opts.Config.DataDir); attempted {
			if rerr != nil {
				r.logger.Warn("failed to restore persisted bluetooth cluster identity", "err", rerr)
			} else {
				r.logger.Info("restored persisted bluetooth cluster identity",
					"active_addr", restoredCap.ActiveBDAddr,
					"active_type", restoredCap.ActiveAddrType,
					"public_method", restoredCap.PublicAddrMethod,
					"proxy_active", restoredCap.ProxyActive,
					"virt_hci", restoredCap.VirtualIndex,
				)
			}
		}
		cap := bluetooth.ProbeLocalAdapter(r.opts.Config.DataDir)
		btAdapterPtr = &cap
		r.logger.Info("probed bluetooth adapter capability",
			"available", cap.Available,
			"name", cap.ControllerName,
			"addr", cap.ActiveBDAddr,
			"addr_type", cap.ActiveAddrType,
			"mfg", cap.Manufacturer,
			"can_static", cap.CanSetStaticAddr,
			"can_public", cap.CanSetPublicAddr,
			"public_method", cap.PublicAddrMethod,
			"proxy_available", cap.ProxyAvailable,
			"vendor_op", cap.VendorOpcode,
			"reason", cap.Reason,
		)
	}

	// Connect to antportd Hub control plane (try once immediately so callers/tests get instant
	// registration when Hub is already up; otherwise keep retrying in background until connected,
	// and automatically reconnect whenever the control stream drops).
	connectedNow := false
	if err := r.connectAndRegisterOnce(runCtx, addrs, btAdapterPtr); err != nil {
		r.logger.Warn("antportd hub unreachable at startup; will keep retrying until connected",
			"hub", r.opts.Config.HubAddress,
			"err", err,
		)
	} else {
		connectedNow = true
	}

	go r.directiveLoop(runCtx)
	go r.heartbeatLoop(runCtx)
	go r.btScanLoop(runCtx)
	go r.hubSessionLoop(runCtx, addrs, connectedNow)
	return nil
}

func (r *unifiedRuntime) buildNodeSnapshot(addrs []string, btAdapterPtr *domain.BTAdapterCapability) domain.AgentNode {
	r.mu.RLock()
	btSnapshot := append([]domain.BTDeviceInfo(nil), r.btDevices...)
	audSnapshot := append([]domain.AudioDeviceInfo(nil), r.audioDevices...)
	r.mu.RUnlock()
	return domain.AgentNode{
		NodeID:           r.opts.Identity.NodeID,
		Name:             r.opts.Config.NodeName,
		OSType:           domain.OSType(runtime.GOOS),
		LocationTag:      r.opts.Config.LocationTag,
		DataPlaneAddrs:   addrs,
		CertFingerprint:  r.opts.Identity.CertFingerprint,
		Endpoints:        r.LocalEndpoints(),
		BluetoothDevices: btSnapshot,
		AudioDevices:     audSnapshot,
		BTAdapter:        btAdapterPtr,
	}
}

func (r *unifiedRuntime) connectAndRegisterOnce(ctx context.Context, addrs []string, btAdapterPtr *domain.BTAdapterCapability) error {
	if err := r.opts.Control.Connect(ctx, r.opts.Config.HubAddress); err != nil {
		return err
	}
	node := r.buildNodeSnapshot(addrs, btAdapterPtr)
	if err := r.opts.Control.Register(ctx, node); err != nil {
		return err
	}
	return nil
}

func (r *unifiedRuntime) hubSessionLoop(ctx context.Context, addrs []string, connected bool) {
	type disconnectNotifier interface {
		DisconnectEvents() <-chan struct{}
	}
	var discCh <-chan struct{}
	if dn, ok := r.opts.Control.(disconnectNotifier); ok {
		discCh = dn.DisconnectEvents()
	}

	const (
		minBackoff = 1 * time.Second
		maxBackoff = 5 * time.Second
	)
	backoff := minBackoff
	attempt := 0

	for {
		if ctx.Err() != nil {
			return
		}
		if connected {
			if discCh == nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-discCh:
				r.logger.Warn("control connection to antportd lost; reconnecting", "hub", r.opts.Config.HubAddress)
				connected = false
				backoff = minBackoff
				attempt = 0
			}
		}

		// Re-probe adapter state fresh on each reconnect attempt.
		var btAdapterPtr *domain.BTAdapterCapability
		if !r.opts.Config.MockHID {
			cap := bluetooth.ProbeLocalAdapter(r.opts.Config.DataDir)
			btAdapterPtr = &cap
		}

		attempt++
		if err := r.connectAndRegisterOnce(ctx, addrs, btAdapterPtr); err != nil {
			if ctx.Err() != nil {
				return
			}
			if attempt == 1 || attempt%5 == 0 {
				r.logger.Warn("retrying connection to antportd hub",
					"hub", r.opts.Config.HubAddress,
					"attempt", attempt,
					"next_retry", backoff.String(),
					"err", err,
				)
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			continue
		}

		r.logger.Info("connected and registered with antportd hub",
			"hub", r.opts.Config.HubAddress,
			"node_id", r.opts.Identity.NodeID,
			"attempts", attempt,
		)
		connected = true
		backoff = minBackoff
		attempt = 0
	}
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

func (r *unifiedRuntime) findAudioSystemPath(epID string) (string, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, ep := range r.audioEPs {
		if ep.EndpointID == epID {
			if ep.Metadata != nil && ep.Metadata["audio_role"] == "loopback" {
				return "", true
			}
			if ep.Metadata != nil {
				return ep.Metadata["system_path"], false
			}
			return "", false
		}
	}
	return "", false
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
		var audSink audio.Sink
		if d.MediaType == domain.MediaAudio {
			sysPath, _ := r.findAudioSystemPath(d.LocalEndpointID)
			sk, err := audio.OpenPlatformAudioSink(sysPath, audio.DefaultFormat)
			if err != nil {
				_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
				return err
			}
			if err := sk.Open(context.Background(), audio.DefaultFormat, 40*time.Millisecond); err != nil {
				_ = sk.Close()
				_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
				return err
			}
			audSink = sk
			r.logger.Info("audio sink opened for A2A route", "route_id", d.RouteID, "endpoint", d.LocalEndpointID)
		}
		r.mu.Lock()
		ir := &inboundRoute{routeID: d.RouteID, epoch: d.Epoch, mediaType: d.MediaType, profile: d.ModifierProfile, audioSink: audSink}
		ir.lastRx.Store(time.Now().UnixNano())
		r.activeIn[d.RouteID] = ir
		r.mu.Unlock()
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, true, "", 0, "")
		return nil
	case "STOP":
		r.opts.Transport.RevokeIncoming(d.RouteID)
		r.mu.Lock()
		old := r.activeIn[d.RouteID]
		delete(r.activeIn, d.RouteID)
		r.mu.Unlock()
		if old != nil && old.audioSink != nil {
			_ = old.audioSink.Close()
		}
		if r.stateGuard != nil && (old == nil || old.mediaType == domain.MediaHID) {
			_ = r.stateGuard.ForceReleaseAll()
		}
		return nil
	}
	return nil
}

func (r *unifiedRuntime) applySourceDirective(ctx context.Context, d RouteDirective) error {
	switch d.Action {
	case "START":
		if d.MediaType == domain.MediaAudio {
			return r.startAudioSourceRoute(ctx, d)
		}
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

		mode := d.ShareMode
		if mode != domain.ShareMirror && mode != domain.ShareExclusive {
			mode = domain.ShareExclusive
		}

		ob := &outboundRoute{
			routeID:      d.RouteID,
			epoch:        d.Epoch,
			endpointID:   d.LocalEndpointID,
			deviceID:     d.SourceDeviceID,
			hidPath:      d.SourceHIDPath,
			mediaType:    domain.MediaHID,
			shareMode:    mode,
			session:      sess,
			sessionToken: d.SessionToken,
		}
		ob.lastPongNano.Store(time.Now().UnixNano())

		r.mu.Lock()
		r.activeOut[d.RouteID] = ob
		r.mu.Unlock()

		r.reconcileCaptureMode()
		r.logger.Info("local HID route started", "route_id", d.RouteID, "epoch", d.Epoch, "mode", mode, "device", d.SourceDeviceID, "peer_addr", sess.RemoteAddr())
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, true, sess.RemoteAddr(), int32(sess.RTT().Microseconds()), "")
		return nil

	case "STOP":
		r.releaseOutboundRoute(d.RouteID, "hub STOP directive")
		return nil
	}
	return nil
}

func (r *unifiedRuntime) startAudioSourceRoute(ctx context.Context, d RouteDirective) error {
	if err := r.opts.Transport.RegisterOutboundKey(d.RouteID, d.Epoch, d.SessionToken); err != nil {
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
		return err
	}
	sess, err := r.opts.Transport.DialOrReuse(ctx, d.Peer)
	if err != nil {
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
		return err
	}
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

	sysPath, loopback := r.findAudioSystemPath(d.LocalEndpointID)
	src, err := audio.OpenPlatformAudioSource(sysPath, loopback, audio.DefaultFormat)
	if err != nil {
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
		return err
	}
	audCtx, audCancel := context.WithCancel(context.Background())
	if err := src.Open(audCtx, audio.DefaultFormat); err != nil {
		audCancel()
		_ = src.Close()
		_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, false, "", 0, err.Error())
		return err
	}

	ob := &outboundRoute{
		routeID:      d.RouteID,
		epoch:        d.Epoch,
		endpointID:   d.LocalEndpointID,
		deviceID:     d.SourceDeviceID,
		mediaType:    domain.MediaAudio,
		shareMode:    d.ShareMode,
		session:      sess,
		sessionToken: d.SessionToken,
		audioSrc:     src,
		audioCancel:  audCancel,
	}
	ob.lastPongNano.Store(time.Now().UnixNano())
	r.mu.Lock()
	r.activeOut[d.RouteID] = ob
	r.mu.Unlock()

	go func() {
		buf := make([]byte, audio.DefaultFrameBytes)
		for {
			fr, err := src.ReadFrame(audCtx, buf)
			if err != nil {
				return
			}
			_ = sess.SendDatagram(protocol.Header{
				Type:        protocol.FrameTypeAudio,
				Epoch:       ob.epoch,
				RouteID:     ob.routeID,
				Seq:         ob.seq.Add(1),
				TimestampUS: fr.TimestampUS,
			}, fr.Data)
		}
	}()

	r.logger.Info("audio source route started", "route_id", d.RouteID, "loopback", loopback, "peer_addr", sess.RemoteAddr())
	_ = r.opts.Control.SendRouteAck(ctx, d.RouteID, d.Epoch, true, sess.RemoteAddr(), int32(sess.RTT().Microseconds()), "")
	return nil
}

func (r *unifiedRuntime) reconcileCaptureMode() {
	if r.opts.HIDSource == nil {
		return
	}
	r.mu.RLock()
	active := false
	suppressAny := false
	targets := make([]hid.CaptureTarget, 0, len(r.activeOut))
	deviceModes := make(map[string]bool) // hidPath -> suppressLocal
	for _, ob := range r.activeOut {
		if ob.mediaType == domain.MediaAudio {
			continue
		}
		active = true
		sup := ob.shareMode == domain.ShareExclusive
		if sup {
			suppressAny = true
		}
		targets = append(targets, hid.CaptureTarget{
			RouteID:       ob.routeID,
			DeviceID:      ob.deviceID,
			HIDPath:       ob.hidPath,
			SuppressLocal: sup,
		})
		if ob.hidPath != "" {
			deviceModes[ob.hidPath] = deviceModes[ob.hidPath] || sup
		}
	}
	r.mu.RUnlock()

	if rs, ok := r.opts.HIDSource.(hid.RouteScopedSource); ok {
		if err := rs.SetCaptureTargets(targets); err != nil {
			r.logger.Warn("SetCaptureTargets failed", "err", err)
		}
		return
	}

	if !active {
		if m, ok := r.opts.HIDSource.(hid.ModeAwareSource); ok {
			_ = m.SetCaptureMode(false, false)
		} else {
			_ = r.opts.HIDSource.Grab(false)
		}
		return
	}

	if scoped, ok := r.opts.HIDSource.(hid.DeviceScopedSource); ok && len(deviceModes) > 0 {
		for path, sup := range deviceModes {
			if err := scoped.SetDeviceGrab(path, true, sup); err != nil {
				r.logger.Warn("SetDeviceGrab failed", "path", path, "err", err)
			}
		}
		return
	}

	if m, ok := r.opts.HIDSource.(hid.ModeAwareSource); ok {
		if err := m.SetCaptureMode(true, suppressAny); err != nil {
			r.logger.Warn("SetCaptureMode failed", "err", err)
		}
	} else {
		if err := r.opts.HIDSource.Grab(suppressAny); err != nil {
			r.logger.Warn("HIDSource.Grab failed", "err", err)
		}
	}
}

func (r *unifiedRuntime) releaseOutboundRoute(routeID uint32, reason string) {
	r.mu.Lock()
	ob, ok := r.activeOut[routeID]
	if ok {
		delete(r.activeOut, routeID)
	}
	r.mu.Unlock()
	if ob != nil && ob.audioCancel != nil {
		ob.audioCancel()
	}
	if ob != nil && ob.audioSrc != nil {
		_ = ob.audioSrc.Close()
	}
	r.reconcileCaptureMode()
	if ob != nil && ob.session != nil && ob.mediaType == domain.MediaHID {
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
		r.logger.Info("released outbound HID route", "route_id", ob.routeID, "reason", reason)
	}
}

func (r *unifiedRuntime) releaseLocalSource(reason string) {
	r.mu.Lock()
	obs := make([]*outboundRoute, 0, len(r.activeOut))
	for id, ob := range r.activeOut {
		obs = append(obs, ob)
		delete(r.activeOut, id)
	}
	r.mu.Unlock()
	r.reconcileCaptureMode()
	for _, ob := range obs {
		if ob.session != nil {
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
		}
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
				var firstEP string
				for _, ob := range r.activeOut {
					firstEP = ob.endpointID
					break
				}
				r.mu.RUnlock()
				if action.Kind == "ESCAPE_LOCAL" {
					r.releaseLocalSource("local escape hotkey")
					if firstEP != "" {
						_ = r.opts.Control.SendHotkeySwitch(ctx, firstEP, "LOCAL")
					}
				} else if action.Kind == "SWITCH_SLOT" && firstEP != "" {
					_ = r.opts.Control.SendHotkeySwitch(ctx, firstEP, action.Slot)
				}
				continue
			}

			r.mu.RLock()
			if len(r.activeOut) == 0 {
				r.mu.RUnlock()
				continue
			}
			targets := make([]*outboundRoute, 0, len(r.activeOut))
			for _, ob := range r.activeOut {
				targets = append(targets, ob)
			}
			r.mu.RUnlock()

			if err := ev.Encode(payloadBuf[:]); err != nil {
				continue
			}
			ts := uint64(time.Now().UnixMicro())
			// Deduplicate per target peer so mounting both a BT keyboard and a BT mouse
			// from the same source host to the same target host never double-injects events.
			sentPeers := make(map[string]struct{}, len(targets))
			for _, ob := range targets {
				if ob.session == nil || ob.mediaType == domain.MediaAudio {
					continue
				}
				peerID := ob.session.PeerNodeID()
				if _, dup := sentPeers[peerID]; dup {
					continue
				}
				sentPeers[peerID] = struct{}{}
				hdr := protocol.Header{
					Type:        protocol.FrameTypeHID,
					Epoch:       ob.epoch,
					RouteID:     ob.routeID,
					Seq:         ob.seq.Add(1),
					TimestampUS: ts,
				}
				var err error
				if ev.RequiresReliableStream() {
					err = ob.session.SendReliable(ctx, hdr, payloadBuf[:])
				} else {
					err = ob.session.SendDatagram(hdr, payloadBuf[:])
				}
				if err != nil {
					r.releaseOutboundRoute(ob.routeID, "peer send error: "+err.Error())
				}
			}
		}
	}
}

func (r *unifiedRuntime) handleIncomingFrame(ctx context.Context, peerNodeID string, hdr protocol.Header, payload []byte) {
	_ = ctx
	_ = peerNodeID
	if hdr.Type == protocol.FrameTypeCtrl && hdr.SubType == protocol.CtrlSubTypePong {
		r.mu.RLock()
		if ob, ok := r.activeOut[hdr.RouteID]; ok {
			ob.lastPongNano.Store(time.Now().UnixNano())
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
	if hdr.Type == protocol.FrameTypeAudio && ir.audioSink != nil {
		_ = ir.audioSink.WriteFrame(audio.Frame{
			Seq:         hdr.Seq,
			TimestampUS: hdr.TimestampUS,
			Data:        payload,
		})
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
		if err := r.stateGuard.Apply(ev); err != nil {
			now := time.Now().Unix()
			prev := r.lastInjectErrUnix.Load()
			if now-prev >= 5 && r.lastInjectErrUnix.CompareAndSwap(prev, now) {
				r.logger.Warn("HID sink inject failed (if running as Windows SYSTEM in Session 0, SendInput cannot target interactive desktop Session 1)", "err", err)
			}
		}
	}
}

func (r *unifiedRuntime) directiveLoop(ctx context.Context) {
	var hkCh <-chan controlwire.HotkeyConfigPayload
	var idCh <-chan controlwire.ClusterIdentitySetPayload
	var bondCh <-chan controlwire.BondingStatePayload
	var bondReqCh <-chan controlwire.BondingStateRequestPayload
	var actCh <-chan controlwire.RoamingAPActionPayload
	var gattCfgCh <-chan controlwire.GattProbeConfigPayload
	var cc *mTLSControlClient
	if client, ok := r.opts.Control.(*mTLSControlClient); ok {
		cc = client
		hkCh = client.HotkeyConfigs()
		idCh = client.IdentityCommands()
		bondCh = client.BondingCommands()
		bondReqCh = client.BondingRequests()
		actCh = client.APActionCommands()
		gattCfgCh = client.GattProbeConfigs()
	}
	// Wire live inline RSSI / adv taps from the Pure Go VHCI proxy directly into antportd.
	bluetooth.SetVHCIEventCallbacks(
		func(mac string, addrType uint8, rssi int32, source string) {
			if cc == nil {
				return
			}
			nowMS := time.Now().UnixMilli()
			if source == "le_adv" {
				atStr := "public"
				if addrType == bluetooth.MgmtAddrLERandom {
					atStr = "random"
				}
				_ = cc.SendBidReport(controlwire.RoamingBidReportPayload{
					DeviceID:       domain.RoamingDeviceIDForMAC(mac),
					DeviceMAC:      mac,
					AddrType:       atStr,
					RssiDBm:        rssi,
					ObservedUnixMS: nowMS,
				})
				return
			}
			_ = cc.SendRSSIBatch([]controlwire.RoamingRSSIItem{{
				DeviceMAC:      mac,
				RssiDBm:        rssi,
				HasRSSI:        true,
				ObservedUnixMS: nowMS,
				Source:         source,
			}})
		},
		func(entry bluetooth.ProxyConnEntry, connected bool) {
			r.logger.Debug("VHCI proxy link event", "mac", entry.MAC, "handle", entry.Handle, "le", entry.IsLE, "connected", connected)
		},
	)
	// On Windows, native Bluetooth APIs do not expose connected BLE RSSI, so periodically measure
	// real over-the-air GATT read latency (ms) and loss rate (%) for connected BLE devices.
	// Only probes within the configured active window after last input (default 180s) to preserve sleep.
	if cc != nil && !r.opts.Config.MockHID {
		hid.SetRawInputActivityHook(bluetooth.RecordInputActivity)
		go bluetooth.StartGATTQualityLoop(ctx, func() []string {
			r.mu.RLock()
			defer r.mu.RUnlock()
			out := make([]string, 0, len(r.btDevices))
			for _, d := range r.btDevices {
				if d.Connected && d.MAC != "" {
					out = append(out, d.MAC)
				}
			}
			return out
		}, func(s bluetooth.GattQualitySample) {
			_ = cc.SendRSSIBatch([]controlwire.RoamingRSSIItem{{
				DeviceMAC:       s.DeviceMAC,
				HasRSSI:         false,
				GattRTTMS:       s.RTTMS,
				GattLossPct:     s.LossPct,
				GattProbeCount:  s.SampleCount,
				HasGattQuality:  !s.Paused,
				GattProbePaused: s.Paused,
				ObservedUnixMS:  s.Observed.UnixMilli(),
				Source:          "win_gatt_probe",
			}})
		})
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
		case gcfg := <-gattCfgCh:
			bluetooth.SetGattProbeConfig(bluetooth.GattProbeConfig{
				Enabled:     gcfg.Enabled,
				IntervalMS:  gcfg.IntervalMS,
				IdleWindowS: gcfg.IdleWindowS,
			})
			r.logger.Info("updated GATT probe policy",
				"enabled", gcfg.Enabled,
				"interval_ms", gcfg.IntervalMS,
				"idle_window_s", gcfg.IdleWindowS,
			)
		case cmd := <-idCh:
			r.logger.Info("applying Bluetooth identity command", "addr", cmd.Addr, "addr_type", cmd.AddrType, "controller", cmd.ControllerIndex)
			updatedCap, err := bluetooth.ApplyLocalIdentity(r.opts.Config.DataDir, cmd.ControllerIndex, cmd.Addr, cmd.AddrType)
			res := controlwire.APIdentityResultPayload{
				RequestID:  cmd.RequestID,
				OK:         err == nil,
				TargetAddr: domain.NormalizeMAC(cmd.Addr),
				AddrType:   cmd.AddrType,
				Adapter:    updatedCap,
			}
			if err != nil {
				res.Error = err.Error()
				r.logger.Warn("Bluetooth identity change failed", "addr", cmd.Addr, "addr_type", cmd.AddrType, "err", err)
			} else {
				r.logger.Info("Bluetooth identity updated",
					"active_addr", updatedCap.ActiveBDAddr,
					"active_type", updatedCap.ActiveAddrType,
					"public_method", updatedCap.PublicAddrMethod,
					"proxy_active", updatedCap.ProxyActive,
					"phys_hci", updatedCap.PhysicalIndex,
					"virt_hci", updatedCap.VirtualIndex,
				)
			}
			if cc != nil {
				_ = cc.SendIdentityResult(res)
			}
		case bcmd := <-bondCh:
			if err := bluetooth.SyncLocalBondingState(r.opts.Config.DataDir, bcmd.State); err != nil {
				r.logger.Warn("bonding state sync failed", "device_id", bcmd.DeviceID, "err", err)
			} else {
				r.logger.Info("bonding state synced locally",
					"device_id", bcmd.DeviceID,
					"mac", bcmd.State.DeviceMAC,
					"addr_type", bcmd.State.AddressType,
					"has_ltk", bcmd.State.LTKHex != "",
					"has_irk", bcmd.State.IRKHex != "",
				)
			}
		case breq := <-bondReqCh:
			st, err := bluetooth.ReadLocalBondingState(breq.ClusterMAC, breq.DeviceMAC)
			payload := controlwire.BondingStatePayload{DeviceID: breq.DeviceID, State: st}
			if err != nil {
				payload.Error = err.Error()
				r.logger.Warn("auto read bonding state failed", "device_id", breq.DeviceID, "mac", breq.DeviceMAC, "err", err)
			} else {
				r.logger.Info("auto read bonding state succeeded; uploading to hub",
					"device_id", breq.DeviceID,
					"mac", breq.DeviceMAC,
					"addr_type", st.AddressType,
					"has_ltk", st.LTKHex != "",
					"has_irk", st.IRKHex != "",
					"ediv", st.EDIV,
					"erand", st.ERand,
					"auth", st.Authenticated,
				)
			}
			if cc != nil {
				_ = cc.SendBondingUpload(payload)
			}
		case acmd := <-actCh:
			if err := bluetooth.ExecuteAPAction(r.opts.Config.DataDir, acmd, func(deviceID, mac, addrType string, rssi int32) {
				if cc != nil {
					_ = cc.SendBidReport(controlwire.RoamingBidReportPayload{
						DeviceID:       deviceID,
						DeviceMAC:      mac,
						AddrType:       addrType,
						RssiDBm:        rssi,
						ObservedUnixMS: time.Now().UnixMilli(),
					})
				}
			}); err != nil {
				r.logger.Warn("roaming AP action failed", "action", acmd.Action, "mac", acmd.DeviceMAC, "err", err)
			}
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
			activeCount := int32(len(r.activeIn) + len(r.activeOut))
			rtts := make(map[uint32]int32, len(r.activeOut))
			for id, ob := range r.activeOut {
				if ob.session != nil {
					rtts[id] = int32(ob.session.RTT().Microseconds())
				}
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
			obs := make([]*outboundRoute, 0, len(r.activeOut))
			for _, ob := range r.activeOut {
				obs = append(obs, ob)
			}
			r.mu.RUnlock()
			for _, ob := range obs {
				if ob.session == nil {
					continue
				}
				_ = ob.session.SendReliable(ctx, protocol.Header{
					Type:        protocol.FrameTypeCtrl,
					Epoch:       ob.epoch,
					RouteID:     ob.routeID,
					SubType:     protocol.CtrlSubTypePing,
					TimestampUS: uint64(time.Now().UnixMicro()),
				}, nil)
				lastPong := time.Unix(0, ob.lastPongNano.Load())
				if time.Since(lastPong) > deadman {
					r.releaseOutboundRoute(ob.routeID, "dead-man switch timeout (peer unresponsive)")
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
	bluetooth.StopActiveVHCIProxy()
	_ = r.opts.Transport.Close()
	_ = r.opts.Control.Close()
	return nil
}

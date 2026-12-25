package control

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"antport/internal/controlwire"
	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
	"antport/internal/hub/roaming"
	"antport/internal/hub/router"
	"antport/internal/hub/store"
	"antport/internal/security"
)

const (
	defaultHeartbeatMS = 2000
	staleNodeTimeout   = 8 * time.Second
)

type agentConn struct {
	nodeID  string
	conn    net.Conn
	writeMu sync.Mutex
}

func (ac *agentConn) send(cmd controlwire.HubCommand) error {
	ac.writeMu.Lock()
	defer ac.writeMu.Unlock()
	_ = ac.conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
	return controlwire.WriteJSON(ac.conn, cmd)
}

type hubControlServer struct {
	listenAddr   string
	ca           security.HubCA
	reg          registry.Registry
	coord        router.Coordinator
	roam         roaming.Orchestrator
	repo         store.Repository
	escapeHotkey string
	logger       *slog.Logger

	mu       sync.RWMutex
	listener net.Listener
	conns    map[string]*agentConn
	closed   atomic.Bool
}

// NewServer constructs the mTLS control & enrollment server for antportd.
func NewServer(
	listenAddr string,
	ca security.HubCA,
	reg registry.Registry,
	coord router.Coordinator,
	repo store.Repository,
	logger *slog.Logger,
) Server {
	if logger == nil {
		logger = slog.Default()
	}
	return &hubControlServer{
		listenAddr:   listenAddr,
		ca:           ca,
		reg:          reg,
		coord:        coord,
		repo:         repo,
		escapeHotkey: "RShift+RShift",
		logger:       logger,
		conns:        make(map[string]*agentConn),
	}
}

func (s *hubControlServer) Start(ctx context.Context) error {
	tlsCfg, err := s.ca.ServerTLSConfig()
	if err != nil {
		return err
	}
	ln, err := tls.Listen("tcp", s.listenAddr, tlsCfg)
	if err != nil {
		return fmt.Errorf("control listen %s: %w", s.listenAddr, err)
	}
	s.mu.Lock()
	s.listener = ln
	s.mu.Unlock()

	s.logger.Info("control plane listening (mTLS)", "addr", ln.Addr().String())
	go s.acceptLoop(ctx, ln)
	go s.sweepLoop(ctx)
	return nil
}

func (s *hubControlServer) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

func (s *hubControlServer) Stop(ctx context.Context) error {
	_ = ctx
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.mu.Lock()
	ln := s.listener
	conns := make([]*agentConn, 0, len(s.conns))
	for _, ac := range s.conns {
		conns = append(conns, ac)
	}
	s.conns = make(map[string]*agentConn)
	s.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	for _, ac := range conns {
		_ = ac.conn.Close()
	}
	return nil
}

func (s *hubControlServer) IsConnected(nodeID string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, ok := s.conns[nodeID]
	return ok
}

func (s *hubControlServer) SendRouteCommand(ctx context.Context, cmd router.RouteCommand) error {
	_ = ctx
	s.mu.RLock()
	ac, ok := s.conns[cmd.TargetNodeID]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("control: agent %s not connected", cmd.TargetNodeID)
	}
	return ac.send(controlwire.HubCommand{
		Type: controlwire.CmdRouteDirective,
		RouteDirective: &controlwire.RouteDirectivePayload{
			Action:          cmd.Action,
			RouteID:         cmd.RouteID,
			Epoch:           cmd.Epoch,
			LocalEndpointID: cmd.LocalEndpointID,
			SourceDeviceID:  cmd.SourceDeviceID,
			SourceHIDPath:   cmd.SourceHIDPath,
			MediaType:       cmd.MediaType,
			LocalDirection:  cmd.LocalDirection,
			ShareMode:       cmd.ShareMode,
			PeerNodeID:      cmd.PeerNodeID,
			PeerAddrs:       cmd.PeerAddrs,
			PeerFingerprint: cmd.PeerFingerprint,
			SessionToken:    cmd.SessionToken,
			ModifierProfile: cmd.ModifierProfile,
		},
	})
}

func (s *hubControlServer) SetRoaming(r roaming.Orchestrator) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roam = r
}

func (s *hubControlServer) SendIdentityCommand(ctx context.Context, nodeID string, cmd controlwire.ClusterIdentitySetPayload) error {
	_ = ctx
	s.mu.RLock()
	ac, ok := s.conns[nodeID]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("control: agent %s not connected", nodeID)
	}
	return ac.send(controlwire.HubCommand{
		Type:               controlwire.CmdClusterIdentitySet,
		ClusterIdentitySet: &cmd,
	})
}

func (s *hubControlServer) SendBondingSync(ctx context.Context, nodeID string, payload controlwire.BondingStatePayload) error {
	_ = ctx
	s.mu.RLock()
	ac, ok := s.conns[nodeID]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("control: agent %s not connected", nodeID)
	}
	return ac.send(controlwire.HubCommand{
		Type:             controlwire.CmdBondingStateSync,
		BondingStateSync: &payload,
	})
}

func (s *hubControlServer) SendBondingRequest(ctx context.Context, nodeID string, req controlwire.BondingStateRequestPayload) error {
	_ = ctx
	s.mu.RLock()
	ac, ok := s.conns[nodeID]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("control: agent %s not connected", nodeID)
	}
	return ac.send(controlwire.HubCommand{
		Type:            controlwire.CmdBondingStateRequest,
		BondingStateReq: &req,
	})
}

func (s *hubControlServer) SendAPAction(ctx context.Context, nodeID string, action controlwire.RoamingAPActionPayload) error {
	_ = ctx
	s.mu.RLock()
	ac, ok := s.conns[nodeID]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("control: agent %s not connected", nodeID)
	}
	return ac.send(controlwire.HubCommand{
		Type:            controlwire.CmdRoamingAPAction,
		RoamingAPAction: &action,
	})
}

func (s *hubControlServer) SendGattProbeConfig(ctx context.Context, nodeID string, cfg controlwire.GattProbeConfigPayload) error {
	_ = ctx
	s.mu.RLock()
	ac, ok := s.conns[nodeID]
	s.mu.RUnlock()
	if !ok {
		return nil
	}
	return ac.send(controlwire.HubCommand{
		Type:            controlwire.CmdGattProbeConfig,
		GattProbeConfig: &cfg,
	})
}

func (s *hubControlServer) BroadcastGattProbeConfig(ctx context.Context, cfg controlwire.GattProbeConfigPayload) {
	_ = ctx
	s.mu.RLock()
	targets := make([]*agentConn, 0, len(s.conns))
	for _, ac := range s.conns {
		targets = append(targets, ac)
	}
	s.mu.RUnlock()
	cmd := controlwire.HubCommand{
		Type:            controlwire.CmdGattProbeConfig,
		GattProbeConfig: &cfg,
	}
	for _, ac := range targets {
		_ = ac.send(cmd)
	}
}

func (s *hubControlServer) PushHotkeyConfig(ctx context.Context, nodeID string, escapeHotkey string, slots []domain.HotkeySlot) error {
	_ = ctx
	s.mu.RLock()
	ac, ok := s.conns[nodeID]
	s.mu.RUnlock()
	if !ok {
		return nil
	}
	return ac.send(controlwire.HubCommand{
		Type: controlwire.CmdHotkeyConfig,
		HotkeyConfig: &controlwire.HotkeyConfigPayload{
			EscapeHotkey: escapeHotkey,
			Slots:        slots,
		},
	})
}

func (s *hubControlServer) acceptLoop(ctx context.Context, ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			if s.closed.Load() || ctx.Err() != nil {
				return
			}
			continue
		}
		go s.handleConn(ctx, conn)
	}
}

func (s *hubControlServer) handleConn(ctx context.Context, raw net.Conn) {
	defer raw.Close()
	tlsConn, ok := raw.(*tls.Conn)
	if !ok {
		return
	}
	_ = tlsConn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return
	}
	var pre controlwire.Preamble
	if err := controlwire.ReadJSON(tlsConn, &pre); err != nil {
		return
	}
	_ = tlsConn.SetDeadline(time.Time{})

	switch pre.Kind {
	case controlwire.ConnKindEnroll:
		s.handleEnroll(ctx, tlsConn)
	case controlwire.ConnKindControl:
		s.handleControlStream(ctx, tlsConn)
	default:
		return
	}
}

func (s *hubControlServer) handleEnroll(ctx context.Context, conn *tls.Conn) {
	var req controlwire.EnrollRequest
	if err := controlwire.ReadJSON(conn, &req); err != nil {
		return
	}
	certPEM, caPEM, err := s.ca.EnrollNode(ctx, req.Token, req.NodeID, req.CSRPEM)
	if err != nil {
		_ = controlwire.WriteJSON(conn, controlwire.EnrollResponse{OK: false, Error: err.Error()})
		return
	}
	s.logger.Info("enrolled new agent node", "node_id", req.NodeID, "name", req.Name, "os", req.OSType)
	_ = controlwire.WriteJSON(conn, controlwire.EnrollResponse{
		OK:          true,
		NodeID:      req.NodeID,
		NodeCertPEM: certPEM,
		CACertPEM:   caPEM,
	})
}

func (s *hubControlServer) handleControlStream(ctx context.Context, conn *tls.Conn) {
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		s.logger.Warn("rejected unauthenticated control connection", "remote", conn.RemoteAddr().String())
		return
	}
	type certVerifier interface {
		VerifyPeerCerts(certs []*x509.Certificate) error
	}
	if v, ok := s.ca.(certVerifier); ok {
		if err := v.VerifyPeerCerts(state.PeerCertificates); err != nil {
			s.logger.Warn("rejected invalid client certificate", "remote", conn.RemoteAddr().String(), "err", err)
			return
		}
	} else if len(state.VerifiedChains) == 0 {
		s.logger.Warn("rejected unverified control connection", "remote", conn.RemoteAddr().String())
		return
	}
	leaf := state.PeerCertificates[0]
	verifiedFP := security.CertFingerprint(leaf.Raw)
	verifiedNodeID := leaf.Subject.CommonName

	// First message must be REGISTER_AGENT.
	var first controlwire.AgentMessage
	if err := controlwire.ReadJSON(conn, &first); err != nil || first.Type != controlwire.MsgRegisterAgent || first.Register == nil {
		return
	}
	reg := first.Register
	nodeID := verifiedNodeID
	if nodeID == "" {
		nodeID = reg.NodeID
	}

	ac := &agentConn{nodeID: nodeID, conn: conn}
	s.mu.Lock()
	if prev, ok := s.conns[nodeID]; ok {
		_ = prev.conn.Close()
	}
	s.conns[nodeID] = ac
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		if cur, ok := s.conns[nodeID]; ok && cur == ac {
			delete(s.conns, nodeID)
		}
		s.mu.Unlock()
		_ = s.reg.MarkOffline(context.Background(), nodeID)
		_ = s.coord.HandleNodeOffline(context.Background(), nodeID)
		s.logger.Info("agent disconnected", "node_id", nodeID)
	}()

	node := domain.AgentNode{
		NodeID:           nodeID,
		Name:             reg.Name,
		OSType:           reg.OSType,
		LocationTag:      reg.LocationTag,
		DataPlaneAddrs:   reg.DataPlaneAddrs,
		CertFingerprint:  verifiedFP,
		Endpoints:        reg.Endpoints,
		BluetoothDevices: reg.BluetoothDevices,
		AudioDevices:     reg.AudioDevices,
		BTAdapter:        reg.BTAdapter,
	}
	if err := s.reg.RegisterAgent(ctx, node); err != nil {
		_ = ac.send(controlwire.HubCommand{
			Type:        controlwire.CmdRegisterAck,
			RegisterAck: &controlwire.RegisterAckPayload{Accepted: false, RejectReason: err.Error()},
		})
		return
	}
	s.logger.Info("agent registered", "node_id", nodeID, "name", node.Name, "os", node.OSType, "endpoints", len(node.Endpoints), "addrs", node.DataPlaneAddrs)

	if err := ac.send(controlwire.HubCommand{
		Type: controlwire.CmdRegisterAck,
		RegisterAck: &controlwire.RegisterAckPayload{
			Accepted:    true,
			HubUnixUS:   time.Now().UnixMicro(),
			HeartbeatMS: defaultHeartbeatMS,
		},
	}); err != nil {
		return
	}

	// Push current hotkey and GATT probe configurations upon connection.
	if s.repo != nil {
		if slots, err := s.repo.ListHotkeySlots(ctx); err == nil {
			_ = s.PushHotkeyConfig(ctx, nodeID, s.escapeHotkey, slots)
		}
	}
	s.mu.RLock()
	roamRef := s.roam
	s.mu.RUnlock()
	if roamRef != nil {
		en, iv, idle := roamRef.GetConfig().BLEPolicy.EffectiveGattProbePolicy()
		_ = s.SendGattProbeConfig(ctx, nodeID, controlwire.GattProbeConfigPayload{
			Enabled:     en,
			IntervalMS:  iv,
			IdleWindowS: idle,
		})
	}

	for {
		var msg controlwire.AgentMessage
		if err := controlwire.ReadJSON(conn, &msg); err != nil {
			if !errors.Is(err, context.Canceled) {
				return
			}
			return
		}
		switch msg.Type {
		case controlwire.MsgHeartbeat:
			recvUS := time.Now().UnixMicro()
			if msg.Heartbeat != nil {
				rttUS := int32(0)
				if msg.Heartbeat.SentUnixUS > 0 && recvUS > msg.Heartbeat.SentUnixUS {
					diff := recvUS - msg.Heartbeat.SentUnixUS
					if diff < 10_000_000 {
						rttUS = int32(diff)
					}
				}
				_ = s.reg.RecordHeartbeat(ctx, nodeID, rttUS, msg.Heartbeat.RoutePeerRTTUS)
				_ = ac.send(controlwire.HubCommand{
					Type: controlwire.CmdHeartbeatAck,
					HeartbeatAck: &controlwire.HeartbeatAckPayload{
						EchoSentUnixUS: msg.Heartbeat.SentUnixUS,
						HubRecvUnixUS:  recvUS,
						HubSendUnixUS:  time.Now().UnixMicro(),
					},
				})
			}
		case controlwire.MsgEndpointSync:
			if msg.EndpointSync != nil {
				_ = s.reg.SyncEndpoints(ctx, nodeID, msg.EndpointSync.FullReplace, msg.EndpointSync.Upsert, msg.EndpointSync.RemoveIDs)
				if msg.EndpointSync.HasBTDevices {
					type btUpdater interface {
						UpdateBluetoothDevices(ctx context.Context, nodeID string, devices []domain.BTDeviceInfo) error
					}
					if u, ok := s.reg.(btUpdater); ok {
						_ = u.UpdateBluetoothDevices(ctx, nodeID, msg.EndpointSync.BluetoothDevices)
					}
				}
				if msg.EndpointSync.HasAudioDevices {
					type audioUpdater interface {
						UpdateAudioDevices(ctx context.Context, nodeID string, devices []domain.AudioDeviceInfo) error
					}
					if u, ok := s.reg.(audioUpdater); ok {
						_ = u.UpdateAudioDevices(ctx, nodeID, msg.EndpointSync.AudioDevices)
					}
				}
			}
		case controlwire.MsgHotkeySwitch:
			if msg.HotkeySwitch != nil {
				if _, err := s.coord.HandleHotkeySwitch(ctx, nodeID, msg.HotkeySwitch.SourceEndpointID, msg.HotkeySwitch.TargetSlot); err != nil {
					s.logger.Warn("hotkey switch failed", "node_id", nodeID, "slot", msg.HotkeySwitch.TargetSlot, "err", err)
				}
			}
		case controlwire.MsgRouteAck:
			if msg.RouteAck != nil {
				s.coord.HandleRouteAck(ctx, nodeID, msg.RouteAck.RouteID, msg.RouteAck.Epoch, msg.RouteAck.OK, msg.RouteAck.ActiveAddr, msg.RouteAck.PeerRTTUS, msg.RouteAck.ErrorMsg)
			}
		case controlwire.MsgAPCapability:
			if msg.APCapability != nil {
				type btAdapterUpdater interface {
					UpdateBTAdapter(ctx context.Context, nodeID string, adapter domain.BTAdapterCapability) error
				}
				if u, ok := s.reg.(btAdapterUpdater); ok {
					_ = u.UpdateBTAdapter(ctx, nodeID, msg.APCapability.Adapter)
				}
			}
		case controlwire.MsgAPIdentityResult:
			if msg.IdentityResult != nil {
				s.mu.RLock()
				roam := s.roam
				s.mu.RUnlock()
				if roam != nil {
					roam.HandleIdentityResult(ctx, nodeID, *msg.IdentityResult)
				}
			}
		case controlwire.MsgRoamingRSSIBatch:
			if msg.RSSIBatch != nil && len(msg.RSSIBatch.Items) > 0 {
				s.mu.RLock()
				roam := s.roam
				s.mu.RUnlock()
				if roam != nil {
					obs := make([]roaming.RssiObservation, 0, len(msg.RSSIBatch.Items))
					for _, it := range msg.RSSIBatch.Items {
						ts := time.Now().UTC()
						if it.ObservedUnixMS > 0 {
							ts = time.UnixMilli(it.ObservedUnixMS).UTC()
						}
						hasRSSI := it.HasRSSI || (!it.HasGattQuality && !it.GattProbePaused)
						obs = append(obs, roaming.RssiObservation{
							NodeID:          nodeID,
							DeviceMAC:       it.DeviceMAC,
							RssiDBm:         it.RssiDBm,
							HasRSSI:         hasRSSI,
							GattRTTMS:       it.GattRTTMS,
							GattLossPct:     it.GattLossPct,
							GattProbeCount:  it.GattProbeCount,
							HasGattQuality:  it.HasGattQuality,
							GattProbePaused: it.GattProbePaused,
							Observed:        ts,
						})
					}
					_, _ = roam.IngestRSSI(ctx, obs)
				}
			}
		case controlwire.MsgRoamingBidReport:
			if msg.BidReport != nil {
				s.mu.RLock()
				roam := s.roam
				s.mu.RUnlock()
				if roam != nil {
					roam.HandleBidReport(ctx, nodeID, *msg.BidReport)
				}
			}
		case controlwire.MsgBondingUpload:
			if msg.BondingUpload != nil {
				s.mu.RLock()
				roam := s.roam
				s.mu.RUnlock()
				if roam != nil {
					roam.HandleBondingUpload(ctx, nodeID, *msg.BondingUpload)
				}
			}
		}
	}
}

func (s *hubControlServer) sweepLoop(ctx context.Context) {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cutoff := time.Now().UTC().Add(-staleNodeTimeout)
			for _, n := range s.reg.ListNodes() {
				if n.Status == domain.NodeOnline && n.LastSeenAt.Before(cutoff) {
					s.logger.Warn("marking stale agent offline", "node_id", n.NodeID, "name", n.Name)
					_ = s.reg.MarkOffline(ctx, n.NodeID)
					_ = s.coord.HandleNodeOffline(ctx, n.NodeID)
				}
			}
		}
	}
}

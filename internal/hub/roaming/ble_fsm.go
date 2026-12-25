package roaming

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"antport/internal/controlwire"
	"antport/internal/hub/domain"
)

var (
	ErrAPDispatcherMissing = errors.New("roaming: control plane AP dispatcher unavailable")
	ErrNodeNotFound        = errors.New("roaming: node not found or offline")
	ErrAddrTypeInvalid     = errors.New("roaming: addr_type must be 'random' or 'public'")
	ErrAddrFormatInvalid   = errors.New("roaming: address fails BLE Static Random / Public validation")
)

type blePhase string

const (
	blePhaseConnected     blePhase = "CONNECTED"
	blePhasePreheating    blePhase = "PREHEATING"
	blePhaseDisconnecting blePhase = "DISCONNECTING"
	blePhaseBidding       blePhase = "BIDDING"
	blePhaseCooldown      blePhase = "COOLDOWN"
)

type bleDeviceFSM struct {
	phase         blePhase
	dropSince     time.Time
	cooldownUntil time.Time
	bidFromAP     string
	bids          map[string]int32
	bidTimer      *time.Timer
}

func (m *manager) SetAPDispatcher(disp APDispatcher) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.apDisp = disp
}

// ApplyIdentityToNode validates a Static Random or Public address and dispatches
// CLUSTER_IDENTITY_SET to the target online ant-agent over mTLS control plane.
func (m *manager) ApplyIdentityToNode(ctx context.Context, nodeID string, req IdentityCommandRequest) (controlwire.ClusterIdentitySetPayload, error) {
	addrType := strings.ToLower(strings.TrimSpace(req.AddrType))
	if addrType == "static" || addrType == "static_random" {
		addrType = "random"
	}
	if addrType != "random" && addrType != "public" {
		return controlwire.ClusterIdentitySetPayload{}, ErrAddrTypeInvalid
	}
	addr := domain.NormalizeMAC(req.Addr)
	if addrType == "random" && !domain.IsValidStaticRandomMAC(addr) {
		return controlwire.ClusterIdentitySetPayload{}, fmt.Errorf("%w: %s (Static Random 首字节高位必须为 C/D/E/F)", ErrAddrFormatInvalid, addr)
	}
	if addrType == "public" && !domain.IsValidPublicMAC(addr) {
		return controlwire.ClusterIdentitySetPayload{}, fmt.Errorf("%w: %s (无效的 Public 地址)", ErrAddrFormatInvalid, addr)
	}
	if m.reg == nil {
		return controlwire.ClusterIdentitySetPayload{}, ErrNodeNotFound
	}
	node, ok := m.reg.GetNode(nodeID)
	if !ok || node.Status != domain.NodeOnline {
		return controlwire.ClusterIdentitySetPayload{}, fmt.Errorf("%w: %s", ErrNodeNotFound, nodeID)
	}

	m.mu.RLock()
	disp := m.apDisp
	m.mu.RUnlock()
	if disp == nil {
		return controlwire.ClusterIdentitySetPayload{}, ErrAPDispatcherMissing
	}

	ctrlIdx := req.ControllerIndex
	if ctrlIdx == 0 && node.BTAdapter != nil {
		ctrlIdx = node.BTAdapter.ControllerIndex
	}

	// Reflect APPLYING state immediately on the node's adapter metadata.
	if node.BTAdapter != nil {
		upd := *node.BTAdapter
		upd.LastIdentityStatus = "APPLYING"
		upd.LastIdentityError = ""
		type btAdapterUpdater interface {
			UpdateBTAdapter(ctx context.Context, nodeID string, adapter domain.BTAdapterCapability) error
		}
		if u, ok := m.reg.(btAdapterUpdater); ok {
			_ = u.UpdateBTAdapter(ctx, nodeID, upd)
		}
	}

	cmd := controlwire.ClusterIdentitySetPayload{
		RequestID:       newRequestID(),
		ControllerIndex: ctrlIdx,
		Addr:            addr,
		AddrType:        addrType,
		Persist:         true,
	}
	if err := disp.SendIdentityCommand(ctx, nodeID, cmd); err != nil {
		return controlwire.ClusterIdentitySetPayload{}, err
	}
	m.emit("roaming.identity.dispatched", map[string]any{
		"node_id":    nodeID,
		"request_id": cmd.RequestID,
		"addr":       cmd.Addr,
		"addr_type":  cmd.AddrType,
	})
	return cmd, nil
}

// ApplyClusterIdentity aligns all selected (or all online capable) AP nodes to a single
// cluster BLE address (either Static Random or Anchor Public) to form the Track A AP cluster.
func (m *manager) ApplyClusterIdentity(ctx context.Context, nodeIDs []string, addr, addrType string) (ClusterIdentityResult, error) {
	cfg := m.GetConfig()
	targetType := strings.ToLower(strings.TrimSpace(addrType))
	if targetType == "" {
		targetType = cfg.BLEPolicy.AddrType
	}
	if targetType == "static" || targetType == "static_random" {
		targetType = "random"
	}
	if targetType != "random" && targetType != "public" {
		targetType = "random"
	}
	targetAddr := domain.NormalizeMAC(addr)
	if targetAddr == "" {
		targetAddr = domain.NormalizeMAC(cfg.BLEPolicy.ClusterBLEAddr)
	}
	if targetType == "random" && !domain.IsValidStaticRandomMAC(targetAddr) {
		return ClusterIdentityResult{}, fmt.Errorf("%w: %s (Static Random 首字节高位必须为 C/D/E/F)", ErrAddrFormatInvalid, targetAddr)
	}
	if targetType == "public" && !domain.IsValidPublicMAC(targetAddr) {
		return ClusterIdentityResult{}, fmt.Errorf("%w: %s", ErrAddrFormatInvalid, targetAddr)
	}

	// Persist the chosen cluster address & mode into hub config.
	cfg.BLEPolicy.ClusterBLEAddr = targetAddr
	cfg.BLEPolicy.AddrType = targetType
	if targetType == "public" {
		cfg.BLEPolicy.ResolvedMode = domain.RoamingModeAnchorPublic
		if cfg.BLEPolicy.Mode == domain.RoamingModeStaticRandom {
			cfg.BLEPolicy.Mode = domain.RoamingModeAuto
		}
		if m.reg != nil {
			for _, n := range m.reg.ListNodes() {
				if n.BTAdapter != nil && !n.BTAdapter.CanSetPublicAddr && strings.EqualFold(domain.NormalizeMAC(n.BTAdapter.NativeBDAddr), targetAddr) {
					cfg.BLEPolicy.AnchorNodeID = n.NodeID
					break
				}
			}
		}
	} else {
		cfg.BLEPolicy.ResolvedMode = domain.RoamingModeStaticRandom
		cfg.BLEPolicy.AnchorNodeID = ""
		if cfg.BLEPolicy.Mode == domain.RoamingModeAnchorPublic {
			cfg.BLEPolicy.Mode = domain.RoamingModeAuto
		}
	}
	_, _ = m.UpdateConfig(ctx, cfg)

	res := ClusterIdentityResult{
		ClusterAddr: targetAddr,
		AddrType:    targetType,
		Dispatched:  make([]string, 0),
		Skipped:     make(map[string]string),
	}
	if m.reg == nil {
		return res, ErrNodeNotFound
	}

	want := make(map[string]struct{}, len(nodeIDs))
	for _, id := range nodeIDs {
		if strings.TrimSpace(id) != "" {
			want[strings.TrimSpace(id)] = struct{}{}
		}
	}

	for _, n := range m.reg.ListNodes() {
		if len(want) > 0 {
			if _, ok := want[n.NodeID]; !ok {
				continue
			}
		}
		if n.Status != domain.NodeOnline {
			res.Skipped[n.NodeID] = "节点离线"
			continue
		}
		if n.BTAdapter == nil || !n.BTAdapter.Available {
			res.Skipped[n.NodeID] = "无可用蓝牙适配器"
			continue
		}
		if targetType == "random" && !n.BTAdapter.CanSetStaticAddr {
			res.Skipped[n.NodeID] = "不支持修改 Static Random 地址"
			continue
		}
		if targetType == "public" && !n.BTAdapter.CanSetPublicAddr {
			if strings.EqualFold(domain.NormalizeMAC(n.BTAdapter.NativeBDAddr), targetAddr) {
				res.Skipped[n.NodeID] = "已是锚点节点（原生地址一致）"
			} else {
				res.Skipped[n.NodeID] = "不支持修改 Public 地址"
			}
			continue
		}
		if _, err := m.ApplyIdentityToNode(ctx, n.NodeID, IdentityCommandRequest{
			ControllerIndex: n.BTAdapter.ControllerIndex,
			Addr:            targetAddr,
			AddrType:        targetType,
		}); err != nil {
			res.Skipped[n.NodeID] = err.Error()
			continue
		}
		res.Dispatched = append(res.Dispatched, n.NodeID)
	}
	return res, nil
}

// HandleIdentityResult updates registry adapter metadata and notifies WebUI clients.
func (m *manager) HandleIdentityResult(ctx context.Context, nodeID string, res controlwire.APIdentityResultPayload) {
	cap := res.Adapter
	if res.OK {
		cap.LastIdentityStatus = "OK"
		cap.LastIdentityError = ""
	} else {
		cap.LastIdentityStatus = "FAILED"
		cap.LastIdentityError = res.Error
	}
	cap.UpdatedAt = time.Now().UTC()

	type btAdapterUpdater interface {
		UpdateBTAdapter(ctx context.Context, nodeID string, adapter domain.BTAdapterCapability) error
	}
	if m.reg != nil {
		if u, ok := m.reg.(btAdapterUpdater); ok {
			_ = u.UpdateBTAdapter(ctx, nodeID, cap)
		}
	}
	m.emit("roaming.identity.result", map[string]any{
		"node_id":     nodeID,
		"request_id":  res.RequestID,
		"ok":          res.OK,
		"target_addr": res.TargetAddr,
		"addr_type":   res.AddrType,
		"error":       res.Error,
		"adapter":     cap,
	})
	m.notifyNodeRefresh(nodeID)
}

// RequestAutoSyncBonding automatically asks the AP currently holding a paired roaming device
// to extract its OS pairing info and upload it for encrypted fan-out to all other APs.
func (m *manager) RequestAutoSyncBonding(ctx context.Context, deviceID string) error {
	m.mu.Lock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.Unlock()
		return ErrDeviceNotFound
	}
	disp := m.apDisp
	srcAP := ""
	// Prefer active online AP that currently reports the connected endpoint.
	if ap := findAP(dev.SupportedAPs, dev.ActiveAPNodeID); ap != nil && ap.Online && (ap.EndpointID != "" || ap.Paired) {
		srcAP = ap.NodeID
	}
	if srcAP == "" {
		for _, ap := range dev.SupportedAPs {
			if ap.Online && (ap.EndpointID != "" || ap.Paired) {
				srcAP = ap.NodeID
				break
			}
		}
	}
	if srcAP == "" || disp == nil {
		dev.BondingSyncStatus = "FAILED"
		if disp == nil {
			dev.BondingSyncError = "控制面 AP 指令通道尚未就绪"
		} else {
			dev.BondingSyncError = "未找到当前已连接该设备的在线 AP，无法自动读取配对信息"
		}
		dev.UpdatedAt = time.Now().UTC()
		m.devices[deviceID] = dev.Clone()
		out := dev.Clone()
		m.mu.Unlock()
		if m.repo != nil {
			_ = m.repo.UpsertRoamingDevice(ctx, out)
		}
		m.emit("roaming.device.updated", out)
		return errors.New(out.BondingSyncError)
	}
	clusterMAC := m.cfg.BLEPolicy.ClusterBLEAddr
	devMAC := dev.DeviceMAC
	dev.BondingSyncStatus = "SYNCING"
	dev.BondingSyncError = ""
	dev.UpdatedAt = time.Now().UTC()
	m.devices[deviceID] = dev.Clone()
	out := dev.Clone()
	m.mu.Unlock()

	if m.repo != nil {
		_ = m.repo.UpsertRoamingDevice(ctx, out)
	}
	m.emit("roaming.device.updated", out)

	return disp.SendBondingRequest(ctx, srcAP, controlwire.BondingStateRequestPayload{
		DeviceID:   deviceID,
		DeviceMAC:  devMAC,
		ClusterMAC: clusterMAC,
	})
}

// HandleBondingUpload processes an automatic bonding upload (or failure report) from an AP node.
func (m *manager) HandleBondingUpload(ctx context.Context, nodeID string, payload controlwire.BondingStatePayload) {
	if payload.Error != "" {
		m.mu.Lock()
		if cur, ok := m.devices[payload.DeviceID]; ok {
			cur.BondingSyncStatus = "FAILED"
			cur.BondingSyncError = payload.Error
			cur.UpdatedAt = time.Now().UTC()
			m.devices[payload.DeviceID] = cur.Clone()
			out := cur.Clone()
			m.mu.Unlock()
			if m.repo != nil {
				_ = m.repo.UpsertRoamingDevice(ctx, out)
			}
			m.emit("roaming.device.updated", out)
			return
		}
		m.mu.Unlock()
		return
	}
	if err := m.saveAndSyncBondingInternal(ctx, payload.DeviceID, payload.State, nodeID); err != nil {
		m.logger.Warn("auto bonding fan-out failed", "device_id", payload.DeviceID, "from_node", nodeID, "err", err)
	}
}

// PushCachedBonding re-pushes the already-vaulted bonding context for deviceID to all online APs
// without requiring the original source AP to still hold the pairing locally.
func (m *manager) PushCachedBonding(ctx context.Context, deviceID string) error {
	m.mu.RLock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.RUnlock()
		return ErrDeviceNotFound
	}
	vault := m.vault
	disp := m.apDisp
	aps := append([]domain.RoamingAPState(nil), dev.SupportedAPs...)
	m.mu.RUnlock()

	if m.repo == nil || vault == nil || disp == nil {
		return errors.New("roaming: bonding vault or control plane dispatcher unavailable")
	}
	blob, err := m.repo.GetRoamingBondingState(ctx, deviceID)
	if err != nil {
		return errors.New("中枢加密库中尚无该设备的配对缓存，请先在已连接 AP 上点击「自动同步配对」")
	}
	st, err := vault.Open(blob)
	if err != nil {
		return err
	}
	synced := make(map[string]bool)
	payload := controlwire.BondingStatePayload{DeviceID: deviceID, State: st}
	for _, ap := range aps {
		if !ap.Online {
			continue
		}
		if err := disp.SendBondingSync(ctx, ap.NodeID, payload); err == nil {
			synced[ap.NodeID] = true
		}
	}
	m.mu.Lock()
	cur, ok := m.devices[deviceID]
	if ok {
		for i := range cur.SupportedAPs {
			if synced[cur.SupportedAPs[i].NodeID] {
				cur.SupportedAPs[i].KeySynced = true
			}
		}
		cur.BondingSyncError = ""
		cur.BondingSyncStatus = computeBondingSyncStatus(cur.SupportedAPs)
		cur.UpdatedAt = time.Now().UTC()
		m.devices[deviceID] = cur.Clone()
		dev = cur.Clone()
	}
	m.mu.Unlock()
	if m.repo != nil {
		_ = m.repo.UpsertRoamingDevice(ctx, dev)
	}
	m.emit("roaming.device.updated", dev)
	return nil
}

// pushCachedBondingToAP pushes an already-vaulted pairing context to a newly online AP node.
func (m *manager) pushCachedBondingToAP(ctx context.Context, deviceID, nodeID string) {
	m.mu.RLock()
	vault := m.vault
	disp := m.apDisp
	m.mu.RUnlock()
	if m.repo == nil || vault == nil || disp == nil {
		return
	}
	blob, err := m.repo.GetRoamingBondingState(ctx, deviceID)
	if err != nil {
		return
	}
	st, err := vault.Open(blob)
	if err != nil {
		return
	}
	if err := disp.SendBondingSync(ctx, nodeID, controlwire.BondingStatePayload{
		DeviceID: deviceID,
		State:    st,
	}); err != nil {
		return
	}
	m.mu.Lock()
	cur, ok := m.devices[deviceID]
	if !ok {
		m.mu.Unlock()
		return
	}
	if ap := findAP(cur.SupportedAPs, nodeID); ap != nil {
		ap.KeySynced = true
	}
	cur.BondingSyncStatus = computeBondingSyncStatus(cur.SupportedAPs)
	cur.UpdatedAt = time.Now().UTC()
	m.devices[deviceID] = cur.Clone()
	out := cur.Clone()
	m.mu.Unlock()
	if m.repo != nil {
		_ = m.repo.UpsertRoamingDevice(ctx, out)
	}
	m.emit("roaming.device.updated", out)
}

// SaveAndSyncBondingState encrypts BLE bonding state into the hub vault and pushes it
// to every online AP supporting the roaming device.
func (m *manager) SaveAndSyncBondingState(ctx context.Context, deviceID string, st domain.BondingState) error {
	return m.saveAndSyncBondingInternal(ctx, deviceID, st, "")
}

func (m *manager) saveAndSyncBondingInternal(ctx context.Context, deviceID string, st domain.BondingState, sourceNodeID string) error {
	m.mu.Lock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.Unlock()
		return ErrDeviceNotFound
	}
	if st.ClusterMAC == "" {
		st.ClusterMAC = m.cfg.BLEPolicy.ClusterBLEAddr
	}
	if st.DeviceMAC == "" {
		st.DeviceMAC = dev.DeviceMAC
	}
	if st.AddressType == "" {
		st.AddressType = "random"
	}
	vault := m.vault
	disp := m.apDisp
	m.mu.Unlock()

	if m.repo != nil {
		if vault == nil {
			return errors.New("roaming: bonding vault not initialized")
		}
		blob, err := vault.Seal(st)
		if err != nil {
			return err
		}
		if err := m.repo.SaveRoamingBondingState(ctx, deviceID, blob); err != nil {
			return err
		}
	}

	synced := make(map[string]bool)
	if sourceNodeID != "" {
		synced[sourceNodeID] = true
	}
	if disp != nil {
		payload := controlwire.BondingStatePayload{DeviceID: deviceID, State: st}
		for _, ap := range dev.SupportedAPs {
			if ap.NodeID == sourceNodeID || !ap.Online {
				continue
			}
			if err := disp.SendBondingSync(ctx, ap.NodeID, payload); err == nil {
				synced[ap.NodeID] = true
			}
		}
	}

	m.mu.Lock()
	cur, ok := m.devices[deviceID]
	if ok {
		for i := range cur.SupportedAPs {
			if synced[cur.SupportedAPs[i].NodeID] {
				cur.SupportedAPs[i].KeySynced = true
			}
		}
		if cur.BLEBondingState == nil {
			cur.BLEBondingState = &domain.BLEBondingStateRef{AddrType: st.AddressType}
		}
		cur.BLEBondingState.AddrType = st.AddressType
		cur.BLEBondingState.GATTCacheVersion++
		cur.BondingSyncError = ""
		cur.BondingSyncStatus = computeBondingSyncStatus(cur.SupportedAPs)
		cur.UpdatedAt = time.Now().UTC()
		m.devices[deviceID] = cur.Clone()
		dev = cur.Clone()
	}
	m.mu.Unlock()

	if m.repo != nil {
		_ = m.repo.UpsertRoamingDevice(ctx, dev)
	}
	m.emit("roaming.device.updated", dev)
	return nil
}

func computeBondingSyncStatus(aps []domain.RoamingAPState) string {
	if len(aps) == 0 {
		return ""
	}
	synced := 0
	for _, ap := range aps {
		if ap.KeySynced {
			synced++
		}
	}
	if synced == len(aps) {
		return "SYNCED"
	}
	if synced > 0 {
		return "PARTIAL"
	}
	return "FAILED"
}

// evaluateBLETrigger runs the Track A 5-step BLE handover state machine on active AP RSSI updates.
func (m *manager) evaluateBLETrigger(ctx context.Context, deviceID string, now time.Time) {
	m.mu.Lock()
	dev, ok := m.devices[deviceID]
	if !ok || dev.RoamingTrack != domain.RoamingTrackBLE || dev.ActiveAPNodeID == "" {
		m.mu.Unlock()
		return
	}
	fsm := m.bleFSM[deviceID]
	if fsm == nil {
		fsm = &bleDeviceFSM{phase: blePhaseConnected}
		m.bleFSM[deviceID] = fsm
	}
	if fsm.phase == blePhaseCooldown && now.After(fsm.cooldownUntil) {
		fsm.phase = blePhaseConnected
	}
	if fsm.phase != blePhaseConnected {
		m.mu.Unlock()
		return
	}
	activeAP := findAP(dev.SupportedAPs, dev.ActiveAPNodeID)
	if activeAP == nil || !activeAP.HasRSSI {
		m.mu.Unlock()
		return
	}

	threshold := m.cfg.BLEPolicy.RSSIDropThresholdDBm
	hold := time.Duration(m.cfg.BLEPolicy.DropHoldSeconds) * time.Second
	if activeAP.FilteredRssiDBm >= threshold {
		fsm.dropSince = time.Time{}
		m.mu.Unlock()
		return
	}
	if fsm.dropSince.IsZero() {
		fsm.dropSince = now
		m.mu.Unlock()
		return
	}
	if now.Sub(fsm.dropSince) < hold {
		m.mu.Unlock()
		return
	}

	// Trigger Step 2 (Preheat neighbor APs) -> Step 3 (Disconnect & Block) -> Step 4 (Bidding window).
	neighbors := m.neighborAPsLocked(dev, dev.ActiveAPNodeID)
	if len(neighbors) == 0 {
		m.mu.Unlock()
		return
	}
	fromAP := dev.ActiveAPNodeID
	mac := dev.DeviceMAC
	addrType := inferPeripheralAddrType(dev)
	blockSec := m.cfg.BLEPolicy.BlockCooldownSeconds
	bidWin := time.Duration(m.cfg.BLEPolicy.BidWindowMS) * time.Millisecond
	if bidWin <= 0 {
		bidWin = 100 * time.Millisecond
	}
	disp := m.apDisp
	fsm.dropSince = time.Time{}
	fsm.phase = blePhaseBidding
	fsm.bidFromAP = fromAP
	fsm.bids = make(map[string]int32)
	if fsm.bidTimer != nil {
		fsm.bidTimer.Stop()
	}
	fsm.bidTimer = time.AfterFunc(bidWin, func() {
		m.finalizeBLEBid(context.Background(), deviceID)
	})
	m.mu.Unlock()

	if disp != nil {
		// Step 2: Preheat neighbor scans.
		for _, nID := range neighbors {
			_ = disp.SendAPAction(ctx, nID, controlwire.RoamingAPActionPayload{
				Action:         "PREHEAT_SCAN",
				DeviceID:       deviceID,
				DeviceMAC:      mac,
				AddrType:       addrType,
				ScanDurationMS: int(bidWin.Milliseconds()) + 2000,
			})
		}
		// Step 3: Disconnect & temporary anti-bounce block on old AP.
		_ = disp.SendAPAction(ctx, fromAP, controlwire.RoamingAPActionPayload{
			Action:       "DISCONNECT_AND_BLOCK",
			DeviceID:     deviceID,
			DeviceMAC:    mac,
			AddrType:     addrType,
			BlockSeconds: blockSec,
		})
	}
	m.emit("roaming.handover.started", map[string]any{
		"device_id":       deviceID,
		"device_mac":      mac,
		"device_name":     dev.Name,
		"from_ap_node_id": fromAP,
		"reason":          "ble_rssi_bidding",
	})
}

// HandleBidReport collects candidate AP first-packet RSSI bids during the Track A bid window.
func (m *manager) HandleBidReport(ctx context.Context, nodeID string, rep controlwire.RoamingBidReportPayload) {
	_ = ctx
	m.mu.Lock()
	defer m.mu.Unlock()
	deviceID := rep.DeviceID
	if _, exists := m.devices[deviceID]; !exists && rep.DeviceMAC != "" {
		if resolved, ok := m.resolveDeviceIDByMACLocked(domain.NormalizeMAC(rep.DeviceMAC)); ok {
			deviceID = resolved
		}
	}
	fsm := m.bleFSM[deviceID]
	if fsm == nil || fsm.phase != blePhaseBidding || nodeID == fsm.bidFromAP {
		return
	}
	if prev, exists := fsm.bids[nodeID]; !exists || rep.RssiDBm > prev {
		fsm.bids[nodeID] = rep.RssiDBm
	}
}

func (m *manager) finalizeBLEBid(ctx context.Context, deviceID string) {
	m.mu.Lock()
	fsm := m.bleFSM[deviceID]
	dev, ok := m.devices[deviceID]
	if !ok || fsm == nil || fsm.phase != blePhaseBidding {
		m.mu.Unlock()
		return
	}
	fromAP := fsm.bidFromAP
	bestAP := ""
	bestRSSI := int32(-999)
	for apID, rssi := range fsm.bids {
		if rssi > bestRSSI {
			bestRSSI = rssi
			bestAP = apID
		}
	}
	mac := dev.DeviceMAC
	addrType := inferPeripheralAddrType(dev)
	cooldown := time.Duration(m.cfg.BLEPolicy.RoamCooldownSeconds) * time.Second
	if cooldown <= 0 {
		cooldown = 15 * time.Second
	}
	disp := m.apDisp
	if bestAP == "" {
		fsm.phase = blePhaseConnected
		fsm.bids = nil
		m.mu.Unlock()
		// Fallback: unblock old AP immediately when no candidate won the bid window.
		if disp != nil {
			_ = disp.SendAPAction(ctx, fromAP, controlwire.RoamingAPActionPayload{
				Action:    "UNBLOCK",
				DeviceID:  deviceID,
				DeviceMAC: mac,
				AddrType:  addrType,
			})
		}
		m.emit("roaming.handover.fallback", map[string]any{
			"device_id":       deviceID,
			"from_ap_node_id": fromAP,
			"reason":          "no_candidate_bids",
		})
		return
	}
	fsm.phase = blePhaseCooldown
	fsm.cooldownUntil = time.Now().Add(cooldown)
	fsm.bids = nil
	m.mu.Unlock()

	if disp != nil {
		// Step 4->5: winner connects with low-latency HID interval (7.5~15ms).
		_ = disp.SendAPAction(ctx, bestAP, controlwire.RoamingAPActionPayload{
			Action:          "CONNECT_DEVICE",
			DeviceID:        deviceID,
			DeviceMAC:       mac,
			AddrType:        addrType,
			ConnIntervalMin: 6,
			ConnIntervalMax: 12,
		})
	}
	if _, err := m.HandoverDevice(ctx, deviceID, bestAP, fmt.Sprintf("ble_bid_winner(%ddBm)", bestRSSI)); err != nil {
		m.logger.Warn("BLE bid winner handover deferred", "device_id", deviceID, "winner", bestAP, "err", err)
	}
}

func (m *manager) neighborAPsLocked(dev domain.RoamingDevice, activeAP string) []string {
	supported := make(map[string]bool, len(dev.SupportedAPs))
	for _, ap := range dev.SupportedAPs {
		if ap.NodeID != activeAP && (ap.Online || dev.Simulated) {
			supported[ap.NodeID] = true
		}
	}
	var out []string
	if topo, ok := m.cfg.RoomTopology[activeAP]; ok && len(topo) > 0 {
		for _, nid := range topo {
			if supported[nid] {
				out = append(out, nid)
			}
		}
	}
	if len(out) == 0 {
		for nid := range supported {
			out = append(out, nid)
		}
	}
	return out
}

func inferPeripheralAddrType(dev domain.RoamingDevice) string {
	if dev.BLEBondingState != nil && strings.TrimSpace(dev.BLEBondingState.AddrType) != "" {
		switch strings.ToLower(strings.TrimSpace(dev.BLEBondingState.AddrType)) {
		case "random", "static", "static_random":
			return "random"
		case "public":
			return "public"
		}
	}
	if domain.IsValidStaticRandomMAC(dev.DeviceMAC) {
		return "random"
	}
	return "public"
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

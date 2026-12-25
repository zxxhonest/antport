package roaming

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"antport/internal/controlwire"
	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
	"antport/internal/hub/router"
	"antport/internal/hub/store"
)

var (
	ErrInvalidMAC          = errors.New("roaming: invalid bluetooth MAC address")
	ErrDeviceNotFound      = errors.New("roaming: roaming device not found")
	ErrAPNotSupported      = errors.New("roaming: target AP is not in device supported_aps")
	ErrAPEndpointMissing   = errors.New("roaming: active AP has no connected endpoint for this device")
	ErrConsumerNodeOffline = errors.New("roaming: target consumer terminal is offline or not found")
	ErrHandoverNotReady    = errors.New("roaming: target AP is not connected to this physical device yet (kernel RF handover lands in M3.2/M3.3)")
)

type manager struct {
	mu            sync.RWMutex
	reg           registry.Registry
	repo          store.Repository
	coord         router.Coordinator
	onEvent       EventSink
	onNodeRefresh NodeRefreshSink
	logger        *slog.Logger

	cfg          domain.RoamingClusterConfig
	devices      map[string]domain.RoamingDevice
	localEpochs      map[string]uint16
	handoverInFlight map[string]string
	lastRSSIEmit     time.Time

	apDisp APDispatcher
	vault  *BondingVault
	bleFSM map[string]*bleDeviceFSM
}

// Options configures the roaming Orchestrator instance.
type Options struct {
	Registry      registry.Registry
	Repo          store.Repository
	Coordinator   router.Coordinator
	APDispatcher  APDispatcher
	Vault         *BondingVault
	OnEvent       EventSink
	OnNodeRefresh NodeRefreshSink
	Logger        *slog.Logger
}

// NewManager creates an M3.1+ roaming Orchestrator backed by Repository and Coordinator.
func NewManager(opts Options) Orchestrator {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	vault := opts.Vault
	if vault == nil {
		vault, _ = NewBondingVault("")
	}
	m := &manager{
		reg:           opts.Registry,
		repo:          opts.Repo,
		coord:         opts.Coordinator,
		apDisp:        opts.APDispatcher,
		vault:         vault,
		onEvent:       opts.OnEvent,
		onNodeRefresh: opts.OnNodeRefresh,
		logger:        logger,
		cfg:           domain.DefaultRoamingClusterConfig(),
		devices:          make(map[string]domain.RoamingDevice),
		localEpochs:      make(map[string]uint16),
		handoverInFlight: make(map[string]string),
		bleFSM:           make(map[string]*bleDeviceFSM),
	}

	if m.repo != nil {
		if savedCfg, err := m.repo.GetRoamingConfig(context.Background()); err == nil {
			m.cfg = normalizeClusterConfig(savedCfg)
		} else {
			_ = m.repo.SaveRoamingConfig(context.Background(), m.cfg)
		}
		if savedDevs, err := m.repo.ListRoamingDevices(context.Background()); err == nil {
			for _, dev := range savedDevs {
				// On Hub restart, sync AP online states against restored registry nodes.
				m.refreshDeviceAPOnlineLocked(&dev)
				// Remote routes restart SUSPENDED in Coordinator; reflect that honestly.
				for i := range dev.ConsumerBindings {
					if dev.ConsumerBindings[i].RouteID > 0 {
						dev.ConsumerBindings[i].Status = string(domain.RouteSuspended)
					}
					if dev.ConsumerBindings[i].Epoch > m.localEpochs[dev.DeviceID] {
						m.localEpochs[dev.DeviceID] = dev.ConsumerBindings[i].Epoch
					}
				}
				m.devices[dev.DeviceID] = dev.Clone()
			}
		}
	}
	return m
}

func (m *manager) GetConfig() domain.RoamingClusterConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneConfig(m.cfg)
}

func (m *manager) UpdateConfig(ctx context.Context, cfg domain.RoamingClusterConfig) (domain.RoamingClusterConfig, error) {
	m.mu.Lock()
	// Preserve existing generated cluster MAC if caller leaves it blank.
	if strings.TrimSpace(cfg.BLEPolicy.ClusterBLEAddr) == "" {
		cfg.BLEPolicy.ClusterBLEAddr = m.cfg.BLEPolicy.ClusterBLEAddr
	}
	norm := normalizeClusterConfig(cfg)
	m.cfg = norm
	m.mu.Unlock()

	if m.repo != nil {
		if err := m.repo.SaveRoamingConfig(ctx, norm); err != nil {
			return domain.RoamingClusterConfig{}, err
		}
	}
	m.emit("roaming.config.updated", norm)
	type gattConfigBroadcaster interface {
		BroadcastGattProbeConfig(ctx context.Context, cfg controlwire.GattProbeConfigPayload)
	}
	if b, ok := m.apDisp.(gattConfigBroadcaster); ok {
		en, iv, idle := norm.BLEPolicy.EffectiveGattProbePolicy()
		b.BroadcastGattProbeConfig(ctx, controlwire.GattProbeConfigPayload{
			Enabled:     en,
			IntervalMS:  iv,
			IdleWindowS: idle,
		})
	}
	return cloneConfig(norm), nil
}

func (m *manager) ListDevices() []domain.RoamingDevice {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]domain.RoamingDevice, 0, len(m.devices))
	for _, dev := range m.devices {
		out = append(out, dev.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name == out[j].Name {
			return out[i].DeviceID < out[j].DeviceID
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (m *manager) GetDevice(deviceID string) (domain.RoamingDevice, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	dev, ok := m.devices[deviceID]
	if !ok {
		return domain.RoamingDevice{}, false
	}
	return dev.Clone(), true
}

func (m *manager) RoamingMACSet() map[string]struct{} {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.devices) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(m.devices))
	for _, dev := range m.devices {
		if dev.DeviceMAC != "" {
			set[domain.NormalizeMAC(dev.DeviceMAC)] = struct{}{}
		}
	}
	return set
}

func (m *manager) OnboardDevice(ctx context.Context, req OnboardRequest) (domain.RoamingDevice, error) {
	mac := domain.NormalizeMAC(req.DeviceMAC)
	if !isValidMAC(mac) {
		return domain.RoamingDevice{}, fmt.Errorf("%w: %q", ErrInvalidMAC, req.DeviceMAC)
	}
	now := time.Now().UTC()

	// Collect current nodes from registry without holding m.mu.
	var allNodes []domain.AgentNode
	if m.reg != nil {
		allNodes = m.reg.ListNodes()
	}
	nodeByID := make(map[string]domain.AgentNode, len(allNodes))
	matchedByNode := make(map[string]matchedPeripheral)
	var discoveredName, discoveredCategory string
	var discoveredVID, discoveredPID, discoveredSerial string
	var discoveredMedia domain.MediaType
	var affectedNodeIDs []string

	for _, n := range allNodes {
		nodeByID[n.NodeID] = n
		if mp, ok := findMatchingPeripheral(n, mac); ok {
			matchedByNode[n.NodeID] = mp
			affectedNodeIDs = append(affectedNodeIDs, n.NodeID)
			if discoveredName == "" {
				discoveredName = mp.Name
			}
			if discoveredCategory == "" {
				discoveredCategory = mp.Category
			}
			if discoveredMedia == "" {
				discoveredMedia = mp.MediaType
			}
			if discoveredVID == "" {
				discoveredVID = mp.VendorID
			}
			if discoveredPID == "" {
				discoveredPID = mp.ProductID
			}
			if discoveredSerial == "" {
				discoveredSerial = mp.SerialNumber
			}
		}
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = discoveredName
	}
	if name == "" {
		name = mac
	}

	deviceID, idSource, modelKey := domain.ComputeStableDeviceID(mac, discoveredVID, discoveredPID, discoveredSerial, name)
	// Collision guard: if two identical VID:PID peripherals (without unique serial numbers) are
	// simultaneously connected with different MACs, disambiguate the second unit by MAC.
	if idSource == "pnp" {
		m.mu.RLock()
		if ex, exists := m.devices[deviceID]; exists && ex.DeviceMAC != mac && isMACConnectedAnywhere(allNodes, ex.DeviceMAC) {
			deviceID = domain.RoamingDeviceIDForMAC(mac)
			idSource = "mac"
		}
		m.mu.RUnlock()
	}

	category := strings.ToLower(strings.TrimSpace(req.Category))
	if category == "" {
		category = discoveredCategory
	}
	if category == "" {
		category = "keyboard"
	}

	mediaType := req.MediaType
	if mediaType == "" {
		mediaType = discoveredMedia
	}
	if mediaType == "" {
		mediaType = inferMediaType(category)
	}

	track := req.Track
	if track != domain.RoamingTrackBLE && track != domain.RoamingTrackClassic {
		if mediaType == domain.MediaAudio {
			track = domain.RoamingTrackClassic
		} else {
			track = domain.RoamingTrackBLE
		}
	}

	// Build AP candidate list: user selection (plus any node currently holding the live device), or all nodes.
	apIDSet := make(map[string]struct{})
	apIDs := make([]string, 0)
	addAP := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, exists := apIDSet[id]; exists {
			return
		}
		apIDSet[id] = struct{}{}
		apIDs = append(apIDs, id)
	}
	if len(req.APNodeIDs) > 0 {
		for _, id := range req.APNodeIDs {
			addAP(id)
		}
		for id := range matchedByNode {
			addAP(id)
		}
	} else {
		for _, n := range allNodes {
			addAP(n.NodeID)
		}
	}
	if req.ActiveAPNodeID != "" {
		addAP(req.ActiveAPNodeID)
	}

	// Pick initial active AP.
	activeAP := strings.TrimSpace(req.ActiveAPNodeID)
	if activeAP == "" {
		// Prefer an online node that currently has the physical peripheral connected.
		for _, id := range apIDs {
			if n, ok := nodeByID[id]; ok && n.Status == domain.NodeOnline {
				if mp, has := matchedByNode[id]; has && mp.Connected {
					activeAP = id
					break
				}
			}
		}
	}
	if activeAP == "" {
		// Fallback to any online node in the list.
		for _, id := range apIDs {
			if n, ok := nodeByID[id]; ok && n.Status == domain.NodeOnline {
				activeAP = id
				break
			}
		}
	}
	if activeAP == "" && len(apIDs) > 0 {
		activeAP = apIDs[0]
	}

	simulated := req.Simulated
	if !simulated && len(matchedByNode) == 0 {
		// Caller onboarded a MAC that is not reported by any node; honor explicit flag only.
		simulated = false
	}

	// Check whether the hub vault already holds a synced BLE bonding key for this device
	// ONLY when the MAC matches (re-pairing with a new MAC generates a new LTK).
	var cachedBonding domain.BondingState
	hasCachedBonding := false
	if track == domain.RoamingTrackBLE && m.repo != nil && m.vault != nil {
		if blob, err := m.repo.GetRoamingBondingState(ctx, deviceID); err == nil && len(blob) > 0 {
			if st, oerr := m.vault.Open(blob); oerr == nil && (st.LTKHex != "" || st.IRKHex != "") {
				if st.DeviceMAC == "" || domain.NormalizeMAC(st.DeviceMAC) == mac {
					cachedBonding = st
					hasCachedBonding = true
				}
			}
		}
	}

	m.mu.Lock()
	existing, existed := m.devices[deviceID]
	existingAPs := make(map[string]domain.RoamingAPState)
	if existed {
		for _, ap := range existing.SupportedAPs {
			existingAPs[ap.NodeID] = ap
		}
	}

	supportedAPs := make([]domain.RoamingAPState, 0, len(apIDs))
	var standbyAP string
	sampleRSSIs := []int32{-54, -70, -84, -89, -92}
	sampleIdx := 0

	for _, id := range apIDs {
		node, hasNode := nodeByID[id]
		prev, hasPrev := existingAPs[id]
		mp, hasMP := matchedByNode[id]

		ap := domain.RoamingAPState{
			NodeID:      id,
			NodeName:    id,
			Online:      false,
			KeySynced:   hasPrev && prev.KeySynced,
			Paired:      hasPrev && prev.Paired,
			EndpointID:  prev.EndpointID,
			RssiDBm:     prev.RssiDBm,
			FilteredRssiDBm: prev.FilteredRssiDBm,
			HasRSSI:     prev.HasRSSI,
			LastSeenAt:  prev.LastSeenAt,
		}
		if hasNode {
			ap.NodeName = node.Name
			ap.OSType = node.OSType
			ap.LocationTag = node.LocationTag
			ap.Online = node.Status == domain.NodeOnline
		}
		if hasMP {
			ap.Paired = mp.Paired || mp.Connected
			ap.EndpointID = mp.EndpointID
			t := now
			ap.LastSeenAt = &t
		}
		if track == domain.RoamingTrackBLE && (simulated || hasCachedBonding) {
			ap.KeySynced = true
			if simulated {
				ap.Paired = true
			}
		} else if simulated {
			ap.Paired = true
		}
		if simulated && !ap.HasRSSI {
			rssi := sampleRSSIs[minInt(sampleIdx, len(sampleRSSIs)-1)]
			sampleIdx++
			ap.RssiDBm = rssi
			ap.FilteredRssiDBm = rssi
			ap.HasRSSI = true
			t := now
			ap.LastSeenAt = &t
		}

		if id == activeAP {
			ap.Role = domain.RoamingAPActive
			if !ap.Online && hasNode && !simulated {
				ap.Role = domain.RoamingAPOffline
			}
		} else if !ap.Online && hasNode && !simulated {
			ap.Role = domain.RoamingAPOffline
		} else if track == domain.RoamingTrackClassic && req.Capabilities.Multipoint && standbyAP == "" {
			ap.Role = domain.RoamingAPStandby
			standbyAP = id
		} else {
			ap.Role = domain.RoamingAPReady
		}
		supportedAPs = append(supportedAPs, ap)
	}

	devState := domain.RoamingStateStandby
	if activeAP != "" {
		if simulated {
			devState = domain.RoamingStateConnected
		} else if mp, ok := matchedByNode[activeAP]; ok && mp.Connected {
			devState = domain.RoamingStateConnected
		}
	}

	dev := domain.RoamingDevice{
		DeviceID:         deviceID,
		IDSource:         idSource,
		ModelKey:         modelKey,
		VendorID:         domain.NormalizeUSBHexID(discoveredVID),
		ProductID:        domain.NormalizeUSBHexID(discoveredPID),
		SerialNumber:     domain.NormalizeSerialNumber(discoveredSerial),
		DeviceMAC:        mac,
		Name:             name,
		Category:         category,
		MediaType:        mediaType,
		RoamingTrack:     track,
		State:            devState,
		ActiveAPNodeID:   activeAP,
		StandbyAPNodeID:  standbyAP,
		SupportedAPs:     supportedAPs,
		ConsumerBindings: []domain.RoamingConsumerBinding{},
		Capabilities:     req.Capabilities,
		Simulated:        simulated,
		UpdatedAt:        now,
	}
	if existed {
		dev.ConsumerBindings = existing.ConsumerBindings
		dev.LastHandoverAt = existing.LastHandoverAt
	}
	if track == domain.RoamingTrackBLE {
		// Do NOT copy m.cfg.BLEPolicy.AddrType (the AP cluster's address type) into the peripheral's
		// bonding state; preserve an already-learned peripheral address type or leave empty until synced/discovered.
		addrType := ""
		cacheVer := 1
		if existed && existing.BLEBondingState != nil {
			addrType = existing.BLEBondingState.AddrType
			cacheVer = existing.BLEBondingState.GATTCacheVersion
		}
		if addrType == "" && hasCachedBonding && cachedBonding.AddressType != "" {
			addrType = cachedBonding.AddressType
		}
		dev.BLEBondingState = &domain.BLEBondingStateRef{
			AddrType:         addrType,
			LTKEncryptedRef:  fmt.Sprintf("vault://keys/%s/ltk", deviceID),
			IRKEncryptedRef:  fmt.Sprintf("vault://keys/%s/irk", deviceID),
			GATTCacheVersion: cacheVer,
		}
		if hasCachedBonding {
			dev.BondingSyncStatus = computeBondingSyncStatus(supportedAPs)
			dev.BondingSyncError = ""
		}
	}

	m.devices[deviceID] = dev.Clone()
	m.mu.Unlock()

	if m.repo != nil {
		if err := m.repo.UpsertRoamingDevice(ctx, dev); err != nil {
			return domain.RoamingDevice{}, err
		}
	}
	m.emit("roaming.device.updated", dev)
	for _, nid := range affectedNodeIDs {
		m.notifyNodeRefresh(nid)
	}
	// Automatically pull pairing info from whichever AP currently holds this device
	// and fan it out to all other APs — skip when the vault already holds a synced key.
	if !dev.Simulated && dev.RoamingTrack == domain.RoamingTrackBLE && m.apDisp != nil && !hasCachedBonding {
		did := dev.DeviceID
		go func() {
			_ = m.RequestAutoSyncBonding(context.Background(), did)
		}()
	}
	return dev, nil
}

func (m *manager) AssignConsumer(ctx context.Context, deviceID string, req AssignConsumerRequest) (domain.RoamingDevice, error) {
	action := strings.ToLower(strings.TrimSpace(req.Action))
	consumerID := strings.TrimSpace(req.ConsumerNodeID)

	if action == "release" || (action == "" && (consumerID == "" || strings.EqualFold(consumerID, "NONE") || strings.EqualFold(consumerID, "UNASSIGNED") || strings.EqualFold(consumerID, "RELEASE"))) {
		return m.releaseAllConsumers(ctx, deviceID)
	}
	if action == "remove" {
		return m.removeSingleConsumer(ctx, deviceID, consumerID)
	}
	if action == "set_mode" {
		return m.updateShareMode(ctx, deviceID, consumerID, req.ShareMode)
	}

	shareMode := req.ShareMode
	if shareMode != domain.ShareMirror && shareMode != domain.ShareExclusive {
		shareMode = domain.ShareExclusive
	}

	// Snapshot device state.
	m.mu.RLock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.RUnlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	dev = dev.Clone()
	m.mu.RUnlock()

	if m.reg == nil {
		return domain.RoamingDevice{}, ErrConsumerNodeOffline
	}
	consumerNode, ok := m.reg.GetNode(consumerID)
	if !ok || consumerNode.Status != domain.NodeOnline {
		return domain.RoamingDevice{}, fmt.Errorf("%w: %s", ErrConsumerNodeOffline, consumerID)
	}

	activeAP := findAP(dev.SupportedAPs, dev.ActiveAPNodeID)
	if activeAP == nil {
		return domain.RoamingDevice{}, ErrAPEndpointMissing
	}

	isSelfConsume := consumerID == dev.ActiveAPNodeID
	useRemoteRoute := !dev.Simulated && !isSelfConsume

	if useRemoteRoute {
		if !activeAP.Online || activeAP.EndpointID == "" {
			return domain.RoamingDevice{}, fmt.Errorf("%w: ap=%s", ErrAPEndpointMissing, dev.ActiveAPNodeID)
		}
		if _, epOK := m.reg.GetEndpoint(activeAP.EndpointID); !epOK {
			return domain.RoamingDevice{}, fmt.Errorf("%w: endpoint=%s", ErrAPEndpointMissing, activeAP.EndpointID)
		}
	}

	// Decide which existing bindings must be stopped before adding/updating the requested consumer.
	var toStop []domain.RoamingConsumerBinding
	keptBindings := make([]domain.RoamingConsumerBinding, 0, len(dev.ConsumerBindings))
	for _, b := range dev.ConsumerBindings {
		if shareMode == domain.ShareExclusive {
			toStop = append(toStop, b)
			continue
		}
		// In MIRROR mode, stop any prior EXCLUSIVE binding or duplicate binding for the same consumer.
		if b.ShareMode == domain.ShareExclusive || b.ConsumerNodeID == consumerID {
			toStop = append(toStop, b)
			continue
		}
		keptBindings = append(keptBindings, b)
	}

	for _, old := range toStop {
		if old.RouteID > 0 && m.coord != nil {
			_ = m.coord.DeleteRoute(ctx, old.RouteID)
		}
	}

	profile := req.ModifierProfile
	if profile == "" {
		if apNode, ok := m.reg.GetNode(dev.ActiveAPNodeID); ok && apNode.OSType == domain.OSDarwin && consumerNode.OSType != domain.OSDarwin {
			profile = domain.ModifierMacSwapCmdCtrl
		} else {
			profile = domain.ModifierRaw
		}
	}

	var newBinding domain.RoamingConsumerBinding
	if useRemoteRoute && m.coord != nil {
		rt, err := m.coord.CreateRoute(ctx, router.CreateRouteInput{
			SourceRef:       activeAP.EndpointID,
			TargetNodeID:    consumerID,
			ShareMode:       shareMode,
			ModifierProfile: profile,
		})
		if err != nil {
			// Persist stopped bindings so UI stays consistent if remote creation failed.
			m.replaceBindings(ctx, deviceID, keptBindings)
			return domain.RoamingDevice{}, err
		}
		newBinding = domain.RoamingConsumerBinding{
			RouteID:          rt.RouteID,
			Epoch:            rt.Epoch,
			ConsumerNodeID:   consumerNode.NodeID,
			ConsumerNodeName: consumerNode.Name,
			ConsumerOS:       consumerNode.OSType,
			ShareMode:        rt.ShareMode,
			ModifierProfile:  rt.ModifierProfile,
			Status:           string(rt.Status),
			PeerRTTUS:        rt.PeerRTTUS,
		}
	} else {
		epoch := m.nextLocalEpoch(deviceID)
		status := "LOCAL"
		if dev.Simulated {
			status = "SIMULATED"
		}
		newBinding = domain.RoamingConsumerBinding{
			RouteID:          0,
			Epoch:            epoch,
			ConsumerNodeID:   consumerNode.NodeID,
			ConsumerNodeName: consumerNode.Name,
			ConsumerOS:       consumerNode.OSType,
			ShareMode:        shareMode,
			ModifierProfile:  profile,
			Status:           status,
		}
	}

	keptBindings = append(keptBindings, newBinding)
	updated, err := m.replaceBindings(ctx, deviceID, keptBindings)
	if err != nil {
		return domain.RoamingDevice{}, err
	}
	return updated, nil
}

func (m *manager) releaseAllConsumers(ctx context.Context, deviceID string) (domain.RoamingDevice, error) {
	m.mu.RLock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.RUnlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	old := append([]domain.RoamingConsumerBinding(nil), dev.ConsumerBindings...)
	m.mu.RUnlock()

	for _, b := range old {
		if b.RouteID > 0 && m.coord != nil {
			_ = m.coord.DeleteRoute(ctx, b.RouteID)
		}
	}
	return m.replaceBindings(ctx, deviceID, []domain.RoamingConsumerBinding{})
}

func (m *manager) removeSingleConsumer(ctx context.Context, deviceID, consumerNodeID string) (domain.RoamingDevice, error) {
	m.mu.RLock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.RUnlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	var toStop []domain.RoamingConsumerBinding
	kept := make([]domain.RoamingConsumerBinding, 0, len(dev.ConsumerBindings))
	for _, b := range dev.ConsumerBindings {
		if b.ConsumerNodeID == consumerNodeID {
			toStop = append(toStop, b)
		} else {
			kept = append(kept, b)
		}
	}
	m.mu.RUnlock()

	for _, b := range toStop {
		if b.RouteID > 0 && m.coord != nil {
			_ = m.coord.DeleteRoute(ctx, b.RouteID)
		}
	}
	return m.replaceBindings(ctx, deviceID, kept)
}

func (m *manager) updateShareMode(ctx context.Context, deviceID, preferredConsumerID string, mode domain.ShareMode) (domain.RoamingDevice, error) {
	if mode != domain.ShareMirror && mode != domain.ShareExclusive {
		return domain.RoamingDevice{}, errors.New("roaming: share_mode must be EXCLUSIVE or MIRROR")
	}
	m.mu.RLock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.RUnlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	dev = dev.Clone()
	m.mu.RUnlock()

	if len(dev.ConsumerBindings) == 0 {
		return dev, nil
	}

	if mode == domain.ShareExclusive {
		keep := dev.ConsumerBindings[0]
		if preferredConsumerID != "" {
			for _, b := range dev.ConsumerBindings {
				if b.ConsumerNodeID == preferredConsumerID {
					keep = b
					break
				}
			}
		}
		return m.AssignConsumer(ctx, deviceID, AssignConsumerRequest{
			ConsumerNodeID:  keep.ConsumerNodeID,
			ShareMode:       domain.ShareExclusive,
			ModifierProfile: keep.ModifierProfile,
		})
	}

	// Switching from EXCLUSIVE -> MIRROR: re-create existing bindings under MIRROR mode so fan-out is enabled.
	bindings := append([]domain.RoamingConsumerBinding(nil), dev.ConsumerBindings...)
	for _, b := range bindings {
		if b.RouteID > 0 && m.coord != nil {
			_ = m.coord.DeleteRoute(ctx, b.RouteID)
		}
	}
	if _, err := m.replaceBindings(ctx, deviceID, []domain.RoamingConsumerBinding{}); err != nil {
		return domain.RoamingDevice{}, err
	}
	var last domain.RoamingDevice
	var err error
	for _, b := range bindings {
		last, err = m.AssignConsumer(ctx, deviceID, AssignConsumerRequest{
			ConsumerNodeID:  b.ConsumerNodeID,
			ShareMode:       domain.ShareMirror,
			ModifierProfile: b.ModifierProfile,
		})
		if err != nil {
			return domain.RoamingDevice{}, err
		}
	}
	return last, nil
}

func (m *manager) HandoverDevice(ctx context.Context, deviceID string, targetAPNodeID string, reason string) (domain.RoamingDevice, error) {
	if reason == "" {
		reason = "manual"
	}
	m.mu.RLock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.RUnlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	dev = dev.Clone()
	m.mu.RUnlock()

	targetAP := findAP(dev.SupportedAPs, targetAPNodeID)
	if targetAP == nil {
		return domain.RoamingDevice{}, fmt.Errorf("%w: %s", ErrAPNotSupported, targetAPNodeID)
	}
	if dev.ActiveAPNodeID == targetAPNodeID {
		return dev, nil
	}
	if !targetAP.Online && !dev.Simulated {
		return domain.RoamingDevice{}, fmt.Errorf("%w: 目标 AP (%s) 当前离线", ErrHandoverNotReady, targetAP.NodeName)
	}

	// Real device handover when target AP does NOT yet hold the physical link:
	// initiate Track A RF handover commands (PREHEAT_SCAN + CONNECT_DEVICE on target AP,
	// DISCONNECT_AND_BLOCK on old AP) and transition device to HANDING_OVER until the new AP connects.
	if !dev.Simulated && targetAP.EndpointID == "" {
		return m.initiateRealHandover(ctx, dev, targetAP, reason)
	}

	fromAPID := dev.ActiveAPNodeID
	m.emit("roaming.handover.started", map[string]any{
		"device_id":       dev.DeviceID,
		"device_mac":      dev.DeviceMAC,
		"device_name":     dev.Name,
		"from_ap_node_id": fromAPID,
		"to_ap_node_id":   targetAPNodeID,
		"reason":          reason,
	})

	// Migrate any active consumer bindings seamlessly while preserving the consumer set.
	newBindings := make([]domain.RoamingConsumerBinding, 0, len(dev.ConsumerBindings))
	for _, b := range dev.ConsumerBindings {
		if dev.Simulated {
			b.Epoch = m.nextLocalEpoch(deviceID)
			b.Status = "SIMULATED"
			newBindings = append(newBindings, b)
			continue
		}

		// Real device handover to an AP that currently exposes targetAP.EndpointID.
		if b.ConsumerNodeID == targetAPNodeID {
			if b.RouteID > 0 && m.coord != nil {
				_ = m.coord.DeleteRoute(ctx, b.RouteID)
			}
			b.RouteID = 0
			b.Epoch = m.nextLocalEpoch(deviceID)
			b.Status = "LOCAL"
			b.PeerRTTUS = 0
			newBindings = append(newBindings, b)
			continue
		}

		if b.RouteID > 0 && m.coord != nil {
			var rt domain.Route
			var err error
			if ep, ok := m.reg.GetEndpoint(targetAP.EndpointID); ok && ep.Direction == domain.DirectionSink {
				rt, err = m.coord.HandoverSink(ctx, b.RouteID, targetAP.EndpointID)
			} else {
				rt, err = m.coord.HandoverSource(ctx, b.RouteID, targetAP.EndpointID)
			}
			if err != nil {
				return domain.RoamingDevice{}, err
			}
			b.Epoch = rt.Epoch
			b.Status = string(rt.Status)
			newBindings = append(newBindings, b)
			continue
		}

		// Previously consumed locally on old AP; now establish remote A2A route from new AP.
		if m.coord != nil {
			rt, err := m.coord.CreateRoute(ctx, router.CreateRouteInput{
				SourceRef:       targetAP.EndpointID,
				TargetNodeID:    b.ConsumerNodeID,
				ShareMode:       b.ShareMode,
				ModifierProfile: b.ModifierProfile,
			})
			if err != nil {
				return domain.RoamingDevice{}, err
			}
			b.RouteID = rt.RouteID
			b.Epoch = rt.Epoch
			b.Status = string(rt.Status)
			b.PeerRTTUS = rt.PeerRTTUS
		}
		newBindings = append(newBindings, b)
	}

	now := time.Now().UTC()
	m.mu.Lock()
	cur, ok := m.devices[deviceID]
	if !ok {
		m.mu.Unlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	cur.ActiveAPNodeID = targetAPNodeID
	cur.PendingAPNodeID = ""
	cur.HandoverHint = ""
	cur.ConsumerBindings = newBindings
	cur.State = domain.RoamingStateConnected
	cur.LastHandoverAt = &now
	cur.UpdatedAt = now
	for i := range cur.SupportedAPs {
		ap := &cur.SupportedAPs[i]
		if ap.NodeID == targetAPNodeID {
			ap.Role = domain.RoamingAPActive
			if cur.StandbyAPNodeID == targetAPNodeID {
				cur.StandbyAPNodeID = fromAPID
			}
		} else {
			ap.HasGattQuality = false
			ap.GattProbePaused = false
			ap.GattRTTMS = 0
			ap.GattLossPct = 0
			ap.GattProbeCount = 0
			if !ap.Online && !cur.Simulated {
				ap.Role = domain.RoamingAPOffline
			} else if cur.RoamingTrack == domain.RoamingTrackClassic && cur.Capabilities.Multipoint && ap.NodeID == cur.StandbyAPNodeID {
				ap.Role = domain.RoamingAPStandby
			} else {
				ap.Role = domain.RoamingAPReady
			}
		}
	}
	m.devices[deviceID] = cur.Clone()
	out := cur.Clone()
	m.mu.Unlock()

	if m.repo != nil {
		if err := m.repo.UpsertRoamingDevice(ctx, out); err != nil {
			return domain.RoamingDevice{}, err
		}
	}
	m.emit("roaming.handover.completed", map[string]any{
		"device_id":       out.DeviceID,
		"device_mac":      out.DeviceMAC,
		"device_name":     out.Name,
		"from_ap_node_id": fromAPID,
		"to_ap_node_id":   targetAPNodeID,
		"reason":          reason,
	})
	m.emit("roaming.device.updated", out)
	return out, nil
}

func (m *manager) RemoveDevice(ctx context.Context, deviceID string) error {
	m.mu.Lock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.Unlock()
		return ErrDeviceNotFound
	}
	delete(m.devices, deviceID)
	delete(m.localEpochs, deviceID)
	delete(m.handoverInFlight, deviceID)
	m.mu.Unlock()

	// Release any active remote routes owned by this roaming device.
	for _, b := range dev.ConsumerBindings {
		if b.RouteID > 0 && m.coord != nil {
			_ = m.coord.DeleteRoute(ctx, b.RouteID)
		}
	}

	if m.repo != nil {
		if err := m.repo.DeleteRoamingDevice(ctx, deviceID); err != nil {
			return err
		}
	}

	m.emit("roaming.device.deleted", map[string]string{
		"device_id":  dev.DeviceID,
		"device_mac": dev.DeviceMAC,
	})

	// Notify nodes holding this MAC so the peripheral immediately reappears under their node cards.
	if m.reg != nil {
		for _, n := range m.reg.ListNodes() {
			if _, has := findMatchingPeripheral(n, dev.DeviceMAC); has {
				m.notifyNodeRefresh(n.NodeID)
			}
		}
	}
	return nil
}

func (m *manager) HandleRouteEvent(ctx context.Context, eventType string, rt domain.Route) {
	var changed []domain.RoamingDevice
	m.mu.Lock()
	for id, dev := range m.devices {
		updated := false
		switch eventType {
		case "route.deleted":
			kept := make([]domain.RoamingConsumerBinding, 0, len(dev.ConsumerBindings))
			for _, b := range dev.ConsumerBindings {
				if b.RouteID == rt.RouteID {
					updated = true
					continue
				}
				kept = append(kept, b)
			}
			if updated {
				dev.ConsumerBindings = kept
			}
		case "route.updated":
			for i := range dev.ConsumerBindings {
				if dev.ConsumerBindings[i].RouteID == rt.RouteID {
					b := &dev.ConsumerBindings[i]
					if b.Epoch != rt.Epoch || b.Status != string(rt.Status) || b.PeerRTTUS != rt.PeerRTTUS || b.ShareMode != rt.ShareMode {
						b.Epoch = rt.Epoch
						b.Status = string(rt.Status)
						b.PeerRTTUS = rt.PeerRTTUS
						b.ShareMode = rt.ShareMode
						updated = true
					}
				}
			}
		}
		if updated {
			dev.UpdatedAt = time.Now().UTC()
			m.devices[id] = dev.Clone()
			changed = append(changed, dev.Clone())
		}
	}
	m.mu.Unlock()

	for _, dev := range changed {
		if m.repo != nil {
			_ = m.repo.UpsertRoamingDevice(ctx, dev)
		}
		m.emit("roaming.device.updated", dev)
	}
}

func (m *manager) HandleNodeEvent(ctx context.Context, evt registry.TopologyEvent) {
	if evt.Type == "metrics.rtt" {
		m.handleNodeRTTMetrics(evt)
		return
	}
	if evt.NodeID == "" {
		return
	}

	var node domain.AgentNode
	hasNode := false
	if m.reg != nil {
		node, hasNode = m.reg.GetNode(evt.NodeID)
	}

	var changed []domain.RoamingDevice
	var migratedNotify []struct {
		deviceID string
		nodeID   string
		needSync bool
	}
	var allNodesSnapshot []domain.AgentNode
	if hasNode && m.reg != nil {
		allNodesSnapshot = m.reg.ListNodes()
	}
	m.mu.Lock()
	// Step 1: detect re-paired devices whose MAC changed (e.g., V99 5.0 48:6D -> 49:6D)
	// using Tier 1 Serial Number (0x2A25) or Tier 2 ModelKey (VID:PID:name when old MAC is offline).
	if hasNode {
		for _, bt := range node.BluetoothDevices {
			if !bt.Connected || bt.MAC == "" {
				continue
			}
			newMAC := domain.NormalizeMAC(bt.MAC)
			if _, already := m.resolveDeviceIDByMACLocked(newMAC); already {
				continue
			}
			candID, candSrc, candModel := domain.ComputeStableDeviceID(newMAC, bt.VendorID, bt.ProductID, bt.SerialNumber, bt.Name)
			for id, dev := range m.devices {
				if dev.Simulated || dev.DeviceMAC == newMAC {
					continue
				}
				matchSerial := candSrc == "serial" && domain.NormalizeSerialNumber(dev.SerialNumber) != "" && dev.DeviceID == candID
				matchModel := candSrc == "pnp" && candModel != "" && dev.ModelKey == candModel && !isMACConnectedAnywhere(allNodesSnapshot, dev.DeviceMAC)
				if !matchSerial && !matchModel {
					continue
				}
				oldMAC := dev.DeviceMAC
				if !containsStr(dev.KnownMACs, oldMAC) {
					dev.KnownMACs = append(dev.KnownMACs, oldMAC)
				}
				dev.DeviceMAC = newMAC
				if vid := domain.NormalizeUSBHexID(bt.VendorID); vid != "" {
					dev.VendorID = vid
				}
				if pid := domain.NormalizeUSBHexID(bt.ProductID); pid != "" {
					dev.ProductID = pid
				}
				if sn := domain.NormalizeSerialNumber(bt.SerialNumber); sn != "" {
					dev.SerialNumber = sn
					dev.IDSource = "serial"
				}
				if candModel != "" && dev.ModelKey == "" {
					dev.ModelKey = candModel
				}
				for i := range dev.SupportedAPs {
					if dev.SupportedAPs[i].NodeID != node.NodeID {
						dev.SupportedAPs[i].KeySynced = false
					} else {
						dev.SupportedAPs[i].EndpointID = bt.EndpointID
						dev.SupportedAPs[i].Paired = true
					}
				}
				dev.ActiveAPNodeID = node.NodeID
				dev.PendingAPNodeID = ""
				dev.State = domain.RoamingStateConnected
				dev.BondingSyncStatus = computeBondingSyncStatus(dev.SupportedAPs)
				dev.UpdatedAt = time.Now().UTC()
				m.devices[id] = dev.Clone()
				changed = append(changed, dev.Clone())
				migratedNotify = append(migratedNotify, struct {
					deviceID string
					nodeID   string
					needSync bool
				}{deviceID: id, nodeID: node.NodeID, needSync: dev.RoamingTrack == domain.RoamingTrackBLE})
				m.logger.Info("auto-migrated roaming device MAC after re-pair",
					"device_id", id,
					"id_source", dev.IDSource,
					"old_mac", oldMAC,
					"new_mac", newMAC,
					"node", node.Name,
				)
				break
			}
		}
	}
	for id, dev := range m.devices {
		ap := findAP(dev.SupportedAPs, evt.NodeID)
		if ap == nil {
			continue
		}
		updated := false
		if !hasNode {
			if ap.Online || ap.Role != domain.RoamingAPOffline {
				ap.Online = false
				if !dev.Simulated {
					ap.Role = domain.RoamingAPOffline
				}
				updated = true
			}
		} else {
			online := node.Status == domain.NodeOnline
			if ap.Online != online || ap.NodeName != node.Name || ap.LocationTag != node.LocationTag || ap.OSType != node.OSType {
				ap.Online = online
				ap.NodeName = node.Name
				ap.OSType = node.OSType
				ap.LocationTag = node.LocationTag
				if !dev.Simulated {
					if !online {
						ap.Role = domain.RoamingAPOffline
					} else if dev.ActiveAPNodeID == ap.NodeID {
						ap.Role = domain.RoamingAPActive
					} else if dev.StandbyAPNodeID == ap.NodeID && dev.Capabilities.Multipoint {
						ap.Role = domain.RoamingAPStandby
					} else {
						ap.Role = domain.RoamingAPReady
					}
				}
				updated = true
			}
			if mp, found := findMatchingPeripheral(node, dev.DeviceMAC); found {
				if mp.VendorID != "" && dev.VendorID == "" {
					dev.VendorID = domain.NormalizeUSBHexID(mp.VendorID)
					updated = true
				}
				if mp.ProductID != "" && dev.ProductID == "" {
					dev.ProductID = domain.NormalizeUSBHexID(mp.ProductID)
					updated = true
				}
				if mp.SerialNumber != "" && dev.SerialNumber == "" {
					dev.SerialNumber = domain.NormalizeSerialNumber(mp.SerialNumber)
					updated = true
				}
				if dev.ModelKey == "" && dev.VendorID != "" && dev.ProductID != "" {
					dev.ModelKey = domain.BuildModelKey(dev.VendorID, dev.ProductID, dev.Name)
					updated = true
				}
				if ap.EndpointID != mp.EndpointID || !ap.Paired {
					ap.EndpointID = mp.EndpointID
					ap.Paired = mp.Paired || mp.Connected
					t := time.Now().UTC()
					ap.LastSeenAt = &t
					updated = true
				}
				if dev.ActiveAPNodeID == ap.NodeID && mp.Connected && online && dev.State != domain.RoamingStateConnected {
					dev.State = domain.RoamingStateConnected
					updated = true
				}
				// If a pending handover target AP just reported this physical peripheral connected,
				// schedule finalization outside the lock (deduplicated so two events never create duplicate routes).
				if dev.PendingAPNodeID == ap.NodeID && mp.Connected && online && m.handoverInFlight[dev.DeviceID] != ap.NodeID {
					pendID := dev.DeviceID
					pendAP := ap.NodeID
					m.handoverInFlight[pendID] = pendAP
					go func() {
						defer func() {
							m.mu.Lock()
							if m.handoverInFlight[pendID] == pendAP {
								delete(m.handoverInFlight, pendID)
							}
							m.mu.Unlock()
						}()
						_, _ = m.HandoverDevice(context.Background(), pendID, pendAP, "target_ap_connected")
					}()
				}
			} else if !dev.Simulated && ap.EndpointID != "" {
				ap.EndpointID = ""
				ap.HasGattQuality = false
				ap.GattProbePaused = false
				ap.GattRTTMS = 0
				ap.GattLossPct = 0
				ap.GattProbeCount = 0
				updated = true
			}
		}
		if updated {
			dev.UpdatedAt = time.Now().UTC()
			m.devices[id] = dev.Clone()
			changed = append(changed, dev.Clone())
		}
		// Automatically push cached pairing info when an unsynced AP comes back online.
		if !dev.Simulated && dev.RoamingTrack == domain.RoamingTrackBLE && ap.Online && !ap.KeySynced {
			did := dev.DeviceID
			nid := ap.NodeID
			go m.pushCachedBondingToAP(context.Background(), did, nid)
		}
	}
	m.mu.Unlock()

	for _, dev := range changed {
		if m.repo != nil {
			_ = m.repo.UpsertRoamingDevice(ctx, dev)
		}
		m.emit("roaming.device.updated", dev)
	}
	for _, mn := range migratedNotify {
		m.notifyNodeRefresh(mn.nodeID)
		if mn.needSync && m.apDisp != nil {
			did := mn.deviceID
			go func() {
				_ = m.RequestAutoSyncBonding(context.Background(), did)
			}()
		}
	}
}

func (m *manager) handleNodeRTTMetrics(evt registry.TopologyEvent) {
	payload, ok := evt.Payload.(map[string]any)
	if !ok {
		return
	}
	routeRTTs, ok := payload["route_peer_rtt_us"].(map[uint32]int32)
	if !ok || len(routeRTTs) == 0 {
		return
	}

	var changed []domain.RoamingDevice
	m.mu.Lock()
	for id, dev := range m.devices {
		updated := false
		for i := range dev.ConsumerBindings {
			if rtt, hit := routeRTTs[dev.ConsumerBindings[i].RouteID]; hit && rtt > 0 && dev.ConsumerBindings[i].PeerRTTUS != rtt {
				dev.ConsumerBindings[i].PeerRTTUS = rtt
				updated = true
			}
		}
		if updated {
			m.devices[id] = dev.Clone()
			changed = append(changed, dev.Clone())
		}
	}
	m.mu.Unlock()

	for _, dev := range changed {
		m.emit("roaming.device.updated", dev)
	}
}

func (m *manager) IngestRSSI(ctx context.Context, batch []RssiObservation) ([]HandoverDecision, error) {
	if len(batch) == 0 {
		return nil, nil
	}
	now := time.Now().UTC()
	var tickItems []map[string]any
	shouldEmit := false

	m.mu.Lock()
	for _, obs := range batch {
		mac := domain.NormalizeMAC(obs.DeviceMAC)
		deviceID, found := m.resolveDeviceIDByMACLocked(mac)
		if !found {
			continue
		}
		dev := m.devices[deviceID]
		ap := findAP(dev.SupportedAPs, obs.NodeID)
		if ap == nil {
			continue
		}
		if obs.HasGattQuality {
			ap.GattRTTMS = obs.GattRTTMS
			ap.GattLossPct = obs.GattLossPct
			ap.GattProbeCount = obs.GattProbeCount
			ap.GattProbePaused = obs.GattProbePaused
			ap.HasGattQuality = !obs.GattProbePaused
		}
		if obs.GattProbePaused {
			ap.GattProbePaused = true
			ap.HasGattQuality = false
			if !obs.HasRSSI && ap.OSType == domain.OSWindows {
				ap.HasRSSI = false
				ap.RssiDBm = 0
				ap.FilteredRssiDBm = 0
			}
		}
		updateRSSI := obs.HasRSSI || (!obs.HasGattQuality && !obs.GattProbePaused)
		if updateRSSI {
			ap.RssiDBm = obs.RssiDBm
			if !ap.HasRSSI {
				ap.FilteredRssiDBm = obs.RssiDBm
				ap.HasRSSI = true
			} else {
				// Exponential moving average smoothing (alpha = 0.35).
				filtered := 0.35*float64(obs.RssiDBm) + 0.65*float64(ap.FilteredRssiDBm)
				ap.FilteredRssiDBm = int32(filtered)
			}
		}
		ts := obs.Observed
		if ts.IsZero() {
			ts = now
		}
		ap.LastSeenAt = &ts
		dev.UpdatedAt = now
		m.devices[deviceID] = dev.Clone()

		tickItems = append(tickItems, map[string]any{
			"device_id":         deviceID,
			"device_mac":        mac,
			"node_id":           obs.NodeID,
			"rssi_dbm":          ap.RssiDBm,
			"filtered_rssi_dbm": ap.FilteredRssiDBm,
			"has_rssi":          ap.HasRSSI,
			"gatt_rtt_ms":       ap.GattRTTMS,
			"gatt_loss_pct":     ap.GattLossPct,
			"gatt_probe_count":  ap.GattProbeCount,
			"has_gatt_quality":  ap.HasGattQuality,
			"gatt_probe_paused": ap.GattProbePaused,
			"last_seen_at":      ts.Format(time.RFC3339Nano),
		})
	}
	if len(tickItems) > 0 && now.Sub(m.lastRSSIEmit) >= 500*time.Millisecond {
		m.lastRSSIEmit = now
		shouldEmit = true
	}
	m.mu.Unlock()

	if shouldEmit {
		m.emit("roaming.rssi.tick", tickItems)
	}
	// Run Track A BLE soft-handover trigger evaluation using each device's latest observation timestamp.
	latestByDev := make(map[string]time.Time, len(batch))
	m.mu.RLock()
	for _, obs := range batch {
		did, ok := m.resolveDeviceIDByMACLocked(domain.NormalizeMAC(obs.DeviceMAC))
		if !ok {
			continue
		}
		ts := obs.Observed
		if ts.IsZero() {
			ts = now
		}
		if prev, exists := latestByDev[did]; !exists || ts.After(prev) {
			latestByDev[did] = ts
		}
	}
	m.mu.RUnlock()
	for did, ts := range latestByDev {
		m.evaluateBLETrigger(ctx, did, ts)
	}
	return nil, nil
}

func (m *manager) SyncLinkKey(ctx context.Context, deviceMAC string, linkKey []byte) error {
	mac := domain.NormalizeMAC(deviceMAC)
	if !isValidMAC(mac) {
		return fmt.Errorf("%w: %q", ErrInvalidMAC, deviceMAC)
	}
	if m.repo == nil {
		return nil
	}
	m.mu.RLock()
	devID, ok := m.resolveDeviceIDByMACLocked(mac)
	m.mu.RUnlock()
	if !ok {
		devID = domain.RoamingDeviceIDForMAC(mac)
	}
	return m.repo.SaveRoamingBondingState(ctx, devID, linkKey)
}

func (m *manager) replaceBindings(ctx context.Context, deviceID string, bindings []domain.RoamingConsumerBinding) (domain.RoamingDevice, error) {
	m.mu.Lock()
	dev, ok := m.devices[deviceID]
	if !ok {
		m.mu.Unlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	dev.ConsumerBindings = append([]domain.RoamingConsumerBinding(nil), bindings...)
	dev.UpdatedAt = time.Now().UTC()
	m.devices[deviceID] = dev.Clone()
	out := dev.Clone()
	m.mu.Unlock()

	if m.repo != nil {
		if err := m.repo.UpsertRoamingDevice(ctx, out); err != nil {
			return domain.RoamingDevice{}, err
		}
	}
	m.emit("roaming.device.updated", out)
	return out, nil
}

func (m *manager) nextLocalEpoch(deviceID string) uint16 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.localEpochs[deviceID]++
	return m.localEpochs[deviceID]
}

func (m *manager) refreshDeviceAPOnlineLocked(dev *domain.RoamingDevice) {
	if m.reg == nil {
		return
	}
	for i := range dev.SupportedAPs {
		ap := &dev.SupportedAPs[i]
		n, ok := m.reg.GetNode(ap.NodeID)
		if !ok {
			ap.Online = false
			if !dev.Simulated {
				ap.Role = domain.RoamingAPOffline
			}
			continue
		}
		ap.NodeName = n.Name
		ap.OSType = n.OSType
		ap.LocationTag = n.LocationTag
		ap.Online = n.Status == domain.NodeOnline
		if !ap.Online && !dev.Simulated {
			ap.Role = domain.RoamingAPOffline
		}
	}
}

func (m *manager) emit(eventType string, payload any) {
	if m.onEvent != nil {
		m.onEvent(eventType, payload)
	}
}

func (m *manager) notifyNodeRefresh(nodeID string) {
	if m.onNodeRefresh != nil {
		m.onNodeRefresh(nodeID)
	}
}

func (m *manager) resolveDeviceIDByMACLocked(normalizedMAC string) (string, bool) {
	if normalizedMAC == "" {
		return "", false
	}
	for id, dev := range m.devices {
		if domain.NormalizeMAC(dev.DeviceMAC) == normalizedMAC {
			return id, true
		}
	}
	for id, dev := range m.devices {
		for _, old := range dev.KnownMACs {
			if domain.NormalizeMAC(old) == normalizedMAC {
				return id, true
			}
		}
	}
	return "", false
}

func isMACConnectedAnywhere(nodes []domain.AgentNode, normalizedMAC string) bool {
	if normalizedMAC == "" {
		return false
	}
	for _, n := range nodes {
		if n.Status != domain.NodeOnline {
			continue
		}
		for _, bt := range n.BluetoothDevices {
			if bt.Connected && domain.NormalizeMAC(bt.MAC) == normalizedMAC {
				return true
			}
		}
	}
	return false
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

type matchedPeripheral struct {
	Name         string
	Category     string
	MediaType    domain.MediaType
	EndpointID   string
	Connected    bool
	Paired       bool
	VendorID     string
	ProductID    string
	SerialNumber string
}

func findMatchingPeripheral(node domain.AgentNode, normalizedMAC string) (matchedPeripheral, bool) {
	for _, bt := range node.BluetoothDevices {
		if domain.NormalizeMAC(bt.MAC) == normalizedMAC {
			mt := inferMediaType(bt.Category)
			if bt.EndpointID != "" {
				for _, ep := range node.Endpoints {
					if ep.EndpointID == bt.EndpointID {
						mt = ep.MediaType
						break
					}
				}
			}
			return matchedPeripheral{
				Name:         bt.Name,
				Category:     bt.Category,
				MediaType:    mt,
				EndpointID:   bt.EndpointID,
				Connected:    bt.Connected,
				Paired:       bt.Paired,
				VendorID:     bt.VendorID,
				ProductID:    bt.ProductID,
				SerialNumber: bt.SerialNumber,
			}, true
		}
	}
	for _, ep := range node.Endpoints {
		if ep.Metadata != nil && (domain.NormalizeMAC(ep.Metadata["mac"]) == normalizedMAC || domain.NormalizeMAC(ep.Metadata["bt_mac"]) == normalizedMAC) {
			return matchedPeripheral{
				Name:         ep.Name,
				Category:     ep.Metadata["category"],
				MediaType:    ep.MediaType,
				EndpointID:   ep.EndpointID,
				Connected:    ep.State != "UNAVAILABLE",
				Paired:       true,
				VendorID:     ep.Metadata["vendor_id"],
				ProductID:    ep.Metadata["product_id"],
				SerialNumber: ep.Metadata["serial_number"],
			}, true
		}
	}
	return matchedPeripheral{}, false
}

func inferMediaType(category string) domain.MediaType {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "audio", "headphone", "headset", "speaker", "microphone":
		return domain.MediaAudio
	default:
		return domain.MediaHID
	}
}

func findAP(aps []domain.RoamingAPState, nodeID string) *domain.RoamingAPState {
	for i := range aps {
		if aps[i].NodeID == nodeID {
			return &aps[i]
		}
	}
	return nil
}

func isValidMAC(mac string) bool {
	parts := strings.Split(mac, ":")
	if len(parts) != 6 {
		return false
	}
	for _, p := range parts {
		if len(p) != 2 {
			return false
		}
		for i := 0; i < 2; i++ {
			c := p[i]
			if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

func (m *manager) initiateRealHandover(ctx context.Context, dev domain.RoamingDevice, targetAP *domain.RoamingAPState, reason string) (domain.RoamingDevice, error) {
	m.mu.RLock()
	disp := m.apDisp
	blockSec := m.cfg.BLEPolicy.BlockCooldownSeconds
	m.mu.RUnlock()
	if blockSec <= 0 {
		blockSec = 8
	}

	fromAPID := dev.ActiveAPNodeID
	fromAP := findAP(dev.SupportedAPs, fromAPID)
	addrType := inferPeripheralAddrType(dev)

	var hints []string
	if disp != nil {
		// 1. Register AutoConn on target AP FIRST — do NOT send PREHEAT_SCAN (active StartDiscovery)
		// during direct manual handover because Linux pauses background AutoConn while discovery is active,
		// causing the target AP to miss the peripheral's reconnect burst during the old AP's cooldown window.
		if err := disp.SendAPAction(ctx, targetAP.NodeID, controlwire.RoamingAPActionPayload{
			Action:          "CONNECT_DEVICE",
			DeviceID:        dev.DeviceID,
			DeviceMAC:       dev.DeviceMAC,
			AddrType:        addrType,
			ConnIntervalMin: 6,
			ConnIntervalMax: 12,
		}); err != nil {
			hints = append(hints, fmt.Sprintf("下发接管指令至 %s 失败: %v", targetAP.NodeName, err))
		}
		// 2. Ask previous AP to disconnect & temporarily block so the peripheral connects to target AP.
		// On Windows, ant-agent disables non-HID GATT services and removes the HID-over-GATT subtree,
		// then re-enables and re-scans automatically after blockSec (preserving the pairing record).
		if fromAP != nil && fromAP.Online {
			if err := disp.SendAPAction(ctx, fromAP.NodeID, controlwire.RoamingAPActionPayload{
				Action:       "DISCONNECT_AND_BLOCK",
				DeviceID:     dev.DeviceID,
				DeviceMAC:    dev.DeviceMAC,
				AddrType:     addrType,
				BlockSeconds: blockSec,
			}); err != nil {
				hints = append(hints, fmt.Sprintf("旧 AP「%s」断连防回弹指令失败: %v", fromAP.NodeName, err))
			} else if fromAP.OSType == domain.OSWindows {
				hints = append(hints, fmt.Sprintf("已向 Windows「%s」下发自动断连（临时禁用 GATT 并卸载 HID 子树，%d 秒后自动恢复扫描，保留配对）", fromAP.NodeName, blockSec))
			}
		}
	} else {
		hints = append(hints, "控制面 AP 指令通道未就绪")
	}
	if !targetAP.KeySynced && dev.RoamingTrack == domain.RoamingTrackBLE {
		hints = append(hints, fmt.Sprintf("提示：「%s」尚未同步该设备的 BLE 配对密钥（LTK/IRK），请点击下方「配对密钥同步」下发后才能加密接管", targetAP.NodeName))
	}

	now := time.Now().UTC()
	m.mu.Lock()
	cur, ok := m.devices[dev.DeviceID]
	if !ok {
		m.mu.Unlock()
		return domain.RoamingDevice{}, ErrDeviceNotFound
	}
	cur.State = domain.RoamingStateHandingOver
	cur.PendingAPNodeID = targetAP.NodeID
	cur.HandoverHint = strings.Join(hints, "；")
	cur.UpdatedAt = now
	m.devices[dev.DeviceID] = cur.Clone()
	out := cur.Clone()
	m.mu.Unlock()

	if m.repo != nil {
		_ = m.repo.UpsertRoamingDevice(ctx, out)
	}
	m.emit("roaming.handover.started", map[string]any{
		"device_id":       out.DeviceID,
		"device_mac":      out.DeviceMAC,
		"device_name":     out.Name,
		"from_ap_node_id": fromAPID,
		"to_ap_node_id":   targetAP.NodeID,
		"reason":          reason,
	})
	m.emit("roaming.device.updated", out)
	return out, nil
}

func normalizeClusterConfig(cfg domain.RoamingClusterConfig) domain.RoamingClusterConfig {
	def := domain.DefaultRoamingClusterConfig()
	if cfg.BLEPolicy.Mode == "" {
		cfg.BLEPolicy.Mode = domain.RoamingModeAuto
	}
	switch cfg.BLEPolicy.Mode {
	case domain.RoamingModeAnchorPublic:
		cfg.BLEPolicy.ResolvedMode = domain.RoamingModeAnchorPublic
		cfg.BLEPolicy.AddrType = "public"
	case domain.RoamingModeStaticRandom:
		cfg.BLEPolicy.ResolvedMode = domain.RoamingModeStaticRandom
		cfg.BLEPolicy.AddrType = "random"
	default:
		// In "auto" mode, honor explicit public address selection (e.g. when paired with a Windows Anchor Node).
		if strings.EqualFold(cfg.BLEPolicy.AddrType, "public") || cfg.BLEPolicy.ResolvedMode == domain.RoamingModeAnchorPublic {
			cfg.BLEPolicy.ResolvedMode = domain.RoamingModeAnchorPublic
			cfg.BLEPolicy.AddrType = "public"
		} else {
			cfg.BLEPolicy.ResolvedMode = domain.RoamingModeStaticRandom
			cfg.BLEPolicy.AddrType = "random"
		}
	}
	if cfg.BLEPolicy.AddrType == "random" {
		if strings.TrimSpace(cfg.BLEPolicy.ClusterBLEAddr) == "" {
			cfg.BLEPolicy.ClusterBLEAddr = def.BLEPolicy.ClusterBLEAddr
		} else {
			cfg.BLEPolicy.ClusterBLEAddr = domain.NormalizeMAC(cfg.BLEPolicy.ClusterBLEAddr)
		}
	} else if strings.TrimSpace(cfg.BLEPolicy.ClusterBLEAddr) != "" {
		cfg.BLEPolicy.ClusterBLEAddr = domain.NormalizeMAC(cfg.BLEPolicy.ClusterBLEAddr)
	}
	if cfg.BLEPolicy.RSSIDropThresholdDBm == 0 {
		cfg.BLEPolicy.RSSIDropThresholdDBm = def.BLEPolicy.RSSIDropThresholdDBm
	}
	if cfg.BLEPolicy.DropHoldSeconds <= 0 {
		cfg.BLEPolicy.DropHoldSeconds = def.BLEPolicy.DropHoldSeconds
	}
	if cfg.BLEPolicy.BidWindowMS <= 0 {
		cfg.BLEPolicy.BidWindowMS = def.BLEPolicy.BidWindowMS
	}
	if cfg.BLEPolicy.BlockCooldownSeconds <= 0 {
		cfg.BLEPolicy.BlockCooldownSeconds = def.BLEPolicy.BlockCooldownSeconds
	}
	if cfg.BLEPolicy.RoamCooldownSeconds <= 0 {
		cfg.BLEPolicy.RoamCooldownSeconds = def.BLEPolicy.RoamCooldownSeconds
	}
	en, iv, idle := cfg.BLEPolicy.EffectiveGattProbePolicy()
	cfg.BLEPolicy.GattProbeEnabled = &en
	cfg.BLEPolicy.GattProbeIntervalMS = iv
	cfg.BLEPolicy.GattProbeIdleWindowS = &idle
	if cfg.ClassicBTPolicy.RSSISafeFloorDBm == 0 {
		cfg.ClassicBTPolicy.RSSISafeFloorDBm = def.ClassicBTPolicy.RSSISafeFloorDBm
	}
	if cfg.ClassicBTPolicy.HysteresisMarginDB <= 0 {
		cfg.ClassicBTPolicy.HysteresisMarginDB = def.ClassicBTPolicy.HysteresisMarginDB
	}
	if cfg.ClassicBTPolicy.TriggerHoldSeconds <= 0 {
		cfg.ClassicBTPolicy.TriggerHoldSeconds = def.ClassicBTPolicy.TriggerHoldSeconds
	}
	if cfg.ClassicBTPolicy.BlockCooldownSeconds <= 0 {
		cfg.ClassicBTPolicy.BlockCooldownSeconds = def.ClassicBTPolicy.BlockCooldownSeconds
	}
	if cfg.ClassicBTPolicy.RoamCooldownSeconds <= 0 {
		cfg.ClassicBTPolicy.RoamCooldownSeconds = def.ClassicBTPolicy.RoamCooldownSeconds
	}
	if cfg.RoomTopology == nil {
		cfg.RoomTopology = make(map[string][]string)
	}
	return cloneConfig(cfg)
}

func cloneConfig(cfg domain.RoamingClusterConfig) domain.RoamingClusterConfig {
	cp := cfg
	topo := make(map[string][]string, len(cfg.RoomTopology))
	for k, v := range cfg.RoomTopology {
		topo[k] = append([]string(nil), v...)
	}
	cp.RoomTopology = topo
	return cp
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

package router

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
	"antport/internal/hub/store"
)

var (
	ErrEndpointNotFound  = errors.New("router: source or sink endpoint not found")
	ErrNodeOffline       = errors.New("router: target agent node is offline")
	ErrMediaTypeMismatch = errors.New("router: source and sink media types do not match")
	ErrDirectionInvalid  = errors.New("router: route requires SOURCE -> SINK direction")
	ErrRouteNotFound     = errors.New("router: route not found")
	ErrSlotNotConfigured = errors.New("router: hotkey slot not configured")
)

// RouteEventSink receives route change notifications for WebSocket broadcasting.
type RouteEventSink func(eventType string, route domain.Route)

type coordinator struct {
	mu          sync.Mutex
	reg         registry.Registry
	repo        store.Repository
	dispatcher  CommandDispatcher
	onEvent     RouteEventSink
	logger      *slog.Logger
	routes      map[uint32]domain.Route
	nextRouteID uint32
	nextEpoch   uint16
}

// NewCoordinator creates a Hub route coordinator managing A2A signaling and atomic switching.
func NewCoordinator(reg registry.Registry, repo store.Repository, disp CommandDispatcher, onEvent RouteEventSink, logger *slog.Logger) Coordinator {
	if logger == nil {
		logger = slog.Default()
	}
	c := &coordinator{
		reg:         reg,
		repo:        repo,
		dispatcher:  disp,
		onEvent:     onEvent,
		logger:      logger,
		routes:      make(map[uint32]domain.Route),
		nextRouteID: 100,
		nextEpoch:   0,
	}
	if repo != nil {
		if saved, err := repo.ListRoutes(context.Background()); err == nil {
			for _, rt := range saved {
				rt.Status = domain.RouteSuspended
				c.routes[rt.RouteID] = rt
				if rt.RouteID >= c.nextRouteID {
					c.nextRouteID = rt.RouteID
				}
				if rt.Epoch > c.nextEpoch {
					c.nextEpoch = rt.Epoch
				}
			}
		}
	}
	return c
}

// SetDispatcher injects the ControlServer dispatcher after construction (breaks wiring cycle).
func (c *coordinator) SetDispatcher(disp CommandDispatcher) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dispatcher = disp
}

func (c *coordinator) resolveEndpointForNode(targetNodeID string, mediaType domain.MediaType, dir domain.Direction) (domain.Endpoint, domain.AgentNode, error) {
	node, ok := c.reg.GetNode(targetNodeID)
	if !ok || node.Status != domain.NodeOnline {
		return domain.Endpoint{}, domain.AgentNode{}, fmt.Errorf("%w: node=%s", ErrNodeOffline, targetNodeID)
	}
	// Prefer an explicit virtual/default loopback endpoint when available.
	var fallback *domain.Endpoint
	for i := range node.Endpoints {
		ep := node.Endpoints[i]
		if ep.Direction == dir && ep.MediaType == mediaType {
			if ep.Metadata != nil && ep.Metadata["is_default"] == "true" {
				return ep, node, nil
			}
			if ep.Transport == "AUDIO_LOOPBACK" || ep.Transport == "WIN_SENDINPUT" || ep.Transport == "UINPUT" || ep.Transport == "MAC_CGPOST" {
				return ep, node, nil
			}
			if fallback == nil {
				cp := ep
				fallback = &cp
			}
		}
	}
	if fallback != nil {
		return *fallback, node, nil
	}
	return domain.Endpoint{}, domain.AgentNode{}, fmt.Errorf("%w: node=%s has no %s %s endpoint", ErrEndpointNotFound, targetNodeID, mediaType, dir)
}

func (c *coordinator) CreateRoute(ctx context.Context, in CreateRouteInput) (domain.Route, error) {
	srcEP, srcNode, ok := c.reg.ResolveSourceEndpoint(in.SourceRef)
	if !ok {
		return domain.Route{}, fmt.Errorf("%w: source=%s", ErrEndpointNotFound, in.SourceRef)
	}
	var sinkEP domain.Endpoint
	var sinkNode domain.AgentNode
	if in.SinkRef != "" {
		sinkEP, ok = c.reg.GetEndpoint(in.SinkRef)
		if !ok {
			return domain.Route{}, fmt.Errorf("%w: sink=%s", ErrEndpointNotFound, in.SinkRef)
		}
		sinkNode, ok = c.reg.GetNode(sinkEP.NodeID)
		if !ok || sinkNode.Status != domain.NodeOnline {
			return domain.Route{}, fmt.Errorf("%w: sink node=%s", ErrNodeOffline, sinkEP.NodeID)
		}
	} else if in.TargetNodeID != "" {
		// Support device-centric attachment for BOTH:
		//   1) SOURCE devices (HID keyboard/mouse, Microphone): deviceHost(SOURCE) -> targetNode(SINK)
		//   2) SINK devices (Speaker, Headphone, S/PDIF, BT A2DP): targetNode(loopback SOURCE) -> deviceHost(SINK)
		if srcEP.Direction == domain.DirectionSink {
			speakerEP, speakerNode := srcEP, srcNode
			var err error
			srcEP, srcNode, err = c.resolveEndpointForNode(in.TargetNodeID, speakerEP.MediaType, domain.DirectionSource)
			if err != nil {
				return domain.Route{}, err
			}
			sinkEP, sinkNode = speakerEP, speakerNode
		} else {
			var err error
			sinkEP, sinkNode, err = c.resolveEndpointForNode(in.TargetNodeID, srcEP.MediaType, domain.DirectionSink)
			if err != nil {
				return domain.Route{}, err
			}
		}
	} else {
		return domain.Route{}, fmt.Errorf("%w: either target_node_id or sink_ref is required", ErrEndpointNotFound)
	}
	if srcNode.Status != domain.NodeOnline {
		return domain.Route{}, fmt.Errorf("%w: source node=%s", ErrNodeOffline, srcNode.NodeID)
	}
	if srcNode.NodeID == sinkNode.NodeID {
		return domain.Route{}, errors.New("router: cannot attach a device to the same host it belongs to")
	}
	if srcEP.MediaType != sinkEP.MediaType {
		return domain.Route{}, ErrMediaTypeMismatch
	}
	if srcEP.Direction != domain.DirectionSource || sinkEP.Direction != domain.DirectionSink {
		return domain.Route{}, ErrDirectionInvalid
	}

	profile := in.ModifierProfile
	if profile == "" {
		if srcNode.OSType == domain.OSDarwin && sinkNode.OSType != domain.OSDarwin {
			profile = domain.ModifierMacSwapCmdCtrl
		} else {
			profile = domain.ModifierRaw
		}
	}

	shareMode := in.ShareMode
	if shareMode != domain.ShareMirror && shareMode != domain.ShareExclusive {
		shareMode = domain.ShareExclusive
	}

	token, err := newSessionToken()
	if err != nil {
		return domain.Route{}, err
	}

	srcHIDPath := ""
	if srcEP.Metadata != nil {
		srcHIDPath = srcEP.Metadata["hid_path"]
	}

	c.mu.Lock()
	c.nextRouteID++
	c.nextEpoch++
	rt := domain.Route{
		RouteID:         c.nextRouteID,
		Epoch:           c.nextEpoch,
		SourceRef:       srcEP.EndpointID,
		SinkRef:         sinkEP.EndpointID,
		MediaType:       srcEP.MediaType,
		ForwardMode:     domain.ForwardDirect,
		ShareMode:       shareMode,
		ModifierProfile: profile,
		Status:          domain.RoutePending,
		UpdatedAt:       time.Now().UTC(),
	}
	c.routes[rt.RouteID] = rt
	disp := c.dispatcher
	c.mu.Unlock()

	if c.repo != nil {
		_ = c.repo.SaveRoute(ctx, rt)
	}
	c.emit("route.updated", rt)

	if disp != nil {
		// Authorize Sink BEFORE telling Source to dial & grab/mirror.
		sinkCmd := RouteCommand{
			TargetNodeID:    sinkNode.NodeID,
			Action:          "START",
			RouteID:         rt.RouteID,
			Epoch:           rt.Epoch,
			LocalEndpointID: sinkEP.EndpointID,
			SourceDeviceID:  srcEP.DeviceID,
			SourceHIDPath:   srcHIDPath,
			MediaType:       rt.MediaType,
			LocalDirection:  domain.DirectionSink,
			ShareMode:       shareMode,
			PeerNodeID:      srcNode.NodeID,
			PeerAddrs:       srcNode.DataPlaneAddrs,
			PeerFingerprint: srcNode.CertFingerprint,
			SessionToken:    token,
			ModifierProfile: profile,
		}
		if err := disp.SendRouteCommand(ctx, sinkCmd); err != nil {
			return rt, fmt.Errorf("dispatch sink START: %w", err)
		}
		srcCmd := RouteCommand{
			TargetNodeID:    srcNode.NodeID,
			Action:          "START",
			RouteID:         rt.RouteID,
			Epoch:           rt.Epoch,
			LocalEndpointID: srcEP.EndpointID,
			SourceDeviceID:  srcEP.DeviceID,
			SourceHIDPath:   srcHIDPath,
			MediaType:       rt.MediaType,
			LocalDirection:  domain.DirectionSource,
			ShareMode:       shareMode,
			PeerNodeID:      sinkNode.NodeID,
			PeerAddrs:       sinkNode.DataPlaneAddrs,
			PeerFingerprint: sinkNode.CertFingerprint,
			SessionToken:    token,
			ModifierProfile: profile,
		}
		if err := disp.SendRouteCommand(ctx, srcCmd); err != nil {
			// Rollback Sink authorization if Source dispatch fails.
			sinkCmd.Action = "STOP"
			_ = disp.SendRouteCommand(ctx, sinkCmd)
			return rt, fmt.Errorf("dispatch source START: %w", err)
		}
	}
	return rt, nil
}

func (c *coordinator) DeleteRoute(ctx context.Context, routeID uint32) error {
	c.mu.Lock()
	rt, ok := c.routes[routeID]
	if !ok {
		c.mu.Unlock()
		return ErrRouteNotFound
	}
	delete(c.routes, routeID)
	disp := c.dispatcher
	c.mu.Unlock()

	c.stopRoutePeers(ctx, disp, rt)

	if c.repo != nil {
		_ = c.repo.DeleteRoute(ctx, routeID)
	}
	c.emit("route.deleted", rt)
	return nil
}

func (c *coordinator) SwitchHIDTarget(ctx context.Context, in SwitchRouteInput) (*domain.Route, error) {
	toLocal := (in.TargetSinkID == "" && in.TargetNodeID == "") || strings.EqualFold(in.TargetSinkID, "LOCAL") || strings.EqualFold(in.TargetNodeID, "LOCAL")
	shareMode := in.ShareMode
	if shareMode != domain.ShareMirror && shareMode != domain.ShareExclusive {
		shareMode = domain.ShareExclusive
	}

	resolvedSinkID := in.TargetSinkID
	if !toLocal && resolvedSinkID == "" && in.TargetNodeID != "" {
		if ep, _, err := c.resolveEndpointForNode(in.TargetNodeID, domain.MediaHID, domain.DirectionSink); err == nil {
			resolvedSinkID = ep.EndpointID
		}
	}

	// For EXCLUSIVE or LOCAL, stop existing active routes for this source first.
	// For MIRROR, allow 1->N fan-out alongside other MIRROR routes to the same source.
	var prevRoutes []domain.Route
	c.mu.Lock()
	for id, rt := range c.routes {
		if rt.SourceRef == in.SourceEndpointID && (rt.Status == domain.RouteActive || rt.Status == domain.RoutePending || rt.Status == domain.RouteSwitching) {
			if !toLocal && shareMode == domain.ShareMirror && rt.ShareMode == domain.ShareMirror && rt.SinkRef != resolvedSinkID {
				continue
			}
			rt.Status = domain.RouteSuspended
			rt.UpdatedAt = time.Now().UTC()
			c.routes[id] = rt
			prevRoutes = append(prevRoutes, rt)
		}
	}
	disp := c.dispatcher
	c.mu.Unlock()

	// Always stop old Sink first so StateGuard releases all pressed keys before switching.
	for _, old := range prevRoutes {
		c.stopSinkFirst(ctx, disp, old, toLocal)
		if c.repo != nil {
			_ = c.repo.SaveRoute(ctx, old)
		}
		c.emit("route.updated", old)
	}

	if toLocal {
		return nil, nil
	}

	rt, err := c.CreateRoute(ctx, CreateRouteInput{
		SourceRef:       in.SourceEndpointID,
		SinkRef:         resolvedSinkID,
		TargetNodeID:    in.TargetNodeID,
		ShareMode:       shareMode,
		ModifierProfile: in.ModifierProfile,
	})
	if err != nil {
		return nil, err
	}
	return &rt, nil
}

func (c *coordinator) HandleHotkeySwitch(ctx context.Context, sourceNodeID, sourceEndpointID, slot string) (*domain.Route, error) {
	_ = sourceNodeID
	if strings.EqualFold(slot, "LOCAL") || slot == "" {
		return c.SwitchHIDTarget(ctx, SwitchRouteInput{
			SourceEndpointID: sourceEndpointID,
			TargetSinkID:     "LOCAL",
		})
	}
	if c.repo == nil {
		return nil, ErrSlotNotConfigured
	}
	slots, err := c.repo.ListHotkeySlots(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range slots {
		if s.Slot == slot && (s.SourceEndpointID == "" || s.SourceEndpointID == sourceEndpointID) {
			return c.SwitchHIDTarget(ctx, SwitchRouteInput{
				SourceEndpointID: sourceEndpointID,
				TargetSinkID:     s.TargetEndpointID,
				ModifierProfile:  s.ModifierProfile,
			})
		}
	}
	return nil, fmt.Errorf("%w: slot=%s", ErrSlotNotConfigured, slot)
}

func (c *coordinator) HandleRouteAck(ctx context.Context, nodeID string, routeID uint32, epoch uint16, ok bool, activeAddr string, peerRTTUS int32, errMsg string) {
	c.mu.Lock()
	rt, exists := c.routes[routeID]
	if !exists || epoch < rt.Epoch {
		c.mu.Unlock()
		return
	}
	if ok {
		rt.Status = domain.RouteActive
		if peerRTTUS > 0 {
			rt.PeerRTTUS = peerRTTUS
		}
	} else {
		rt.Status = domain.RouteSuspended
		c.logger.Warn("route ack error", "node", nodeID, "route_id", routeID, "addr", activeAddr, "err", errMsg)
	}
	rt.UpdatedAt = time.Now().UTC()
	c.routes[routeID] = rt
	c.mu.Unlock()

	if c.repo != nil {
		_ = c.repo.SaveRoute(ctx, rt)
	}
	c.emit("route.updated", rt)
}

func (c *coordinator) HandleNodeOffline(ctx context.Context, nodeID string) error {
	c.mu.Lock()
	var affected []domain.Route
	for id, rt := range c.routes {
		srcEP, srcOK := c.reg.GetEndpoint(rt.SourceRef)
		sinkEP, sinkOK := c.reg.GetEndpoint(rt.SinkRef)
		if (srcOK && srcEP.NodeID == nodeID) || (sinkOK && sinkEP.NodeID == nodeID) {
			if rt.Status != domain.RouteSuspended {
				rt.Status = domain.RouteSuspended
				rt.UpdatedAt = time.Now().UTC()
				c.routes[id] = rt
				affected = append(affected, rt)
			}
		}
	}
	disp := c.dispatcher
	c.mu.Unlock()

	for _, rt := range affected {
		c.stopRoutePeers(ctx, disp, rt)
		if c.repo != nil {
			_ = c.repo.SaveRoute(ctx, rt)
		}
		c.emit("route.updated", rt)
	}
	return nil
}

func (c *coordinator) HandoverSource(ctx context.Context, routeID uint32, newSourceEndpointID string) (domain.Route, error) {
	newSrcEP, newSrcNode, ok := c.reg.ResolveSourceEndpoint(newSourceEndpointID)
	if !ok {
		return domain.Route{}, fmt.Errorf("%w: new_source=%s", ErrEndpointNotFound, newSourceEndpointID)
	}
	if newSrcNode.Status != domain.NodeOnline {
		return domain.Route{}, fmt.Errorf("%w: new_source node=%s", ErrNodeOffline, newSrcNode.NodeID)
	}
	token, err := newSessionToken()
	if err != nil {
		return domain.Route{}, err
	}

	c.mu.Lock()
	rt, exists := c.routes[routeID]
	if !exists {
		c.mu.Unlock()
		return domain.Route{}, ErrRouteNotFound
	}
	oldSourceRef := rt.SourceRef
	oldEpoch := rt.Epoch
	c.nextEpoch++
	rt.Epoch = c.nextEpoch
	rt.SourceRef = newSrcEP.EndpointID
	rt.Status = domain.RouteSwitching
	rt.UpdatedAt = time.Now().UTC()
	c.routes[routeID] = rt
	disp := c.dispatcher
	c.mu.Unlock()

	srcHIDPath := ""
	if newSrcEP.Metadata != nil {
		srcHIDPath = newSrcEP.Metadata["hid_path"]
	}

	if disp != nil {
		if sinkEP, ok := c.reg.GetEndpoint(rt.SinkRef); ok {
			_ = disp.SendRouteCommand(ctx, RouteCommand{
				TargetNodeID:    sinkEP.NodeID,
				Action:          "HANDOVER",
				RouteID:         rt.RouteID,
				Epoch:           rt.Epoch,
				LocalEndpointID: sinkEP.EndpointID,
				SourceDeviceID:  newSrcEP.DeviceID,
				SourceHIDPath:   srcHIDPath,
				MediaType:       rt.MediaType,
				LocalDirection:  domain.DirectionSink,
				ShareMode:       rt.ShareMode,
				PeerNodeID:      newSrcNode.NodeID,
				PeerAddrs:       newSrcNode.DataPlaneAddrs,
				PeerFingerprint: newSrcNode.CertFingerprint,
				SessionToken:    token,
				ModifierProfile: rt.ModifierProfile,
			})
			if sinkNode, ok := c.reg.GetNode(sinkEP.NodeID); ok {
				_ = disp.SendRouteCommand(ctx, RouteCommand{
					TargetNodeID:    newSrcNode.NodeID,
					Action:          "START",
					RouteID:         rt.RouteID,
					Epoch:           rt.Epoch,
					LocalEndpointID: newSrcEP.EndpointID,
					SourceDeviceID:  newSrcEP.DeviceID,
					SourceHIDPath:   srcHIDPath,
					MediaType:       rt.MediaType,
					LocalDirection:  domain.DirectionSource,
					ShareMode:       rt.ShareMode,
					PeerNodeID:      sinkNode.NodeID,
					PeerAddrs:       sinkNode.DataPlaneAddrs,
					PeerFingerprint: sinkNode.CertFingerprint,
					SessionToken:    token,
					ModifierProfile: rt.ModifierProfile,
				})
			}
		}
		// Stop the previous AP source so it releases grab and stops streaming old-epoch frames.
		if oldSrcEP, ok := c.reg.GetEndpoint(oldSourceRef); ok && oldSrcEP.NodeID != newSrcNode.NodeID {
			_ = disp.SendRouteCommand(ctx, RouteCommand{
				TargetNodeID:    oldSrcEP.NodeID,
				Action:          "STOP",
				RouteID:         rt.RouteID,
				Epoch:           oldEpoch,
				LocalEndpointID: oldSrcEP.EndpointID,
				MediaType:       rt.MediaType,
				LocalDirection:  domain.DirectionSource,
			})
		}
	}

	if c.repo != nil {
		_ = c.repo.SaveRoute(ctx, rt)
	}
	c.emit("route.updated", rt)
	return rt, nil
}

func (c *coordinator) HandoverSink(ctx context.Context, routeID uint32, newSinkEndpointID string) (domain.Route, error) {
	newSinkEP, ok := c.reg.GetEndpoint(newSinkEndpointID)
	if !ok {
		return domain.Route{}, fmt.Errorf("%w: new_sink=%s", ErrEndpointNotFound, newSinkEndpointID)
	}
	newSinkNode, ok := c.reg.GetNode(newSinkEP.NodeID)
	if !ok || newSinkNode.Status != domain.NodeOnline {
		return domain.Route{}, fmt.Errorf("%w: new_sink node=%s", ErrNodeOffline, newSinkEP.NodeID)
	}
	token, err := newSessionToken()
	if err != nil {
		return domain.Route{}, err
	}

	c.mu.Lock()
	rt, exists := c.routes[routeID]
	if !exists {
		c.mu.Unlock()
		return domain.Route{}, ErrRouteNotFound
	}
	oldSinkRef := rt.SinkRef
	oldEpoch := rt.Epoch
	c.nextEpoch++
	rt.Epoch = c.nextEpoch
	rt.SinkRef = newSinkEP.EndpointID
	rt.Status = domain.RouteSwitching
	rt.UpdatedAt = time.Now().UTC()
	c.routes[routeID] = rt
	disp := c.dispatcher
	c.mu.Unlock()

	if disp != nil {
		srcEP, srcOK := c.reg.GetEndpoint(rt.SourceRef)
		if srcOK {
			if srcNode, ok := c.reg.GetNode(srcEP.NodeID); ok {
				// 1. Open playback on new AP sink first (Make-Before-Break for audio).
				_ = disp.SendRouteCommand(ctx, RouteCommand{
					TargetNodeID:    newSinkNode.NodeID,
					Action:          "START",
					RouteID:         rt.RouteID,
					Epoch:           rt.Epoch,
					LocalEndpointID: newSinkEP.EndpointID,
					MediaType:       rt.MediaType,
					LocalDirection:  domain.DirectionSink,
					ShareMode:       rt.ShareMode,
					PeerNodeID:      srcNode.NodeID,
					PeerAddrs:       srcNode.DataPlaneAddrs,
					PeerFingerprint: srcNode.CertFingerprint,
					SessionToken:    token,
					ModifierProfile: rt.ModifierProfile,
				})
				// 2. Redirect consumer loopback source to the new AP sink.
				_ = disp.SendRouteCommand(ctx, RouteCommand{
					TargetNodeID:    srcEP.NodeID,
					Action:          "HANDOVER",
					RouteID:         rt.RouteID,
					Epoch:           rt.Epoch,
					LocalEndpointID: srcEP.EndpointID,
					MediaType:       rt.MediaType,
					LocalDirection:  domain.DirectionSource,
					ShareMode:       rt.ShareMode,
					PeerNodeID:      newSinkNode.NodeID,
					PeerAddrs:       newSinkNode.DataPlaneAddrs,
					PeerFingerprint: newSinkNode.CertFingerprint,
					SessionToken:    token,
					ModifierProfile: rt.ModifierProfile,
				})
			}
		}
		// 3. Stop previous AP sink cleanly.
		if oldSinkEP, ok := c.reg.GetEndpoint(oldSinkRef); ok && oldSinkEP.NodeID != newSinkNode.NodeID {
			_ = disp.SendRouteCommand(ctx, RouteCommand{
				TargetNodeID:    oldSinkEP.NodeID,
				Action:          "STOP",
				RouteID:         rt.RouteID,
				Epoch:           oldEpoch,
				LocalEndpointID: oldSinkEP.EndpointID,
				MediaType:       rt.MediaType,
				LocalDirection:  domain.DirectionSink,
			})
		}
	}

	if c.repo != nil {
		_ = c.repo.SaveRoute(ctx, rt)
	}
	c.emit("route.updated", rt)
	return rt, nil
}

func (c *coordinator) ListRoutes() []domain.Route {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]domain.Route, 0, len(c.routes))
	for _, rt := range c.routes {
		out = append(out, rt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RouteID < out[j].RouteID })
	return out
}

func (c *coordinator) stopSinkFirst(ctx context.Context, disp CommandDispatcher, rt domain.Route, stopSource bool) {
	if disp == nil {
		return
	}
	if sinkEP, ok := c.reg.GetEndpoint(rt.SinkRef); ok {
		_ = disp.SendRouteCommand(ctx, RouteCommand{
			TargetNodeID:    sinkEP.NodeID,
			Action:          "STOP",
			RouteID:         rt.RouteID,
			Epoch:           rt.Epoch,
			LocalEndpointID: sinkEP.EndpointID,
			MediaType:       rt.MediaType,
			LocalDirection:  domain.DirectionSink,
		})
	}
	if stopSource {
		if srcEP, ok := c.reg.GetEndpoint(rt.SourceRef); ok {
			_ = disp.SendRouteCommand(ctx, RouteCommand{
				TargetNodeID:    srcEP.NodeID,
				Action:          "STOP",
				RouteID:         rt.RouteID,
				Epoch:           rt.Epoch,
				LocalEndpointID: srcEP.EndpointID,
				MediaType:       rt.MediaType,
				LocalDirection:  domain.DirectionSource,
			})
		}
	}
}

func (c *coordinator) stopRoutePeers(ctx context.Context, disp CommandDispatcher, rt domain.Route) {
	c.stopSinkFirst(ctx, disp, rt, true)
}

func (c *coordinator) emit(eventType string, rt domain.Route) {
	if c.onEvent != nil {
		c.onEvent(eventType, rt)
	}
}

func newSessionToken() ([]byte, error) {
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return nil, err
	}
	return tok, nil
}

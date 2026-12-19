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

func (c *coordinator) CreateRoute(ctx context.Context, in CreateRouteInput) (domain.Route, error) {
	srcEP, srcNode, ok := c.reg.ResolveSourceEndpoint(in.SourceRef)
	if !ok {
		return domain.Route{}, fmt.Errorf("%w: source=%s", ErrEndpointNotFound, in.SourceRef)
	}
	sinkEP, ok := c.reg.GetEndpoint(in.SinkRef)
	if !ok {
		return domain.Route{}, fmt.Errorf("%w: sink=%s", ErrEndpointNotFound, in.SinkRef)
	}
	sinkNode, ok := c.reg.GetNode(sinkEP.NodeID)
	if !ok || sinkNode.Status != domain.NodeOnline {
		return domain.Route{}, fmt.Errorf("%w: sink node=%s", ErrNodeOffline, sinkEP.NodeID)
	}
	if srcNode.Status != domain.NodeOnline {
		return domain.Route{}, fmt.Errorf("%w: source node=%s", ErrNodeOffline, srcNode.NodeID)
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

	token, err := newSessionToken()
	if err != nil {
		return domain.Route{}, err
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
		// Authorize Sink BEFORE telling Source to dial & grab.
		sinkCmd := RouteCommand{
			TargetNodeID:    sinkNode.NodeID,
			Action:          "START",
			RouteID:         rt.RouteID,
			Epoch:           rt.Epoch,
			LocalEndpointID: sinkEP.EndpointID,
			MediaType:       rt.MediaType,
			LocalDirection:  domain.DirectionSink,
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
			MediaType:       rt.MediaType,
			LocalDirection:  domain.DirectionSource,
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
	// Step 1: stop all currently active routes originating from this source endpoint.
	c.mu.Lock()
	var prevRoutes []domain.Route
	for id, rt := range c.routes {
		if rt.SourceRef == in.SourceEndpointID && (rt.Status == domain.RouteActive || rt.Status == domain.RoutePending || rt.Status == domain.RouteSwitching) {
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
		c.stopSinkFirst(ctx, disp, old, in.TargetSinkID == "" || strings.EqualFold(in.TargetSinkID, "LOCAL"))
		if c.repo != nil {
			_ = c.repo.SaveRoute(ctx, old)
		}
		c.emit("route.updated", old)
	}

	if in.TargetSinkID == "" || strings.EqualFold(in.TargetSinkID, "LOCAL") {
		return nil, nil
	}

	rt, err := c.CreateRoute(ctx, CreateRouteInput{
		SourceRef:       in.SourceEndpointID,
		SinkRef:         in.TargetSinkID,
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
	c.nextEpoch++
	rt.Epoch = c.nextEpoch
	rt.SourceRef = newSrcEP.EndpointID
	rt.Status = domain.RouteSwitching
	rt.UpdatedAt = time.Now().UTC()
	c.routes[routeID] = rt
	disp := c.dispatcher
	c.mu.Unlock()

	if disp != nil {
		if sinkEP, ok := c.reg.GetEndpoint(rt.SinkRef); ok {
			_ = disp.SendRouteCommand(ctx, RouteCommand{
				TargetNodeID:    sinkEP.NodeID,
				Action:          "HANDOVER",
				RouteID:         rt.RouteID,
				Epoch:           rt.Epoch,
				LocalEndpointID: sinkEP.EndpointID,
				MediaType:       rt.MediaType,
				LocalDirection:  domain.DirectionSink,
				PeerNodeID:      newSrcNode.NodeID,
				PeerAddrs:       newSrcNode.DataPlaneAddrs,
				PeerFingerprint: newSrcNode.CertFingerprint,
				SessionToken:    token,
				ModifierProfile: rt.ModifierProfile,
			})
		}
		if sinkEP, ok := c.reg.GetEndpoint(rt.SinkRef); ok {
			if sinkNode, ok := c.reg.GetNode(sinkEP.NodeID); ok {
				_ = disp.SendRouteCommand(ctx, RouteCommand{
					TargetNodeID:    newSrcNode.NodeID,
					Action:          "START",
					RouteID:         rt.RouteID,
					Epoch:           rt.Epoch,
					LocalEndpointID: newSrcEP.EndpointID,
					MediaType:       rt.MediaType,
					LocalDirection:  domain.DirectionSource,
					PeerNodeID:      sinkNode.NodeID,
					PeerAddrs:       sinkNode.DataPlaneAddrs,
					PeerFingerprint: sinkNode.CertFingerprint,
					SessionToken:    token,
					ModifierProfile: rt.ModifierProfile,
				})
			}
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

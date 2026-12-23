package registry

import (
	"context"
	"sort"
	"sync"
	"time"

	"antport/internal/hub/domain"
	"antport/internal/hub/store"
)

type memRegistry struct {
	mu          sync.RWMutex
	store       store.Repository
	nodes       map[string]domain.AgentNode
	endpoints   map[string]domain.Endpoint
	subscribers map[uint64]chan TopologyEvent
	nextSubID   uint64
}

// NewMemoryRegistry creates a concurrency-safe Registry optionally backed by store.Repository.
func NewMemoryRegistry(repo store.Repository) Registry {
	r := &memRegistry{
		store:       repo,
		nodes:       make(map[string]domain.AgentNode),
		endpoints:   make(map[string]domain.Endpoint),
		subscribers: make(map[uint64]chan TopologyEvent),
	}
	if repo != nil {
		if saved, err := repo.ListNodes(context.Background()); err == nil {
			for _, n := range saved {
				// Restore persisted nodes as OFFLINE until their live stream reconnects.
				n.Status = domain.NodeOffline
				r.nodes[n.NodeID] = n
				for _, ep := range n.Endpoints {
					ep.State = "UNAVAILABLE"
					r.endpoints[ep.EndpointID] = ep
				}
			}
		}
	}
	return r
}

func (r *memRegistry) RegisterAgent(ctx context.Context, node domain.AgentNode) error {
	now := time.Now().UTC()
	node.Status = domain.NodeOnline
	node.LastSeenAt = now
	for i := range node.Endpoints {
		node.Endpoints[i].NodeID = node.NodeID
		if node.Endpoints[i].State == "" {
			node.Endpoints[i].State = "IDLE"
		}
	}

	r.mu.Lock()
	// Remove stale endpoints previously owned by this node.
	if old, ok := r.nodes[node.NodeID]; ok {
		for _, ep := range old.Endpoints {
			delete(r.endpoints, ep.EndpointID)
		}
	}
	r.nodes[node.NodeID] = cloneNode(node)
	for _, ep := range node.Endpoints {
		r.endpoints[ep.EndpointID] = ep
	}
	r.publishLocked(TopologyEvent{
		Type:      "node.online",
		Timestamp: now,
		NodeID:    node.NodeID,
		Payload:   cloneNode(node),
	})
	r.mu.Unlock()

	if r.store != nil {
		return r.store.UpsertNode(ctx, node)
	}
	return nil
}

func (r *memRegistry) MarkOffline(ctx context.Context, nodeID string) error {
	now := time.Now().UTC()
	r.mu.Lock()
	node, ok := r.nodes[nodeID]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	node.Status = domain.NodeOffline
	node.LastSeenAt = now
	for i := range node.Endpoints {
		node.Endpoints[i].State = "UNAVAILABLE"
		r.endpoints[node.Endpoints[i].EndpointID] = node.Endpoints[i]
	}
	r.nodes[nodeID] = node
	r.publishLocked(TopologyEvent{
		Type:      "node.offline",
		Timestamp: now,
		NodeID:    nodeID,
		Payload:   cloneNode(node),
	})
	r.mu.Unlock()

	if r.store != nil {
		return r.store.UpsertNode(ctx, node)
	}
	return nil
}

func (r *memRegistry) DeleteNode(ctx context.Context, nodeID string) error {
	r.mu.Lock()
	if node, ok := r.nodes[nodeID]; ok {
		for _, ep := range node.Endpoints {
			delete(r.endpoints, ep.EndpointID)
		}
		delete(r.nodes, nodeID)
	}
	r.publishLocked(TopologyEvent{
		Type:      "node.offline",
		Timestamp: time.Now().UTC(),
		NodeID:    nodeID,
		Payload:   map[string]string{"node_id": nodeID, "deleted": "true"},
	})
	r.mu.Unlock()
	if r.store != nil {
		return r.store.DeleteNode(ctx, nodeID)
	}
	return nil
}

func (r *memRegistry) RecordHeartbeat(ctx context.Context, nodeID string, ctrlRTTUS int32, routeRTTs map[uint32]int32) error {
	_ = ctx
	now := time.Now().UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	node, ok := r.nodes[nodeID]
	if !ok {
		return nil
	}
	node.Status = domain.NodeOnline
	node.CtrlRTTUS = ctrlRTTUS
	node.LastSeenAt = now
	r.nodes[nodeID] = node
	r.publishLocked(TopologyEvent{
		Type:      "metrics.rtt",
		Timestamp: now,
		NodeID:    nodeID,
		Payload: map[string]any{
			"node_id":            nodeID,
			"ctrl_rtt_us":        ctrlRTTUS,
			"route_peer_rtt_us":  routeRTTs,
		},
	})
	return nil
}

func (r *memRegistry) SyncEndpoints(ctx context.Context, nodeID string, fullReplace bool, upsert []domain.Endpoint, removeIDs []string) error {
	now := time.Now().UTC()
	r.mu.Lock()
	node, ok := r.nodes[nodeID]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	epMap := make(map[string]domain.Endpoint, len(node.Endpoints)+len(upsert))
	if !fullReplace {
		for _, ep := range node.Endpoints {
			epMap[ep.EndpointID] = ep
		}
	} else {
		for _, ep := range node.Endpoints {
			delete(r.endpoints, ep.EndpointID)
		}
	}
	for _, id := range removeIDs {
		delete(epMap, id)
		delete(r.endpoints, id)
	}
	for _, ep := range upsert {
		ep.NodeID = nodeID
		if ep.State == "" {
			ep.State = "IDLE"
		}
		epMap[ep.EndpointID] = ep
		r.endpoints[ep.EndpointID] = ep
	}
	list := make([]domain.Endpoint, 0, len(epMap))
	for _, ep := range epMap {
		list = append(list, ep)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].EndpointID < list[j].EndpointID })
	node.Endpoints = list
	node.LastSeenAt = now
	r.nodes[nodeID] = node
	r.publishLocked(TopologyEvent{
		Type:      "endpoint.updated",
		Timestamp: now,
		NodeID:    nodeID,
		Payload:   cloneNode(node),
	})
	r.mu.Unlock()

	if r.store != nil {
		return r.store.UpsertNode(ctx, node)
	}
	return nil
}

func (r *memRegistry) GetNode(nodeID string) (domain.AgentNode, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n, ok := r.nodes[nodeID]
	if !ok {
		return domain.AgentNode{}, false
	}
	return cloneNode(n), true
}

func (r *memRegistry) ListNodes() []domain.AgentNode {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]domain.AgentNode, 0, len(r.nodes))
	for _, n := range r.nodes {
		out = append(out, cloneNode(n))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (r *memRegistry) GetEndpoint(endpointID string) (domain.Endpoint, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ep, ok := r.endpoints[endpointID]
	return ep, ok
}

func (r *memRegistry) ResolveSourceEndpoint(sourceRef string) (domain.Endpoint, domain.AgentNode, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if ep, ok := r.endpoints[sourceRef]; ok {
		node, nok := r.nodes[ep.NodeID]
		return ep, cloneNode(node), nok
	}
	// Fallback: resolve by LogicalDevice ID (Phase 3 roaming anchor).
	for _, ep := range r.endpoints {
		if ep.DeviceID == sourceRef && ep.Direction == domain.DirectionSource {
			node, nok := r.nodes[ep.NodeID]
			if nok && node.Status == domain.NodeOnline {
				return ep, cloneNode(node), true
			}
		}
	}
	return domain.Endpoint{}, domain.AgentNode{}, false
}

func (r *memRegistry) Subscribe() (<-chan TopologyEvent, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextSubID++
	id := r.nextSubID
	ch := make(chan TopologyEvent, 64)
	r.subscribers[id] = ch
	unsub := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if c, ok := r.subscribers[id]; ok {
			delete(r.subscribers, id)
			close(c)
		}
	}
	return ch, unsub
}

func (r *memRegistry) publishLocked(evt TopologyEvent) {
	for _, ch := range r.subscribers {
		select {
		case ch <- evt:
		default:
			// Drop oldest burst event for slow consumers rather than stalling control plane.
		}
	}
}

func (r *memRegistry) UpdateBluetoothDevices(ctx context.Context, nodeID string, devices []domain.BTDeviceInfo) error {
	now := time.Now().UTC()
	r.mu.Lock()
	node, ok := r.nodes[nodeID]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	node.BluetoothDevices = append([]domain.BTDeviceInfo(nil), devices...)
	node.LastSeenAt = now
	r.nodes[nodeID] = node
	r.publishLocked(TopologyEvent{
		Type:      "endpoint.updated",
		Timestamp: now,
		NodeID:    nodeID,
		Payload:   cloneNode(node),
	})
	r.mu.Unlock()
	if r.store != nil {
		return r.store.UpsertNode(ctx, node)
	}
	return nil
}

func (r *memRegistry) UpdateAudioDevices(ctx context.Context, nodeID string, devices []domain.AudioDeviceInfo) error {
	now := time.Now().UTC()
	r.mu.Lock()
	node, ok := r.nodes[nodeID]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	node.AudioDevices = append([]domain.AudioDeviceInfo(nil), devices...)
	node.LastSeenAt = now
	r.nodes[nodeID] = node
	r.publishLocked(TopologyEvent{
		Type:      "endpoint.updated",
		Timestamp: now,
		NodeID:    nodeID,
		Payload:   cloneNode(node),
	})
	r.mu.Unlock()
	if r.store != nil {
		return r.store.UpsertNode(ctx, node)
	}
	return nil
}

func (r *memRegistry) UpdateBTAdapter(ctx context.Context, nodeID string, adapter domain.BTAdapterCapability) error {
	now := time.Now().UTC()
	adapter.UpdatedAt = now
	r.mu.Lock()
	node, ok := r.nodes[nodeID]
	if !ok {
		r.mu.Unlock()
		return nil
	}
	cp := adapter
	node.BTAdapter = &cp
	node.LastSeenAt = now
	r.nodes[nodeID] = node
	r.publishLocked(TopologyEvent{
		Type:      "endpoint.updated",
		Timestamp: now,
		NodeID:    nodeID,
		Payload:   cloneNode(node),
	})
	r.mu.Unlock()
	if r.store != nil {
		return r.store.UpsertNode(ctx, node)
	}
	return nil
}

func cloneNode(n domain.AgentNode) domain.AgentNode {
	if n.DataPlaneAddrs != nil {
		n.DataPlaneAddrs = append([]string(nil), n.DataPlaneAddrs...)
	}
	if n.Endpoints != nil {
		eps := make([]domain.Endpoint, len(n.Endpoints))
		copy(eps, n.Endpoints)
		n.Endpoints = eps
	}
	if n.BluetoothDevices != nil {
		bts := make([]domain.BTDeviceInfo, len(n.BluetoothDevices))
		copy(bts, n.BluetoothDevices)
		n.BluetoothDevices = bts
	}
	if n.AudioDevices != nil {
		aud := make([]domain.AudioDeviceInfo, len(n.AudioDevices))
		copy(aud, n.AudioDevices)
		n.AudioDevices = aud
	}
	if n.BTAdapter != nil {
		cp := *n.BTAdapter
		n.BTAdapter = &cp
	}
	return n
}

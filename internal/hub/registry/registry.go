package registry

import (
	"context"
	"time"

	"antport/internal/hub/domain"
)

// TopologyEvent is emitted whenever live node or endpoint state changes.
type TopologyEvent struct {
	Type      string
	Timestamp time.Time
	NodeID    string
	Payload   any
}

// Registry maintains the live concurrency-safe in-memory view of online Agents and Endpoints.
type Registry interface {
	RegisterAgent(ctx context.Context, node domain.AgentNode) error
	MarkOffline(ctx context.Context, nodeID string) error
	RecordHeartbeat(ctx context.Context, nodeID string, ctrlRTTUS int32, routeRTTs map[uint32]int32) error
	SyncEndpoints(ctx context.Context, nodeID string, fullReplace bool, upsert []domain.Endpoint, removeIDs []string) error

	GetNode(nodeID string) (domain.AgentNode, bool)
	ListNodes() []domain.AgentNode
	GetEndpoint(endpointID string) (domain.Endpoint, bool)
	ResolveSourceEndpoint(sourceRef string) (domain.Endpoint, domain.AgentNode, bool)

	Subscribe() (<-chan TopologyEvent, func())
}

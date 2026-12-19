package control

import (
	"context"

	"antport/internal/hub/router"
)

// Server hosts antportd's mTLS control and enrollment listeners.
type Server interface {
	router.CommandDispatcher
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	IsConnected(nodeID string) bool
}

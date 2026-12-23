package control

import (
	"context"

	"antport/internal/hub/roaming"
	"antport/internal/hub/router"
)

// Server hosts antportd's mTLS control and enrollment listeners.
type Server interface {
	router.CommandDispatcher
	roaming.APDispatcher
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	IsConnected(nodeID string) bool
}

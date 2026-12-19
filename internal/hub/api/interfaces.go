package api

import (
	"context"
	"net/http"
)

// EventMessage is pushed over /ws/v1/events to decoupled Vue 3 WebUI clients.
type EventMessage struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	Payload   any    `json:"payload"`
}

// EventBroadcaster fans out real-time topology & route updates to connected WebSocket clients.
type EventBroadcaster interface {
	Publish(evt EventMessage)
	ServeWS(w http.ResponseWriter, r *http.Request)
}

// Server exposes antportd's decoupled HTTP REST (/api/v1/*), WebSocket (/ws/v1/events),
// and optional static/embedded Vue frontend assets.
type Server interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

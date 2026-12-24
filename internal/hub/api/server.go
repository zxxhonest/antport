package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
	"antport/internal/hub/roaming"
	"antport/internal/hub/router"
	"antport/internal/hub/store"
	"antport/internal/security"
	"antport/pkg/version"
	"antport/web"
)

// Options configures the antportd HTTP REST + WebSocket API server.
type Options struct {
	ListenAddr     string
	HubAdvertise   string // Control port address returned with enrollment tokens
	WebDir         string
	AllowedOrigins []string
	TokenTTL       time.Duration
	EscapeHotkey   string
	CA             security.HubCA
	Registry       registry.Registry
	Coordinator    router.Coordinator
	Dispatcher     router.CommandDispatcher
	Roaming        roaming.Orchestrator
	Repo           store.Repository
	Broadcaster    EventBroadcaster
	Logger         *slog.Logger
}

type httpServer struct {
	opts   Options
	server *http.Server
	logger *slog.Logger
	addr   string
}

// NewServer constructs antportd's decoupled REST/WebSocket API server.
func NewServer(opts Options) Server {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Broadcaster == nil {
		opts.Broadcaster = NewEventBroadcaster()
	}
	if opts.TokenTTL <= 0 {
		opts.TokenTTL = 10 * time.Minute
	}
	if opts.EscapeHotkey == "" {
		opts.EscapeHotkey = "RShift+RShift"
	}
	s := &httpServer{opts: opts, logger: opts.Logger}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/health", s.handleHealth)
	mux.HandleFunc("/api/v1/nodes", s.handleNodes)
	mux.HandleFunc("/api/v1/nodes/", s.handleNodeByID)
	mux.HandleFunc("/api/v1/routes", s.handleRoutes)
	mux.HandleFunc("/api/v1/routes/switch", s.handleSwitchRoute)
	mux.HandleFunc("/api/v1/routes/", s.handleRouteByID)
	mux.HandleFunc("/api/v1/hotkeys", s.handleHotkeys)
	mux.HandleFunc("/api/v1/tokens", s.handleTokens)
	mux.HandleFunc("/api/v1/roaming/config", s.handleRoamingConfig)
	mux.HandleFunc("/api/v1/roaming/cluster/apply-identity", s.handleClusterApplyIdentity)
	mux.HandleFunc("/api/v1/roaming/cluster/generate-static-addr", s.handleGenerateStaticAddr)
	mux.HandleFunc("/api/v1/roaming/devices", s.handleRoamingDevices)
	mux.HandleFunc("/api/v1/roaming/devices/onboard", s.handleRoamingOnboard)
	mux.HandleFunc("/api/v1/roaming/devices/", s.handleRoamingDeviceByID)
	mux.HandleFunc("/api/v1/roaming/rssi", s.handleRoamingRSSI)
	mux.HandleFunc("/ws/v1/events", s.opts.Broadcaster.ServeWS)
	mux.Handle("/", s.spaHandler())

	s.server = &http.Server{
		Addr:    opts.ListenAddr,
		Handler: s.withCORS(mux),
	}
	return s
}

func (s *httpServer) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.opts.ListenAddr)
	if err != nil {
		return err
	}
	s.addr = ln.Addr().String()
	s.logger.Info("http api & webui listening", "addr", s.addr)

	// Bridge live Registry events into WebSocket clients.
	if s.opts.Registry != nil && s.opts.Broadcaster != nil {
		ch, unsub := s.opts.Registry.Subscribe()
		go func() {
			defer unsub()
			for {
				select {
				case <-ctx.Done():
					return
				case evt, ok := <-ch:
					if !ok {
						return
					}
					if s.opts.Roaming != nil {
						s.opts.Roaming.HandleNodeEvent(ctx, evt)
					}
					payload := evt.Payload
					if node, ok := payload.(domain.AgentNode); ok {
						payload = s.sanitizeNode(node)
					}
					s.opts.Broadcaster.Publish(EventMessage{
						Type:      evt.Type,
						Timestamp: evt.Timestamp.Format(time.RFC3339Nano),
						Payload:   payload,
					})
				}
			}
		}()
	}

	go func() {
		if err := s.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Error("http server error", "err", err)
		}
	}()
	return nil
}

func (s *httpServer) Stop(ctx context.Context) error {
	return s.server.Shutdown(ctx)
}

func (s *httpServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	nodes := s.opts.Registry.ListNodes()
	online := 0
	for _, n := range nodes {
		if n.Status == domain.NodeOnline {
			online++
		}
	}
	roamingCount := 0
	if s.opts.Roaming != nil {
		roamingCount = len(s.opts.Roaming.ListDevices())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":                "ok",
		"version":               version.Get(),
		"nodes_total":           len(nodes),
		"nodes_online":          online,
		"routes_total":          len(s.opts.Coordinator.ListRoutes()),
		"roaming_devices_total": roamingCount,
	})
}

func (s *httpServer) handleNodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	nodes := s.opts.Registry.ListNodes()
	for i := range nodes {
		nodes[i] = s.sanitizeNode(nodes[i])
	}
	writeJSON(w, http.StatusOK, nodes)
}

func (s *httpServer) handleNodeByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/nodes/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	nodeID := parts[0]
	if len(parts) == 2 && parts[1] == "bt-identity" {
		s.handleNodeBTIdentity(w, r, nodeID)
		return
	}
	if len(parts) > 1 {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		node, ok := s.opts.Registry.GetNode(nodeID)
		if !ok {
			http.Error(w, "node not found", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, s.sanitizeNode(node))
	case http.MethodDelete:
		node, ok := s.opts.Registry.GetNode(nodeID)
		if !ok {
			http.Error(w, "node not found", http.StatusNotFound)
			return
		}
		if node.Status == domain.NodeOnline {
			http.Error(w, "cannot delete online node", http.StatusConflict)
			return
		}
		type deleter interface {
			DeleteNode(ctx context.Context, nodeID string) error
		}
		if d, ok := s.opts.Registry.(deleter); ok {
			if err := d.DeleteNode(r.Context(), nodeID); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		} else if s.opts.Repo != nil {
			_ = s.opts.Repo.DeleteNode(r.Context(), nodeID)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *httpServer) handleRoutes(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.opts.Coordinator.ListRoutes())
	case http.MethodPost:
		var req struct {
			SourceRef       string                 `json:"source_ref"`
			SinkRef         string                 `json:"sink_ref"`
			TargetNodeID    string                 `json:"target_node_id"`
			ShareMode       domain.ShareMode       `json:"share_mode"`
			ModifierProfile domain.ModifierProfile `json:"modifier_profile"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		rt, err := s.opts.Coordinator.CreateRoute(r.Context(), router.CreateRouteInput{
			SourceRef:       req.SourceRef,
			SinkRef:         req.SinkRef,
			TargetNodeID:    req.TargetNodeID,
			ShareMode:       req.ShareMode,
			ModifierProfile: req.ModifierProfile,
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusCreated, rt)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *httpServer) handleSwitchRoute(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		SourceEndpointID     string                 `json:"source_endpoint_id"`
		TargetSinkEndpointID string                 `json:"target_sink_endpoint_id"`
		TargetNodeID         string                 `json:"target_node_id"`
		ShareMode            domain.ShareMode       `json:"share_mode"`
		ModifierProfile      domain.ModifierProfile `json:"modifier_profile"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	rt, err := s.opts.Coordinator.SwitchHIDTarget(r.Context(), router.SwitchRouteInput{
		SourceEndpointID: req.SourceEndpointID,
		TargetSinkID:     req.TargetSinkEndpointID,
		TargetNodeID:     req.TargetNodeID,
		ShareMode:        req.ShareMode,
		ModifierProfile:  req.ModifierProfile,
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if rt == nil {
		writeJSON(w, http.StatusOK, map[string]any{"status": "LOCAL"})
		return
	}
	writeJSON(w, http.StatusOK, rt)
}

func (s *httpServer) handleRouteByID(w http.ResponseWriter, r *http.Request) {
	idStr := strings.TrimPrefix(r.URL.Path, "/api/v1/routes/")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		http.Error(w, "invalid route_id", http.StatusBadRequest)
		return
	}
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := s.opts.Coordinator.DeleteRoute(r.Context(), uint32(id)); err != nil {
		if errors.Is(err, router.ErrRouteNotFound) {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *httpServer) handleHotkeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if s.opts.Repo == nil {
			writeJSON(w, http.StatusOK, []domain.HotkeySlot{})
			return
		}
		slots, err := s.opts.Repo.ListHotkeySlots(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, slots)
	case http.MethodPut:
		var slots []domain.HotkeySlot
		if err := json.NewDecoder(r.Body).Decode(&slots); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		if s.opts.Repo != nil {
			if err := s.opts.Repo.ReplaceHotkeySlots(r.Context(), slots); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if s.opts.Dispatcher != nil {
			for _, n := range s.opts.Registry.ListNodes() {
				if n.Status == domain.NodeOnline {
					_ = s.opts.Dispatcher.PushHotkeyConfig(r.Context(), n.NodeID, s.opts.EscapeHotkey, slots)
				}
			}
		}
		writeJSON(w, http.StatusOK, slots)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *httpServer) handleTokens(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		TTLSeconds int `json:"ttl_seconds"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	ttl := s.opts.TokenTTL
	if req.TTLSeconds > 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}
	tok, err := s.opts.CA.CreateToken(r.Context(), ttl)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":      tok.Token,
		"expires_at": tok.ExpiresAt.Format(time.RFC3339),
		"hub_addr":   s.opts.HubAdvertise,
	})
}

func (s *httpServer) sanitizeNode(node domain.AgentNode) domain.AgentNode {
	if s.opts.Roaming == nil {
		return node
	}
	return roaming.StripRoamingDevicesFromNode(node, s.opts.Roaming.RoamingMACSet())
}

func (s *httpServer) requireRoaming(w http.ResponseWriter) bool {
	if s.opts.Roaming == nil {
		http.Error(w, "roaming orchestrator not configured", http.StatusServiceUnavailable)
		return false
	}
	return true
}

func writeRoamingErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, roaming.ErrDeviceNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, roaming.ErrInvalidMAC),
		errors.Is(err, roaming.ErrAddrTypeInvalid),
		errors.Is(err, roaming.ErrAddrFormatInvalid):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case errors.Is(err, roaming.ErrAPDispatcherMissing):
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, roaming.ErrAPNotSupported),
		errors.Is(err, roaming.ErrAPEndpointMissing),
		errors.Is(err, roaming.ErrConsumerNodeOffline),
		errors.Is(err, roaming.ErrNodeNotFound),
		errors.Is(err, roaming.ErrHandoverNotReady):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (s *httpServer) handleRoamingConfig(w http.ResponseWriter, r *http.Request) {
	if !s.requireRoaming(w) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, s.opts.Roaming.GetConfig())
	case http.MethodPut:
		var cfg domain.RoamingClusterConfig
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		updated, err := s.opts.Roaming.UpdateConfig(r.Context(), cfg)
		if err != nil {
			writeRoamingErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, updated)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *httpServer) handleRoamingDevices(w http.ResponseWriter, r *http.Request) {
	if !s.requireRoaming(w) {
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.opts.Roaming.ListDevices())
}

func (s *httpServer) handleRoamingOnboard(w http.ResponseWriter, r *http.Request) {
	if !s.requireRoaming(w) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req roaming.OnboardRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	dev, err := s.opts.Roaming.OnboardDevice(r.Context(), req)
	if err != nil {
		writeRoamingErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, dev)
}

func (s *httpServer) handleRoamingDeviceByID(w http.ResponseWriter, r *http.Request) {
	if !s.requireRoaming(w) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/roaming/devices/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	deviceID := parts[0]

	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			dev, ok := s.opts.Roaming.GetDevice(deviceID)
			if !ok {
				http.Error(w, roaming.ErrDeviceNotFound.Error(), http.StatusNotFound)
				return
			}
			writeJSON(w, http.StatusOK, dev)
		case http.MethodDelete:
			if err := s.opts.Roaming.RemoveDevice(r.Context(), deviceID); err != nil {
				writeRoamingErr(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	if len(parts) == 2 && parts[1] == "assign" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req roaming.AssignConsumerRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		dev, err := s.opts.Roaming.AssignConsumer(r.Context(), deviceID, req)
		if err != nil {
			writeRoamingErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, dev)
		return
	}

	if len(parts) == 2 && parts[1] == "handover" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			TargetAPNodeID string `json:"target_ap_node_id"`
			Reason         string `json:"reason,omitempty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		dev, err := s.opts.Roaming.HandoverDevice(r.Context(), deviceID, req.TargetAPNodeID, req.Reason)
		if err != nil {
			writeRoamingErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, dev)
		return
	}

	if len(parts) == 2 && parts[1] == "auto-sync-bonding" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := s.opts.Roaming.RequestAutoSyncBonding(r.Context(), deviceID); err != nil {
			writeRoamingErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "syncing", "device_id": deviceID})
		return
	}

	if len(parts) == 2 && parts[1] == "push-cached-bonding" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if err := s.opts.Roaming.PushCachedBonding(r.Context(), deviceID); err != nil {
			writeRoamingErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "pushed", "device_id": deviceID})
		return
	}

	if len(parts) == 2 && parts[1] == "bonding" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var st domain.BondingState
		if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
			http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.opts.Roaming.SaveAndSyncBondingState(r.Context(), deviceID, st); err != nil {
			writeRoamingErr(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "synced", "device_id": deviceID})
		return
	}

	http.NotFound(w, r)
}

func (s *httpServer) handleNodeBTIdentity(w http.ResponseWriter, r *http.Request, nodeID string) {
	if !s.requireRoaming(w) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req roaming.IdentityCommandRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	cmd, err := s.opts.Roaming.ApplyIdentityToNode(r.Context(), nodeID, req)
	if err != nil {
		writeRoamingErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"node_id":    nodeID,
		"request_id": cmd.RequestID,
		"addr":       cmd.Addr,
		"addr_type":  cmd.AddrType,
		"status":     "APPLYING",
	})
}

func (s *httpServer) handleClusterApplyIdentity(w http.ResponseWriter, r *http.Request) {
	if !s.requireRoaming(w) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		NodeIDs  []string `json:"node_ids,omitempty"`
		Addr     string   `json:"addr,omitempty"`
		AddrType string   `json:"addr_type,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.opts.Roaming.ApplyClusterIdentity(r.Context(), req.NodeIDs, req.Addr, req.AddrType)
	if err != nil {
		writeRoamingErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *httpServer) handleGenerateStaticAddr(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"addr":      domain.GenerateStaticRandomMAC(),
		"addr_type": "random",
	})
}

func (s *httpServer) handleRoamingRSSI(w http.ResponseWriter, r *http.Request) {
	if !s.requireRoaming(w) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var obs []roaming.RssiObservation
	if err := json.NewDecoder(r.Body).Decode(&obs); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	decisions, err := s.opts.Roaming.IngestRSSI(r.Context(), obs)
	if err != nil {
		writeRoamingErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"ingested":  len(obs),
		"decisions": decisions,
	})
}

func (s *httpServer) withCORS(next http.Handler) http.Handler {
	allowAll := len(s.opts.AllowedOrigins) == 0
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && (allowAll || containsOrigin(s.opts.AllowedOrigins, origin)) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *httpServer) spaHandler() http.Handler {
	if embedded, err := web.Assets(); err == nil {
		return spaFSHandler(embedded)
	}
	if s.opts.WebDir != "" {
		if info, err := os.Stat(s.opts.WebDir); err == nil && info.IsDir() {
			return spaFSHandler(os.DirFS(s.opts.WebDir))
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"service": "antportd",
			"status":  "api-only (build Vue frontend into web/dist or run Vite dev server)",
			"version": version.Get(),
		})
	})
}

func spaFSHandler(fsys fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(fsys))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		clean := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(r.URL.Path)), "/")
		if clean == "" {
			clean = "index.html"
		}
		if _, err := fs.Stat(fsys, clean); err != nil {
			index, rerr := fs.ReadFile(fsys, "index.html")
			if rerr != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(index)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

func containsOrigin(allowed []string, origin string) bool {
	for _, a := range allowed {
		if a == "*" || strings.EqualFold(a, origin) {
			return true
		}
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

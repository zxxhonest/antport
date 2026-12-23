package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"antport/internal/config"
	"antport/internal/hub/api"
	"antport/internal/hub/control"
	"antport/internal/hub/domain"
	"antport/internal/hub/registry"
	"antport/internal/hub/roaming"
	"antport/internal/hub/router"
	"antport/internal/hub/store"
	"antport/internal/security"
	"antport/pkg/version"
)

func main() {
	cmd := "serve"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd = args[0]
		args = args[1:]
	}

	switch cmd {
	case "serve":
		if err := runServe(args); err != nil {
			fmt.Fprintf(os.Stderr, "antportd serve failed: %v\n", err)
			os.Exit(1)
		}
	case "token":
		if err := runToken(args); err != nil {
			fmt.Fprintf(os.Stderr, "antportd token failed: %v\n", err)
			os.Exit(1)
		}
	case "status":
		if err := runStatus(args); err != nil {
			fmt.Fprintf(os.Stderr, "antportd status failed: %v\n", err)
			os.Exit(1)
		}
	case "link":
		if err := runLink(args); err != nil {
			fmt.Fprintf(os.Stderr, "antportd link failed: %v\n", err)
			os.Exit(1)
		}
	case "unlink":
		if err := runUnlink(args); err != nil {
			fmt.Fprintf(os.Stderr, "antportd unlink failed: %v\n", err)
			os.Exit(1)
		}
	case "version":
		info := version.Get()
		fmt.Printf("antportd %s (commit=%s, built=%s, %s/%s)\n",
			info.Version, info.Commit, info.BuildDate, info.OS, info.Arch)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (usage: antportd [serve|token|status|link|unlink|version])\n", cmd)
		os.Exit(2)
	}
}

func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to YAML/JSON config file")
	grpcListen := fs.String("grpc-listen", "", "control plane mTLS listen address")
	httpListen := fs.String("http-listen", "", "HTTP REST/WebSocket listen address")
	dataDir := fs.String("data-dir", "", "data directory for Root CA and state")
	webDir := fs.String("web-dir", "", "path to compiled Vue frontend dist directory")
	printToken := fs.Bool("bootstrap-token", true, "print a bootstrap enrollment token on startup")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadHubConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *grpcListen != "" {
		cfg.GRPCListen = *grpcListen
	}
	if *httpListen != "" {
		cfg.HTTPListen = *httpListen
	}
	if *dataDir != "" {
		cfg.DataDir = *dataDir
	}
	if *webDir != "" {
		cfg.WebDir = *webDir
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: parseLevel(cfg.LogLevel)}))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	ca := security.NewHubCA(cfg.DataDir, cfg.CertValidityDays)
	if err := ca.EnsureRootCA(ctx); err != nil {
		return fmt.Errorf("init root CA: %w", err)
	}
	repo, err := store.NewFileRepository(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("init repository: %w", err)
	}
	defer repo.Close()

	reg := registry.NewMemoryRegistry(repo)
	broadcaster := api.NewEventBroadcaster()

	var coord router.Coordinator
	var roamMgr roaming.Orchestrator
	onRouteEvent := func(evtType string, rt domain.Route) {
		if roamMgr != nil {
			roamMgr.HandleRouteEvent(ctx, evtType, rt)
		}
		broadcaster.Publish(api.EventMessage{
			Type:      evtType,
			Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
			Payload:   rt,
		})
	}
	vault, err := roaming.NewBondingVault(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("init roaming vault: %w", err)
	}
	coord = router.NewCoordinator(reg, repo, nil, onRouteEvent, logger)
	roamMgr = roaming.NewManager(roaming.Options{
		Registry:    reg,
		Repo:        repo,
		Coordinator: coord,
		Vault:       vault,
		OnEvent: func(evtType string, payload any) {
			broadcaster.Publish(api.EventMessage{
				Type:      evtType,
				Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
				Payload:   payload,
			})
		},
		OnNodeRefresh: func(nodeID string) {
			if node, ok := reg.GetNode(nodeID); ok {
				broadcaster.Publish(api.EventMessage{
					Type:      "endpoint.updated",
					Timestamp: time.Now().UTC().Format(time.RFC3339Nano),
					Payload:   roaming.StripRoamingDevicesFromNode(node, roamMgr.RoamingMACSet()),
				})
			}
		},
		Logger: logger,
	})
	ctrlSrv := control.NewServer(cfg.GRPCListen, ca, reg, coord, repo, logger)
	type dispatcherSetter interface {
		SetDispatcher(router.CommandDispatcher)
	}
	if ds, ok := coord.(dispatcherSetter); ok {
		ds.SetDispatcher(ctrlSrv)
	}
	type roamingSetter interface {
		SetRoaming(roaming.Orchestrator)
	}
	if rs, ok := ctrlSrv.(roamingSetter); ok {
		rs.SetRoaming(roamMgr)
	}
	roamMgr.SetAPDispatcher(ctrlSrv)
	if err := ctrlSrv.Start(ctx); err != nil {
		return err
	}

	hubAdvertise := advertiseHubAddr(cfg.GRPCListen)
	httpSrv := api.NewServer(api.Options{
		ListenAddr:     cfg.HTTPListen,
		HubAdvertise:   hubAdvertise,
		WebDir:         cfg.WebDir,
		AllowedOrigins: cfg.AllowedCORSOrigins,
		TokenTTL:       cfg.EnrollmentTokenTTL,
		CA:             ca,
		Registry:       reg,
		Coordinator:    coord,
		Dispatcher:     ctrlSrv,
		Roaming:        roamMgr,
		Repo:           repo,
		Broadcaster:    broadcaster,
		Logger:         logger,
	})
	if err := httpSrv.Start(ctx); err != nil {
		return err
	}

	if *printToken {
		if tok, err := ca.CreateToken(ctx, cfg.EnrollmentTokenTTL); err == nil {
			logger.Info("bootstrap enrollment token ready",
				"token", tok.Token,
				"expires_at", tok.ExpiresAt.Format(time.RFC3339),
				"join_cmd", fmt.Sprintf("ant-agent join --hub %s --token %s", hubAdvertise, tok.Token),
			)
		}
	}

	<-ctx.Done()
	logger.Info("shutting down antportd...")
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutCancel()
	_ = httpSrv.Stop(shutCtx)
	_ = ctrlSrv.Stop(shutCtx)
	return nil
}

func runToken(args []string) error {
	if len(args) > 0 && args[0] == "create" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("token", flag.ContinueOnError)
	hubURL := fs.String("api", "http://127.0.0.1:8080", "antportd HTTP API base URL")
	ttl := fs.Int("ttl", 600, "token TTL in seconds")
	if err := fs.Parse(args); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]int{"ttl_seconds": *ttl})
	resp, err := http.Post(strings.TrimRight(*hubURL, "/")+"/api/v1/tokens", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	fmt.Println(string(out))
	return nil
}

func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	hubURL := fs.String("api", "http://127.0.0.1:8080", "antportd HTTP API base URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	resp, err := http.Get(strings.TrimRight(*hubURL, "/") + "/api/v1/health")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	fmt.Println(string(out))
	return nil
}

func runLink(args []string) error {
	fs := flag.NewFlagSet("link", flag.ContinueOnError)
	hubURL := fs.String("api", "http://127.0.0.1:8080", "antportd HTTP API base URL")
	profile := fs.String("modifier", "", "RAW or MAC_SWAP_CMD_CTRL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 2 {
		return fmt.Errorf("usage: antportd link [--api URL] [--modifier RAW|MAC_SWAP_CMD_CTRL] <source_endpoint> <sink_endpoint>")
	}
	payload, _ := json.Marshal(map[string]string{
		"source_ref":       fs.Arg(0),
		"sink_ref":         fs.Arg(1),
		"modifier_profile": *profile,
	})
	resp, err := http.Post(strings.TrimRight(*hubURL, "/")+"/api/v1/routes", "application/json", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	fmt.Println(string(out))
	return nil
}

func runUnlink(args []string) error {
	fs := flag.NewFlagSet("unlink", flag.ContinueOnError)
	hubURL := fs.String("api", "http://127.0.0.1:8080", "antportd HTTP API base URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("usage: antportd unlink [--api URL] <route_id>")
	}
	req, _ := http.NewRequest(http.MethodDelete, strings.TrimRight(*hubURL, "/")+"/api/v1/routes/"+fs.Arg(0), nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	fmt.Printf("HTTP %d\n", resp.StatusCode)
	return nil
}

func advertiseHubAddr(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return listenAddr
	}
	if host != "" && host != "0.0.0.0" && host != "::" {
		return listenAddr
	}
	ifaces, err := net.Interfaces()
	if err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP != nil {
					if ip4 := ipNet.IP.To4(); ip4 != nil && !ip4.IsLoopback() && !ip4.IsLinkLocalUnicast() {
						return net.JoinHostPort(ip4.String(), port)
					}
				}
			}
		}
	}
	return net.JoinHostPort("127.0.0.1", port)
}

func parseLevel(lvl string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(lvl)) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

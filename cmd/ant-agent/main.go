package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"antport/internal/agent/audio"
	"antport/internal/agent/bluetooth"
	"antport/internal/agent/hid"
	agentrt "antport/internal/agent/runtime"
	"antport/internal/config"
	"antport/internal/p2p"
	"antport/internal/security"
	"antport/pkg/version"
)

func main() {
	cmd := "run"
	args := os.Args[1:]
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd = args[0]
		args = args[1:]
	}

	switch cmd {
	case "join":
		if err := runJoin(args); err != nil {
			fmt.Fprintf(os.Stderr, "ant-agent join failed: %v\n", err)
			os.Exit(1)
		}
	case "run":
		if err := runAgent(args); err != nil {
			fmt.Fprintf(os.Stderr, "ant-agent run failed: %v\n", err)
			os.Exit(1)
		}
	case "devices":
		runDevices(args)
	case "version":
		info := version.Get()
		fmt.Printf("ant-agent %s (commit=%s, built=%s, %s/%s)\n",
			info.Version, info.Commit, info.BuildDate, info.OS, info.Arch)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q (usage: ant-agent [join|run|devices|version])\n", cmd)
		os.Exit(2)
	}
}

func runJoin(args []string) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	hubAddr := fs.String("hub", "", "antportd control address (host:29470)")
	token := fs.String("token", "", "one-time enrollment token from antportd")
	dataDir := fs.String("data-dir", "./data/ant-agent", "directory to store enrolled node certificates")
	name := fs.String("name", "", "display name for this terminal")
	nodeID := fs.String("node-id", "", "optional explicit node UUID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *hubAddr == "" || *token == "" {
		return fmt.Errorf("usage: ant-agent join --hub <host:29470> --token <ANT-XXXX-XXXX> [--name HOSTNAME] [--data-dir DIR]")
	}
	if *name == "" {
		h, _ := os.Hostname()
		*name = h
	}
	if *nodeID == "" {
		var b [8]byte
		_, _ = rand.Read(b[:])
		*nodeID = "ant-" + hex.EncodeToString(b[:])
	}

	provider := security.NewAgentIdentity(*dataDir)
	id, err := agentrt.Enroll(context.Background(), *hubAddr, *token, *nodeID, *name, provider)
	if err != nil {
		return err
	}
	fmt.Printf("enrolled successfully: node_id=%s fingerprint=%s data_dir=%s\n", id.NodeID, id.CertFingerprint, *dataDir)
	return nil
}

func runAgent(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("config", "", "path to YAML/JSON config file")
	hubAddr := fs.String("hub", "", "antportd control address (host:29470)")
	dataDir := fs.String("data-dir", "", "directory containing enrolled node certificates")
	name := fs.String("name", "", "display name override")
	p2pListen := fs.String("p2p-listen", "", "local A2A QUIC/TLS listen address")
	includeVirtual := fs.Bool("include-virtual", false, "include virtual/software audio devices")
	vhciProxy := fs.String("vhci-proxy", "", "Linux VHCI Public-MAC proxy mode: auto|off")
	vhciHCI := fs.Int("vhci-hci", -1, "physical HCI controller index for VHCI proxy (-1 auto)")
	vhciVendorOp := fs.String("vhci-vendor-opcode", "", "vendor HCI opcode hex for Public MAC override (e.g. 0xFC1A for MTK)")
	mockHID := fs.Bool("mock-hid", false, "use safe in-memory mock HID source/sink for testing")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadAgentConfig(*cfgPath)
	if err != nil {
		return err
	}
	if *hubAddr != "" {
		cfg.HubAddress = *hubAddr
	}
	if *dataDir != "" {
		cfg.DataDir = *dataDir
	}
	if *name != "" {
		cfg.NodeName = *name
	}
	if *p2pListen != "" {
		cfg.P2PListenAddr = *p2pListen
	}
	if *includeVirtual {
		cfg.IncludeVirtual = true
	}
	if *vhciProxy != "" {
		cfg.VHCIProxyMode = *vhciProxy
	}
	if *vhciVendorOp != "" {
		cfg.VHCIVendorOpcode = *vhciVendorOp
	}
	bluetooth.ConfigureVHCI(cfg.VHCIProxyMode, *vhciHCI, cfg.VHCIVendorOpcode)
	if *mockHID {
		cfg.MockHID = true
	}
	if cfg.HubAddress == "" {
		return fmt.Errorf("--hub address is required (e.g. --hub 192.168.1.10:29470)")
	}

	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: parseLevel(cfg.LogLevel)}))
	provider := security.NewAgentIdentity(cfg.DataDir)
	id, _, err := provider.LoadOrCreateCSR(cfg.NodeID, cfg.NodeName)
	if err != nil {
		return err
	}
	if id == nil {
		return fmt.Errorf("agent not enrolled in %s; run `ant-agent join --hub %s --token <TOKEN> --data-dir %s` first", cfg.DataDir, cfg.HubAddress, cfg.DataDir)
	}

	var hidSrc hid.Source
	var hidSink hid.Sink
	if cfg.MockHID {
		if cfg.EnableHIDSource {
			hidSrc = hid.NewMockSource("hid0")
		}
		if cfg.EnableHIDSink {
			hidSink = hid.NewMockSink("vhid0")
		}
		logger.Info("running with mock HID backend")
	} else {
		if cfg.EnableHIDSource {
			s, err := hid.NewPlatformSource()
			if err != nil {
				logger.Warn("platform HID source unavailable", "err", err)
			} else {
				hidSrc = s
			}
		}
		if cfg.EnableHIDSink {
			s, err := hid.NewPlatformSink()
			if err != nil {
				logger.Warn("platform HID sink unavailable", "err", err)
			} else {
				hidSink = s
			}
		}
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	rt := agentrt.NewRuntime(agentrt.AgentOptions{
		Config:    cfg,
		Identity:  id,
		Provider:  provider,
		Transport: p2p.NewTransport(id.NodeID, provider, logger),
		Control:   agentrt.NewControlClient(provider, logger),
		HIDSource: hidSrc,
		HIDSink:   hidSink,
		Logger:    logger,
	})
	if err := rt.Start(ctx); err != nil {
		return err
	}
	logger.Info("ant-agent running", "node_id", id.NodeID, "name", cfg.NodeName, "hub", cfg.HubAddress, "endpoints", len(rt.LocalEndpoints()))

	<-ctx.Done()
	logger.Info("shutting down ant-agent...")
	return rt.Stop(context.Background())
}

func runDevices(args []string) {
	fs := flag.NewFlagSet("devices", flag.ContinueOnError)
	includeVirtual := fs.Bool("include-virtual", false, "include virtual/software audio devices")
	_ = fs.Parse(args)

	if src, err := hid.NewPlatformSource(); err == nil {
		d := src.Descriptor()
		fmt.Printf("[WORKER SOURCE] %s (%s) transport=%s\n", d.Name, d.LocalID, d.Transport)
		_ = src.Close()
	} else {
		fmt.Printf("[WORKER SOURCE] unavailable: %v\n", err)
	}
	if sink, err := hid.NewPlatformSink(); err == nil {
		d := sink.Descriptor()
		fmt.Printf("[CLIENT SINK]   %s (%s) transport=%s\n", d.Name, d.LocalID, d.Transport)
		_ = sink.Close()
	} else {
		fmt.Printf("[CLIENT SINK]   unavailable: %v\n", err)
	}
	btCap := bluetooth.ProbeLocalAdapter("")
	fmt.Printf("[BT ADAPTER]    available=%v  name=%q  addr=%s (%s)  static_random=%v  public=%v\n",
		btCap.Available, btCap.ControllerName, btCap.ActiveBDAddr, btCap.ActiveAddrType,
		btCap.CanSetStaticAddr, btCap.CanSetPublicAddr)
	if btCap.Reason != "" {
		fmt.Printf("                note: %s\n", btCap.Reason)
	}
	btDevs, err := bluetooth.ScanConnectedDevices()
	if err != nil {
		fmt.Printf("[BLUETOOTH]     scan error: %v\n", err)
	} else if len(btDevs) == 0 {
		fmt.Println("[BLUETOOTH]     no connected bluetooth devices found")
	} else {
		for _, d := range btDevs {
			fmt.Printf("[BLUETOOTH]     %s  mac=%s  category=%s  connected=%v  hid_path=%s\n",
				d.Name, d.MAC, d.Category, d.Connected, d.HIDPath)
		}
	}
	audDevs, err := audio.ScanAudioDevicesWithOptions(*includeVirtual)
	if err != nil {
		fmt.Printf("[AUDIO]         scan error: %v\n", err)
		return
	}
	if len(audDevs) == 0 {
		fmt.Println("[AUDIO]         no audio devices found")
		return
	}
	for _, d := range audDevs {
		def := ""
		if d.IsDefault {
			def = " [DEFAULT]"
		}
		fmt.Printf("[AUDIO %-7s] %s  transport=%s  category=%s%s\n",
			strings.ToUpper(d.Role), d.Name, d.Transport, d.Category, def)
	}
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

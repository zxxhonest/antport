package config

import (
	"bufio"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"
)

// HubConfig defines runtime configuration for antportd.
type HubConfig struct {
	GRPCListen         string        `json:"grpc_listen" yaml:"grpc_listen"`
	HTTPListen         string        `json:"http_listen" yaml:"http_listen"`
	DataDir            string        `json:"data_dir" yaml:"data_dir"`
	WebDir             string        `json:"web_dir" yaml:"web_dir"`
	MDNSEnabled        bool          `json:"mdns_enabled" yaml:"mdns_enabled"`
	ServiceName        string        `json:"service_name" yaml:"service_name"`
	EnrollmentTokenTTL time.Duration `json:"enrollment_token_ttl" yaml:"enrollment_token_ttl"`
	CertValidityDays   int           `json:"cert_validity_days" yaml:"cert_validity_days"`
	AllowedCORSOrigins []string      `json:"allowed_origins" yaml:"allowed_origins"`
	LogLevel           string        `json:"level" yaml:"level"`
}

// DefaultHubConfig returns sensible defaults for antportd.
func DefaultHubConfig() HubConfig {
	return HubConfig{
		GRPCListen:         "0.0.0.0:29470",
		HTTPListen:         "0.0.0.0:8080",
		DataDir:            "./data/antportd",
		WebDir:             "./web/dist",
		MDNSEnabled:        true,
		ServiceName:        "AntPort Hub",
		EnrollmentTokenTTL: 10 * time.Minute,
		CertValidityDays:   365,
		AllowedCORSOrigins: []string{"http://localhost:5173", "http://127.0.0.1:5173"},
		LogLevel:           "info",
	}
}

// LoadHubConfig loads a JSON or simple YAML config file on top of defaults.
func LoadHubConfig(path string) (HubConfig, error) {
	cfg := DefaultHubConfig()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return cfg, err
		}
		return cfg, nil
	}
	kv, listKV := parseSimpleYAML(string(data))
	if v, ok := kv["server.grpc_listen"]; ok {
		cfg.GRPCListen = v
	}
	if v, ok := kv["server.http_listen"]; ok {
		cfg.HTTPListen = v
	}
	if v, ok := kv["server.data_dir"]; ok {
		cfg.DataDir = v
	}
	if v, ok := kv["server.web_dir"]; ok {
		cfg.WebDir = v
	}
	if v, ok := kv["discovery.mdns_enabled"]; ok {
		cfg.MDNSEnabled = parseBool(v, cfg.MDNSEnabled)
	}
	if v, ok := kv["discovery.service_name"]; ok {
		cfg.ServiceName = v
	}
	if v, ok := kv["security.enrollment_token_ttl"]; ok {
		if d, err := time.ParseDuration(v); err == nil {
			cfg.EnrollmentTokenTTL = d
		}
	}
	if v, ok := kv["security.cert_validity_days"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.CertValidityDays = n
		}
	}
	if vals, ok := listKV["cors.allowed_origins"]; ok && len(vals) > 0 {
		cfg.AllowedCORSOrigins = vals
	}
	if v, ok := kv["logging.level"]; ok {
		cfg.LogLevel = v
	}
	return cfg, nil
}

// AgentConfig defines runtime configuration for ant-agent.
type AgentConfig struct {
	NodeID                string        `json:"node_id" yaml:"node_id"`
	NodeName              string        `json:"name" yaml:"name"`
	LocationTag           string        `json:"location_tag" yaml:"location_tag"`
	DataDir               string        `json:"data_dir" yaml:"data_dir"`
	HubAddress            string        `json:"hub_address" yaml:"hub_address"`
	MDNSEnabled           bool          `json:"mdns_enabled" yaml:"mdns_enabled"`
	P2PListenAddr         string        `json:"p2p_listen_addr" yaml:"p2p_listen_addr"`
	PreferredInterfaces   []string      `json:"preferred_interfaces" yaml:"preferred_interfaces"`
	EnableHIDSource       bool          `json:"enable_hid_source" yaml:"enable_hid_source"`
	EnableHIDSink         bool          `json:"enable_hid_sink" yaml:"enable_hid_sink"`
	IncludeVirtual        bool          `json:"include_virtual" yaml:"include_virtual"`
	VHCIProxyMode         string        `json:"vhci_proxy_mode" yaml:"vhci_proxy_mode"` // "auto" | "off"
	VHCIVendorOpcode      string        `json:"vhci_vendor_opcode" yaml:"vhci_vendor_opcode"`
	MockHID               bool          `json:"mock_hid" yaml:"mock_hid"`
	EscapeHotkey          string        `json:"escape_hotkey" yaml:"escape_hotkey"`
	DeadManTimeout        time.Duration `json:"deadman_timeout" yaml:"deadman_timeout"`
	StateGuardTimeout     time.Duration `json:"state_guard_timeout" yaml:"state_guard_timeout"`
	DefaultModifierPolicy string        `json:"default_modifier_profile" yaml:"default_modifier_profile"`
	LogLevel              string        `json:"level" yaml:"level"`
}

// DefaultAgentConfig returns sensible defaults for ant-agent.
func DefaultAgentConfig() AgentConfig {
	host, _ := os.Hostname()
	if host == "" {
		host = "ant-node"
	}
	return AgentConfig{
		NodeName:              host,
		LocationTag:           "Default",
		DataDir:               "./data/ant-agent",
		P2PListenAddr:         "0.0.0.0:29471",
		MDNSEnabled:           true,
		EnableHIDSource:       true,
		EnableHIDSink:         true,
		VHCIProxyMode:         "auto",
		EscapeHotkey:          "RShift+RShift",
		DeadManTimeout:        1500 * time.Millisecond,
		StateGuardTimeout:     500 * time.Millisecond,
		DefaultModifierPolicy: "RAW",
		LogLevel:              "info",
	}
}

// LoadAgentConfig loads a JSON or simple YAML config file on top of defaults.
func LoadAgentConfig(path string) (AgentConfig, error) {
	cfg := DefaultAgentConfig()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if strings.HasSuffix(strings.ToLower(path), ".json") {
		if err := json.Unmarshal(data, &cfg); err != nil {
			return cfg, err
		}
		return cfg, nil
	}
	kv, listKV := parseSimpleYAML(string(data))
	if v, ok := kv["node.id"]; ok {
		cfg.NodeID = v
	}
	if v, ok := kv["node.name"]; ok {
		cfg.NodeName = v
	}
	if v, ok := kv["node.location_tag"]; ok {
		cfg.LocationTag = v
	}
	if v, ok := kv["node.data_dir"]; ok {
		cfg.DataDir = v
	}
	if v, ok := kv["hub.address"]; ok {
		cfg.HubAddress = v
	}
	if v, ok := kv["hub.mdns_enabled"]; ok {
		cfg.MDNSEnabled = parseBool(v, cfg.MDNSEnabled)
	}
	if v, ok := kv["p2p.listen_addr"]; ok {
		cfg.P2PListenAddr = v
	}
	if vals, ok := listKV["p2p.preferred_interfaces"]; ok {
		cfg.PreferredInterfaces = vals
	}
	if v, ok := kv["hid.enable_source"]; ok {
		cfg.EnableHIDSource = parseBool(v, cfg.EnableHIDSource)
	}
	if v, ok := kv["hid.enable_sink"]; ok {
		cfg.EnableHIDSink = parseBool(v, cfg.EnableHIDSink)
	}
	if v, ok := kv["hid.escape_hotkey"]; ok {
		cfg.EscapeHotkey = v
	}
	if v, ok := kv["hid.deadman_timeout_ms"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.DeadManTimeout = time.Duration(n) * time.Millisecond
		}
	}
	if v, ok := kv["hid.state_guard_timeout_ms"]; ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			cfg.StateGuardTimeout = time.Duration(n) * time.Millisecond
		}
	}
	if v, ok := kv["hid.default_modifier_profile"]; ok {
		cfg.DefaultModifierPolicy = v
	}
	if v, ok := kv["logging.level"]; ok {
		cfg.LogLevel = v
	}
	return cfg, nil
}

func parseSimpleYAML(src string) (map[string]string, map[string][]string) {
	kv := make(map[string]string)
	listKV := make(map[string][]string)
	var section, currentKey string

	scanner := bufio.NewScanner(strings.NewReader(src))
	for scanner.Scan() {
		raw := scanner.Text()
		line := stripYAMLComment(raw)
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if strings.HasPrefix(trimmed, "- ") && currentKey != "" {
			item := unquote(strings.TrimSpace(strings.TrimPrefix(trimmed, "- ")))
			listKV[currentKey] = append(listKV[currentKey], item)
			continue
		}
		idx := strings.IndexByte(trimmed, ':')
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:idx])
		val := strings.TrimSpace(trimmed[idx+1:])
		if indent == 0 {
			section = key
			if val != "" {
				currentKey = key
				kv[key] = unquote(val)
			} else {
				currentKey = ""
			}
			continue
		}
		fullKey := key
		if section != "" {
			fullKey = section + "." + key
		}
		currentKey = fullKey
		if val == "[]" {
			listKV[fullKey] = nil
			continue
		}
		if val != "" {
			kv[fullKey] = unquote(val)
		}
	}
	return kv, listKV
}

func stripYAMLComment(line string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble {
				return line[:i]
			}
		}
	}
	return line
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return s
}

func parseBool(s string, fallback bool) bool {
	b, err := strconv.ParseBool(strings.ToLower(strings.TrimSpace(s)))
	if err != nil {
		return fallback
	}
	return b
}

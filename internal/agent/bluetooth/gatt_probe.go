package bluetooth

import (
	"math"
	"strings"
	"sync"
	"time"

	"antport/internal/hub/domain"
)

const (
	gattProbeWindowSize        = 20
	defaultGattProbeIntervalMS = 2500
	defaultGattIdleWindowS     = 180
)

// GattProbeConfig controls Windows GATT link-quality probing to preserve device sleep.
type GattProbeConfig struct {
	Enabled     bool
	IntervalMS  int
	IdleWindowS int // 0 = always probe while connected; >0 = only probe within N seconds of last input
}

var (
	gattCfgMu   sync.RWMutex
	gattCfg     = GattProbeConfig{Enabled: true, IntervalMS: defaultGattProbeIntervalMS, IdleWindowS: defaultGattIdleWindowS}
	gattActMu      sync.RWMutex
	gattLastAct    = make(map[string]time.Time)
	bleSerialMu    sync.RWMutex
	bleSerialCache = make(map[string]string) // normalized MAC -> normalized serial ("" if probed & absent/placeholder)
	bleSerialTried = make(map[string]bool)
)

func getCachedBLESerial(mac string) string {
	norm := domain.NormalizeMAC(mac)
	bleSerialMu.RLock()
	defer bleSerialMu.RUnlock()
	return bleSerialCache[norm]
}

func isBLESerialTried(mac string) bool {
	norm := domain.NormalizeMAC(mac)
	bleSerialMu.RLock()
	defer bleSerialMu.RUnlock()
	return bleSerialTried[norm]
}

func setCachedBLESerial(mac, serial string) {
	norm := domain.NormalizeMAC(mac)
	bleSerialMu.Lock()
	bleSerialTried[norm] = true
	bleSerialCache[norm] = domain.NormalizeSerialNumber(serial)
	bleSerialMu.Unlock()
}

// SetGattProbeConfig updates the runtime GATT probe policy safely.
func SetGattProbeConfig(cfg GattProbeConfig) {
	if cfg.IntervalMS <= 0 {
		cfg.IntervalMS = defaultGattProbeIntervalMS
	} else if cfg.IntervalMS < 500 {
		cfg.IntervalMS = 500
	} else if cfg.IntervalMS > 60000 {
		cfg.IntervalMS = 60000
	}
	if cfg.IdleWindowS < 0 {
		cfg.IdleWindowS = defaultGattIdleWindowS
	}
	gattCfgMu.Lock()
	gattCfg = cfg
	gattCfgMu.Unlock()
}

// GetGattProbeConfig returns the active GATT probe policy.
func GetGattProbeConfig() GattProbeConfig {
	gattCfgMu.RLock()
	defer gattCfgMu.RUnlock()
	return gattCfg
}

// RecordInputActivity records the latest local keyboard/mouse activity timestamp for mac.
func RecordInputActivity(mac string) {
	norm := domain.NormalizeMAC(mac)
	if norm == "" {
		return
	}
	now := time.Now()
	gattActMu.Lock()
	gattLastAct[norm] = now
	gattActMu.Unlock()
}

func isGattProbeAllowed(mac string, cfg GattProbeConfig, now time.Time) bool {
	if !cfg.Enabled {
		return false
	}
	if cfg.IdleWindowS <= 0 {
		return true
	}
	norm := domain.NormalizeMAC(mac)
	gattActMu.RLock()
	last, ok := gattLastAct[norm]
	gattActMu.RUnlock()
	if !ok {
		return false
	}
	return now.Sub(last) <= time.Duration(cfg.IdleWindowS)*time.Second
}

// GattQualitySample reports rolling BLE GATT read latency & loss rate for one device.
type GattQualitySample struct {
	DeviceMAC   string
	RTTMS       float64
	LossPct     float64
	SampleCount int
	LastOK      bool
	Paused      bool
	ServiceUUID string
	CharUUID    string
	Observed    time.Time
	Err         error
}

type gattProbeEntry struct {
	ok    bool
	rttMS float64
}

// GattProbeWindow maintains a bounded ring buffer of recent GATT read results.
type GattProbeWindow struct {
	mu      sync.Mutex
	maxSize int
	entries []gattProbeEntry
}

// NewGattProbeWindow constructs a sliding window tracker (defaults to 20 probes).
func NewGattProbeWindow(size int) *GattProbeWindow {
	if size <= 0 {
		size = gattProbeWindowSize
	}
	return &GattProbeWindow{maxSize: size}
}

// Record appends one probe attempt and returns smoothed RTT (ms, mean of successful samples in window),
// loss rate (0..100%), and sample count.
func (w *GattProbeWindow) Record(ok bool, rttMS float64) (avgRTTMS, lossPct float64, count int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.entries) >= w.maxSize {
		copy(w.entries, w.entries[1:])
		w.entries[len(w.entries)-1] = gattProbeEntry{ok: ok, rttMS: rttMS}
	} else {
		w.entries = append(w.entries, gattProbeEntry{ok: ok, rttMS: rttMS})
	}
	var sum float64
	var okCount, failCount int
	for _, e := range w.entries {
		if e.ok {
			okCount++
			sum += e.rttMS
		} else {
			failCount++
		}
	}
	count = len(w.entries)
	if okCount > 0 {
		avgRTTMS = math.Round((sum/float64(okCount))*10) / 10
	}
	if count > 0 {
		lossPct = math.Round((float64(failCount)/float64(count))*1000) / 10
	}
	return avgRTTMS, lossPct, count
}

func gattServicePriority(interfacePath string) int {
	upper := strings.ToUpper(interfacePath)
	switch {
	case strings.Contains(upper, "{00001812-0000-1000-8000-00805F9B34FB}"):
		return 0 // Skip HID-over-GATT (reserved by OS HID driver)
	case strings.Contains(upper, "{0000180F-0000-1000-8000-00805F9B34FB}"):
		return 100 // Battery Service (preferred: tiny 1-byte read-only characteristic)
	case strings.Contains(upper, "{0000180A-0000-1000-8000-00805F9B34FB}"):
		return 80 // Device Information Service
	case strings.Contains(upper, "{00001800-0000-1000-8000-00805F9B34FB}"):
		return 60 // Generic Access Profile
	default:
		return 20 // Any other non-HID GATT service
	}
}

func gattCharPriority(shortUUID uint16) int {
	switch shortUUID {
	case 0x2A19: // Battery Level
		return 100
	case 0x2A00: // Device Name
		return 80
	case 0x2A29, 0x2A24: // Manufacturer / Model Number
		return 70
	default:
		return 20
	}
}

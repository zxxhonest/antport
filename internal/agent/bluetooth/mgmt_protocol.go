package bluetooth

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"antport/internal/hub/domain"
)

// Verified Linux kernel Bluetooth Management API (bluez/lib/mgmt.h) opcodes.
const (
	MgmtDevNone uint16 = 0xFFFF

	MgmtOpReadCommands     uint16 = 0x0002
	MgmtOpReadIndexList    uint16 = 0x0003
	MgmtOpReadInfo         uint16 = 0x0004
	MgmtOpSetPowered       uint16 = 0x0005
	MgmtOpSetLE            uint16 = 0x000D
	MgmtOpLoadLongTermKeys uint16 = 0x0013
	MgmtOpDisconnect       uint16 = 0x0014
	MgmtOpGetConnections   uint16 = 0x0015
	MgmtOpStartDiscovery   uint16 = 0x0023
	MgmtOpStopDiscovery    uint16 = 0x0024
	MgmtOpBlockDevice      uint16 = 0x0026
	MgmtOpUnblockDevice    uint16 = 0x0027
	MgmtOpSetStaticAddress uint16 = 0x002B
	MgmtOpLoadIRKs         uint16 = 0x0030
	MgmtOpAddDevice        uint16 = 0x0033
	MgmtOpRemoveDevice     uint16 = 0x0034
	MgmtOpLoadConnParam    uint16 = 0x0035
	MgmtOpReadConfigInfo   uint16 = 0x0037
	MgmtOpSetPublicAddress uint16 = 0x0039

	MgmtEvCmdComplete uint16 = 0x0001
	MgmtEvCmdStatus   uint16 = 0x0002
	MgmtEvDeviceFound uint16 = 0x0012

	MgmtStatusSuccess       uint8 = 0x00
	MgmtStatusNotSupported  uint8 = 0x0C
	MgmtStatusPermissionDen uint8 = 0x14

	// Controller settings bitmask (struct mgmt_rp_read_info).
	MgmtSettingPowered       uint32 = 1 << 0
	MgmtSettingConnectable   uint32 = 1 << 1
	MgmtSettingBondable      uint32 = 1 << 3
	MgmtSettingLE            uint32 = 1 << 9
	MgmtSettingSecureConn    uint32 = 1 << 12
	MgmtSettingStaticAddress uint32 = 1 << 15

	// Controller config options bitmask (struct mgmt_rp_read_config_info).
	MgmtOptionExternalConfig uint32 = 1 << 0
	MgmtOptionPublicAddress  uint32 = 1 << 1

	// BlueZ mgmt address types.
	MgmtAddrBREDR    uint8 = 0x00
	MgmtAddrLEPublic uint8 = 0x01
	MgmtAddrLERandom uint8 = 0x02

	// BlueZ mgmt LTK types (include/net/bluetooth/mgmt.h).
	MgmtLTKUnauth     uint8 = 0x00
	MgmtLTKAuth       uint8 = 0x01
	MgmtLTKP256Unauth uint8 = 0x02
	MgmtLTKP256Auth   uint8 = 0x03

	// MGMT_OP_ADD_DEVICE actions.
	MgmtAddDeviceBackground uint8 = 0x00
	MgmtAddDeviceAllow      uint8 = 0x01
	MgmtAddDeviceAutoConn   uint8 = 0x02
)

// MgmtControllerInfo represents decoded fields of struct mgmt_rp_read_info.
type MgmtControllerInfo struct {
	Index             uint16
	Address           string // Factory / Public BD_ADDR
	Version           uint8
	Manufacturer      uint16
	SupportedSettings uint32
	CurrentSettings   uint32
	Name              string
	ShortName         string
}

// MgmtAddrTypeFromString converts "public"/"random"/"bredr" to the BlueZ mgmt address type byte.
func MgmtAddrTypeFromString(addrType string) uint8 {
	switch strings.ToLower(strings.TrimSpace(addrType)) {
	case "random", "static", "static_random":
		return MgmtAddrLERandom
	case "bredr", "classic":
		return MgmtAddrBREDR
	default:
		return MgmtAddrLEPublic
	}
}

// ParseBDAddrLE converts colon/hyphen-separated MAC "C2:4A:7E:91:3B:05" into Linux little-endian bdaddr_t.
func ParseBDAddrLE(mac string) ([6]byte, error) {
	var out [6]byte
	norm := domain.NormalizeMAC(mac)
	parts := strings.Split(norm, ":")
	if len(parts) != 6 {
		return out, fmt.Errorf("invalid MAC %q", mac)
	}
	for i := 0; i < 6; i++ {
		v, err := strconv.ParseUint(parts[i], 16, 8)
		if err != nil {
			return out, fmt.Errorf("invalid MAC octet %q in %q", parts[i], mac)
		}
		out[5-i] = byte(v)
	}
	return out, nil
}

// FormatBDAddrLE converts Linux little-endian bdaddr_t into uppercase "XX:XX:XX:XX:XX:XX".
func FormatBDAddrLE(b [6]byte) string {
	return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", b[5], b[4], b[3], b[2], b[1], b[0])
}

// EncodeMgmtCmd serializes a 6-byte little-endian mgmt header plus params.
func EncodeMgmtCmd(opcode, index uint16, params []byte) []byte {
	buf := make([]byte, 6+len(params))
	binary.LittleEndian.PutUint16(buf[0:2], opcode)
	binary.LittleEndian.PutUint16(buf[2:4], index)
	binary.LittleEndian.PutUint16(buf[4:6], uint16(len(params)))
	copy(buf[6:], params)
	return buf
}

// DecodeMgmtHeader decodes the 6-byte mgmt event/command header.
func DecodeMgmtHeader(buf []byte) (code, index, paramLen uint16, ok bool) {
	if len(buf) < 6 {
		return 0, 0, 0, false
	}
	code = binary.LittleEndian.Uint16(buf[0:2])
	index = binary.LittleEndian.Uint16(buf[2:4])
	paramLen = binary.LittleEndian.Uint16(buf[4:6])
	return code, index, paramLen, true
}

// ParseMgmtReadCommands parses the supported command opcode list from MGMT_OP_READ_COMMANDS.
func ParseMgmtReadCommands(params []byte) ([]uint16, error) {
	if len(params) < 4 {
		return nil, errors.New("mgmt: READ_COMMANDS response too short")
	}
	numCmds := int(binary.LittleEndian.Uint16(params[0:2]))
	if len(params) < 4+numCmds*2 {
		return nil, errors.New("mgmt: READ_COMMANDS truncated command list")
	}
	cmds := make([]uint16, numCmds)
	for i := 0; i < numCmds; i++ {
		cmds[i] = binary.LittleEndian.Uint16(params[4+i*2 : 6+i*2])
	}
	return cmds, nil
}

// ParseMgmtReadIndexList parses controller indices from MGMT_OP_READ_INDEX_LIST.
func ParseMgmtReadIndexList(params []byte) ([]uint16, error) {
	if len(params) < 2 {
		return nil, errors.New("mgmt: READ_INDEX_LIST response too short")
	}
	count := int(binary.LittleEndian.Uint16(params[0:2]))
	if len(params) < 2+count*2 {
		return nil, errors.New("mgmt: READ_INDEX_LIST truncated")
	}
	out := make([]uint16, count)
	for i := 0; i < count; i++ {
		out[i] = binary.LittleEndian.Uint16(params[2+i*2 : 4+i*2])
	}
	return out, nil
}

// ParseMgmtReadInfo parses struct mgmt_rp_read_info (280 bytes).
func ParseMgmtReadInfo(index uint16, params []byte) (MgmtControllerInfo, error) {
	if len(params) < 280 {
		return MgmtControllerInfo{}, fmt.Errorf("mgmt: READ_INFO too short (%d < 280)", len(params))
	}
	var bd [6]byte
	copy(bd[:], params[0:6])
	info := MgmtControllerInfo{
		Index:             index,
		Address:           FormatBDAddrLE(bd),
		Version:           params[6],
		Manufacturer:      binary.LittleEndian.Uint16(params[7:9]),
		SupportedSettings: binary.LittleEndian.Uint32(params[9:13]),
		CurrentSettings:   binary.LittleEndian.Uint32(params[13:17]),
		Name:              trimNullString(params[20:269]),
		ShortName:         trimNullString(params[269:280]),
	}
	return info, nil
}

// ParseMgmtReadConfigInfo parses struct mgmt_rp_read_config_info (10 bytes).
func ParseMgmtReadConfigInfo(params []byte) (manufacturer uint16, supportedOpts, missingOpts uint32, err error) {
	if len(params) < 10 {
		return 0, 0, 0, fmt.Errorf("mgmt: READ_CONFIG_INFO too short (%d < 10)", len(params))
	}
	manufacturer = binary.LittleEndian.Uint16(params[0:2])
	supportedOpts = binary.LittleEndian.Uint32(params[2:6])
	missingOpts = binary.LittleEndian.Uint32(params[6:10])
	return manufacturer, supportedOpts, missingOpts, nil
}

// ParseMgmtDeviceFound parses the fixed header of MGMT_EV_DEVICE_FOUND (0x0012).
func ParseMgmtDeviceFound(params []byte) (mac string, addrType uint8, rssi int8, flags uint32, err error) {
	if len(params) < 14 {
		return "", 0, 0, 0, errors.New("mgmt: DEVICE_FOUND event too short")
	}
	var bd [6]byte
	copy(bd[:], params[0:6])
	mac = FormatBDAddrLE(bd)
	addrType = params[6]
	rssi = int8(params[7])
	flags = binary.LittleEndian.Uint32(params[8:12])
	return mac, addrType, rssi, flags, nil
}

// EvalMgmtCapability computes accurate BTAdapterCapability flags from mgmt responses.
func EvalMgmtCapability(
	info MgmtControllerInfo,
	cmds []uint16,
	supportedOpts uint32,
	missingOpts uint32,
	hasConfigInfo bool,
	persistedStaticAddr string,
) domain.BTAdapterCapability {
	cmdSet := make(map[uint16]struct{}, len(cmds))
	for _, c := range cmds {
		cmdSet[c] = struct{}{}
	}
	_, hasStaticCmd := cmdSet[MgmtOpSetStaticAddress]
	_, hasPublicCmd := cmdSet[MgmtOpSetPublicAddress]

	leSupported := (info.SupportedSettings & MgmtSettingLE) != 0
	leEnabled := (info.CurrentSettings & MgmtSettingLE) != 0
	powered := (info.CurrentSettings & MgmtSettingPowered) != 0
	staticActive := (info.CurrentSettings & MgmtSettingStaticAddress) != 0

	canStatic := leSupported && (hasStaticCmd || (info.SupportedSettings&MgmtSettingStaticAddress) != 0)
	// On Linux, MGMT_OP_SET_PUBLIC_ADDRESS is strictly gated by hdev->set_bdaddr != NULL,
	// which the kernel exposes in READ_CONFIG_INFO.supported_options (MGMT_OPTION_PUBLIC_ADDRESS).
	canPublic := hasPublicCmd && (supportedOpts&MgmtOptionPublicAddress) != 0
	if !hasConfigInfo {
		canPublic = false
	}

	activeAddr := info.Address
	activeType := "public"
	if staticActive {
		activeType = "random"
		if domain.IsValidStaticRandomMAC(persistedStaticAddr) {
			activeAddr = domain.NormalizeMAC(persistedStaticAddr)
		}
	}

	var reasons []string
	if !canStatic {
		if !leSupported {
			reasons = append(reasons, "控制器不支持 BLE (LE)")
		} else {
			reasons = append(reasons, "内核未开放 MGMT_OP_SET_STATIC_ADDRESS (0x002B)")
		}
	}
	if !canPublic {
		reasons = append(reasons, "该芯片驱动未开放 MGMT_OPTION_PUBLIC_ADDRESS（不可运行时修改 Public 地址）")
	}

	name := info.Name
	if name == "" {
		name = fmt.Sprintf("hci%d", info.Index)
	}

	return domain.BTAdapterCapability{
		Available:         true,
		ControllerIndex:   info.Index,
		ControllerName:    name,
		NativeBDAddr:      info.Address,
		ActiveBDAddr:      activeAddr,
		ActiveAddrType:    activeType,
		Powered:           powered,
		LESupported:       leSupported,
		LEEnabled:         leEnabled,
		CanSetStaticAddr:  canStatic,
		CanSetPublicAddr:  canPublic,
		SupportedSettings: info.SupportedSettings,
		CurrentSettings:   info.CurrentSettings,
		SupportedOptions:  supportedOpts,
		MissingOptions:    missingOpts,
		Manufacturer:      info.Manufacturer,
		BluetoothVersion:  info.Version,
		Reason:            strings.Join(reasons, "；"),
	}
}

// BlueZInfoAddrType maps canonical address types to BlueZ info file syntax.
// BlueZ src/adapter.c get_le_addr_type() ONLY recognizes "public" and "static";
// writing "random" silently falls back to BDADDR_LE_PUBLIC.
func BlueZInfoAddrType(addrType string) string {
	switch strings.ToLower(strings.TrimSpace(addrType)) {
	case "random", "static", "static_random":
		return "static"
	default:
		return "public"
	}
}

// ParseBlueZInfo extracts BLE LTK/ERand/EDIV/IRK/AddressType from a BlueZ info INI file.
func ParseBlueZInfo(content string) (domain.BondingState, error) {
	var st domain.BondingState
	st.BlueZInfo = content
	section := ""
	for _, rawLine := range strings.Split(content, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		kv := strings.SplitN(line, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.TrimSpace(kv[0])
		v := strings.TrimSpace(kv[1])
		switch section {
		case "General":
			if k == "AddressType" {
				switch strings.ToLower(v) {
				case "static", "random", "static_random":
					st.AddressType = "random"
				default:
					st.AddressType = "public"
				}
			}
		case "LongTermKey":
			switch k {
			case "Key":
				st.LTKHex = strings.ToUpper(v)
			case "Authenticated":
				st.Authenticated = v == "1" || strings.EqualFold(v, "true")
			case "EncSize":
				if n, err := strconv.Atoi(v); err == nil {
					st.KeySize = uint8(n)
				}
			case "EDiv":
				if n, err := strconv.ParseUint(v, 10, 16); err == nil {
					st.EDIV = uint16(n)
				}
			case "Rand":
				if n, err := strconv.ParseUint(v, 10, 64); err == nil {
					st.ERand = n
				}
			}
		case "IdentityResolvingKey":
			if k == "Key" {
				st.IRKHex = strings.ToUpper(v)
			}
		}
	}
	if st.AddressType == "" {
		st.AddressType = "public"
	}
	if st.KeySize == 0 && st.LTKHex != "" {
		st.KeySize = 16
	}
	return st, nil
}

// FormatBlueZInfo builds a BlueZ-compatible info file if raw BlueZInfo was not provided,
// and ensures AddressType uses BlueZ's required "static" value for BLE random addresses.
func FormatBlueZInfo(st domain.BondingState) string {
	if strings.TrimSpace(st.BlueZInfo) != "" {
		lines := strings.Split(st.BlueZInfo, "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "AddressType=") {
				val := strings.TrimSpace(strings.TrimPrefix(trimmed, "AddressType="))
				lines[i] = "AddressType=" + BlueZInfoAddrType(val)
			}
		}
		return strings.Join(lines, "\n")
	}
	addrType := BlueZInfoAddrType(st.AddressType)
	keySize := st.KeySize
	if keySize == 0 {
		keySize = 16
	}
	auth := 0
	if st.Authenticated {
		auth = 1
	}
	var b strings.Builder
	b.WriteString("[General]\n")
	b.WriteString("AddressType=")
	b.WriteString(addrType)
	b.WriteString("\nSupportedTechnologies=LE;\nTrusted=true\nBlocked=false\n\n")
	if st.LTKHex != "" {
		b.WriteString("[LongTermKey]\n")
		b.WriteString("Key=" + strings.ToUpper(st.LTKHex) + "\n")
		fmt.Fprintf(&b, "Authenticated=%d\n", auth)
		fmt.Fprintf(&b, "EncSize=%d\n", keySize)
		fmt.Fprintf(&b, "EDiv=%d\n", st.EDIV)
		fmt.Fprintf(&b, "Rand=%d\n\n", st.ERand)
	}
	if st.IRKHex != "" {
		b.WriteString("[IdentityResolvingKey]\n")
		b.WriteString("Key=" + strings.ToUpper(st.IRKHex) + "\n\n")
	}
	return b.String()
}

// EncodeLoadLTKParams builds the payload for MGMT_OP_LOAD_LONG_TERM_KEYS (0x0013).
func EncodeLoadLTKParams(debugKeys bool, items []domain.BondingState) ([]byte, error) {
	valid := make([]domain.BondingState, 0, len(items))
	for _, it := range items {
		if it.LTKHex != "" && it.DeviceMAC != "" {
			valid = append(valid, it)
		}
	}
	buf := make([]byte, 3+len(valid)*36)
	if debugKeys {
		buf[0] = 1
	}
	binary.LittleEndian.PutUint16(buf[1:3], uint16(len(valid)))
	off := 3
	for _, it := range valid {
		bd, err := ParseBDAddrLE(it.DeviceMAC)
		if err != nil {
			return nil, err
		}
		keyBytes, err := hex.DecodeString(strings.TrimSpace(it.LTKHex))
		if err != nil || len(keyBytes) != 16 {
			return nil, fmt.Errorf("invalid LTK hex for %s", it.DeviceMAC)
		}
		copy(buf[off:off+6], bd[:])
		buf[off+6] = MgmtAddrTypeFromString(it.AddressType)
		isSC := it.EDIV == 0 && it.ERand == 0
		switch {
		case isSC && it.Authenticated:
			buf[off+7] = MgmtLTKP256Auth
		case isSC:
			buf[off+7] = MgmtLTKP256Unauth
		case it.Authenticated:
			buf[off+7] = MgmtLTKAuth
		default:
			buf[off+7] = MgmtLTKUnauth
		}
		buf[off+8] = 1 // Central (master)
		ks := it.KeySize
		if ks == 0 {
			ks = 16
		}
		buf[off+9] = ks
		binary.LittleEndian.PutUint16(buf[off+10:off+12], it.EDIV)
		binary.LittleEndian.PutUint64(buf[off+12:off+20], it.ERand)
		// BlueZ src/adapter.c load_ltks copies key hex bytes directly via str2buf (no reversal).
		copy(buf[off+20:off+36], keyBytes)
		off += 36
	}
	return buf, nil
}

// EncodeLoadIRKParams builds the payload for MGMT_OP_LOAD_IRKS (0x0030).
func EncodeLoadIRKParams(items []domain.BondingState) ([]byte, error) {
	valid := make([]domain.BondingState, 0, len(items))
	for _, it := range items {
		if it.IRKHex != "" && it.DeviceMAC != "" {
			valid = append(valid, it)
		}
	}
	buf := make([]byte, 2+len(valid)*23)
	binary.LittleEndian.PutUint16(buf[0:2], uint16(len(valid)))
	off := 2
	for _, it := range valid {
		bd, err := ParseBDAddrLE(it.DeviceMAC)
		if err != nil {
			return nil, err
		}
		keyBytes, err := hex.DecodeString(strings.TrimSpace(it.IRKHex))
		if err != nil || len(keyBytes) != 16 {
			return nil, fmt.Errorf("invalid IRK hex for %s", it.DeviceMAC)
		}
		copy(buf[off:off+6], bd[:])
		buf[off+6] = MgmtAddrTypeFromString(it.AddressType)
		// BlueZ src/adapter.c load_irks copies key hex bytes directly via str2buf (no reversal).
		copy(buf[off+7:off+23], keyBytes)
		off += 23
	}
	return buf, nil
}

func mgmtStatusError(op uint16, status uint8) error {
	switch status {
	case MgmtStatusSuccess:
		return nil
	case MgmtStatusNotSupported:
		return fmt.Errorf("mgmt op 0x%04x not supported by kernel/controller (status=0x%02x)", op, status)
	case MgmtStatusPermissionDen:
		return fmt.Errorf("mgmt op 0x%04x permission denied (need root or CAP_NET_ADMIN)", op)
	default:
		return fmt.Errorf("mgmt op 0x%04x failed (status=0x%02x)", op, status)
	}
}

func trimNullString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return strings.TrimSpace(string(b[:i]))
		}
	}
	return strings.TrimSpace(string(b))
}

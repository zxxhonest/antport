//go:build windows && amd64 && !no_bt_roam

package bluetooth

import (
	"testing"
	"unsafe"
)

func TestWindowsGATTStructLayoutsAMD64(t *testing.T) {
	if got := unsafe.Sizeof(bthLeUUID{}); got != 20 {
		t.Fatalf("sizeof(BTH_LE_UUID)=%d, want 20", got)
	}
	if got := unsafe.Sizeof(bthLeGattService{}); got != 24 {
		t.Fatalf("sizeof(BTH_LE_GATT_SERVICE)=%d, want 24", got)
	}
	if got := unsafe.Sizeof(bthLeGattCharacteristic{}); got != 36 {
		t.Fatalf("sizeof(BTH_LE_GATT_CHARACTERISTIC)=%d, want 36", got)
	}
	if got := unsafe.Sizeof(spDeviceInterfaceData{}); got != 32 {
		t.Fatalf("sizeof(SP_DEVICE_INTERFACE_DATA)=%d, want 32", got)
	}
}

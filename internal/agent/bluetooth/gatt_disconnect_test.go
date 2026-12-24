package bluetooth

import (
	"reflect"
	"testing"
)

func TestClassifyBLEGATTChildren_V99(t *testing.T) {
	children := []string{
		`BTHLEDevice\{00001800-0000-1000-8000-00805f9b34fb}_Dev_VID&023151_PID&5027_REV&0300_f4ee254e486d\8&27ec457&0&0005`,
		`BTHLEDevice\{00001801-0000-1000-8000-00805f9b34fb}_Dev_VID&023151_PID&5027_REV&0300_f4ee254e486d\8&27ec457&0&0008`,
		`BTHLEDevice\{0000180a-0000-1000-8000-00805f9b34fb}_Dev_VID&023151_PID&5027_REV&0300_f4ee254e486d\8&27ec457&0&0009`,
		`BTHLEDevice\{0000180f-0000-1000-8000-00805f9b34fb}_Dev_VID&023151_PID&5027_REV&0300_f4ee254e486d\8&27ec457&0&000c`,
		`BTHLEDevice\{00001812-0000-1000-8000-00805f9b34fb}_Dev_VID&023151_PID&5027_REV&0300_f4ee254e486d\8&27ec457&0&0017`,
	}
	hidIDs, otherIDs := ClassifyBLEGATTChildren(children)
	wantHID := []string{
		`BTHLEDevice\{00001812-0000-1000-8000-00805f9b34fb}_Dev_VID&023151_PID&5027_REV&0300_f4ee254e486d\8&27ec457&0&0017`,
	}
	if !reflect.DeepEqual(hidIDs, wantHID) {
		t.Fatalf("hidIDs mismatch:\ngot:  %#v\nwant: %#v", hidIDs, wantHID)
	}
	if len(otherIDs) != 4 {
		t.Fatalf("expected 4 non-HID GATT services, got %d (%#v)", len(otherIDs), otherIDs)
	}
	for _, id := range otherIDs {
		if IsHIDOverGATTInstanceID(id) {
			t.Fatalf("HID service leaked into otherIDs: %s", id)
		}
	}
}

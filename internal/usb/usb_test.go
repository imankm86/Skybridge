package usb

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakeRunner struct {
	outputs map[string]string
	errs    map[string]error
	calls   []string
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, key)
	if err, ok := f.errs[key]; ok {
		return f.outputs[key], err
	}
	return f.outputs[key], nil
}

func TestParseHardwarePorts(t *testing.T) {
	sample := `Hardware Port: Wi-Fi
Device: en0
Ethernet Address: a4:83:e7:11:22:33

Hardware Port: iPhone USB
Device: en7
Ethernet Address: 02:1a:2b:3c:4d:5e
`
	dev, port, mac, ok := ParseHardwarePorts(sample)
	if !ok {
		t.Fatal("expected to find iPhone USB port")
	}
	if dev != "en7" || port != "iPhone USB" || mac != "02:1a:2b:3c:4d:5e" {
		t.Fatalf("unexpected result: dev=%q port=%q mac=%q", dev, port, mac)
	}
}

func TestParseTetherStatusJSONAndText(t *testing.T) {
	jsonOut := `{"result":{"Active":true,"Primary Interface":"en0","Device Roster":["iPhone-1"]}}`
	st := ParseTetherStatus(jsonOut)
	if !st.Active || st.PrimaryInterface != "en0" || len(st.Devices) != 1 {
		t.Fatalf("unexpected JSON tether state: %+v", st)
	}

	// Real macOS CombinedOutput() format: human text on stderr + JSON object on stdout with nested Primary Interface map.
	combinedInactive := `Tetherator status:
    Active: false
    Standalone: false
    Device Roster: (none)
    Primary Interface: (none)
{"name":"status","result":{"Active":false,"Device Roster":[],"Primary Interface":{"BSD Name":"Unknown","IP Address":"Unknown","Mbps":0,"User Readable":"Unknown","Wired":false},"Standalone":false}}`
	stInactive := ParseTetherStatus(combinedInactive)
	if stInactive.Active || stInactive.PrimaryInterface != "" || len(stInactive.Devices) != 0 {
		t.Fatalf("unexpected combined inactive tether state: %+v", stInactive)
	}

	combinedActive := `Tetherator status:
    Active: true
    Standalone: false
    Device Roster:
        iPhone
    Primary Interface: en0
{"name":"status","result":{"Active":true,"Device Roster":[{"Name":"Iman's iPhone","ECID":12345}],"Primary Interface":{"BSD Name":"en0","IP Address":"192.168.8.166","Mbps":866,"User Readable":"Wi-Fi","Wired":false},"Standalone":false}}`
	stActive := ParseTetherStatus(combinedActive)
	if !stActive.Active || stActive.PrimaryInterface != "en0" || len(stActive.Devices) != 1 || stActive.Devices[0] != "Iman's iPhone" {
		t.Fatalf("unexpected combined active tether state: %+v", stActive)
	}

	txtOut := "Tetherator status:\n    Active: true\n    Primary Interface: en0\n"
	st2 := ParseTetherStatus(txtOut)
	if !st2.Active || st2.PrimaryInterface != "en0" {
		t.Fatalf("unexpected text tether state: %+v", st2)
	}
}

func TestDetectorHotspotConflict(t *testing.T) {
	r := &fakeRunner{
		outputs: map[string]string{
			"networksetup -listallhardwareports": "Hardware Port: iPhone USB\nDevice: en7\nEthernet Address: 02:11:22:33:44:55\n",
			"ipconfig getifaddr en7":             "172.20.10.2\n",
		},
	}
	d := &Detector{Runner: r}
	st, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect error: %v", err)
	}
	if !st.USBConnected || st.InterfaceName != "en7" || !st.HotspotConflict {
		t.Fatalf("expected hotspot conflict on en7, got %+v", st)
	}
}

func TestDetectorIOUSBAndTetherEnable(t *testing.T) {
	r := &fakeRunner{
		outputs: map[string]string{
			"AssetCacheTetheratorUtil -j status":   `{"result":{"Active":false}}`,
			"networksetup -listallhardwareports":   "Hardware Port: Wi-Fi\nDevice: en0\n",
			"ioreg -p IOUSB -w0":                   "  +-o iPhone@00100000  <class IOUSBHostDevice>",
			"AssetCacheManagerUtil -j isActivated": `{"result":{"activated":true}}`,
			"AssetCacheTetheratorUtil enable":      "enabled",
		},
	}
	d := &Detector{Runner: r}
	st, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect error: %v", err)
	}
	if !st.USBConnected || !st.NeedsCDCActivation {
		t.Fatalf("expected USBConnected + NeedsCDCActivation, got %+v", st)
	}

	if err := d.EnableTether(context.Background()); err != nil {
		t.Fatalf("EnableTether failed: %v", err)
	}
	// Should NOT call AssetCacheManagerUtil activate since isActivated returned true.
	for _, c := range r.calls {
		if c == "AssetCacheManagerUtil activate" {
			t.Fatalf("did not expect redundant activate call; calls=%v", r.calls)
		}
	}
}

func TestDetectorMultiDeviceAndSecondPortHotspotConflict(t *testing.T) {
	// Two iPhones plugged in simultaneously via USB-C ports (no Personal Hotspot).
	r := &fakeRunner{
		outputs: map[string]string{
			"AssetCacheTetheratorUtil -j status": `{"name":"status","result":{"Active":false,"Device Roster":[],"Primary Interface":{"BSD Name":"Unknown"}}}`,
			"networksetup -listallhardwareports": "Hardware Port: Wi-Fi\nDevice: en0\n",
			"ioreg -p IOUSB -w0": "+-o Root  <class IORegistryEntry>\n" +
				"  +-o AppleT8103USBXHCI@01000000  <class AppleT8103USBXHCI>\n" +
				"    +-o iPhone@01100000  <class IOUSBHostDevice>\n" +
				"  +-o AppleT8103USBXHCI@00000000  <class AppleT8103USBXHCI>\n" +
				"    +-o iPhone@00100000  <class IOUSBHostDevice>\n",
		},
	}
	d := &Detector{Runner: r}
	st, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect error: %v", err)
	}
	if !st.USBConnected || st.DeviceCount != 2 || len(st.Devices) != 2 || !st.NeedsCDCActivation {
		t.Fatalf("expected 2 connected iPhones needing Tetherator, got %+v", st)
	}

	// Second iPhone has Personal Hotspot ON -> must detect HotspotConflict.
	rConflict := &fakeRunner{
		outputs: map[string]string{
			"AssetCacheTetheratorUtil -j status": `{"result":{"Active":false}}`,
			"networksetup -listallhardwareports": "Hardware Port: iPhone USB\nDevice: en7\nEthernet Address: 02:11:22:33:44:55\n\n" +
				"Hardware Port: iPhone USB 2\nDevice: en8\nEthernet Address: 02:66:77:88:99:aa\n",
			"ipconfig getifaddr en7": "",
			"ipconfig getifaddr en8": "172.20.10.3\n",
			"ioreg -p IOUSB -w0":     "  +-o iPhone@01100000  <class IOUSBHostDevice>\n  +-o iPhone@00100000  <class IOUSBHostDevice>\n",
		},
	}
	d2 := &Detector{Runner: rConflict}
	st2, err := d2.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect conflict error: %v", err)
	}
	if !st2.HotspotConflict || st2.InterfaceName != "en8" || st2.DeviceCount != 2 {
		t.Fatalf("expected HotspotConflict on en8 with DeviceCount=2, got %+v", st2)
	}
}

func TestDetectorBothCommandsFail(t *testing.T) {
	r := &fakeRunner{
		errs: map[string]error{
			"networksetup -listallhardwareports": errors.New("not darwin"),
			"ioreg -p IOUSB -w0":                 errors.New("not darwin"),
		},
	}
	d := &Detector{Runner: r}
	if _, err := d.Detect(context.Background()); err == nil {
		t.Fatal("expected error when both detection commands fail")
	}
}

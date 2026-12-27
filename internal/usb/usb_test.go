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

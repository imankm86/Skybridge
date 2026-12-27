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
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	key := name + " " + strings.Join(args, " ")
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

Hardware Port: Thunderbolt Bridge
Device: bridge0
Ethernet Address: 36:6e:24:aa:bb:cc
`
	dev, port, mac, ok := ParseHardwarePorts(sample)
	if !ok {
		t.Fatal("expected to find iPhone USB port")
	}
	if dev != "en7" || port != "iPhone USB" || mac != "02:1a:2b:3c:4d:5e" {
		t.Fatalf("unexpected result: dev=%q port=%q mac=%q", dev, port, mac)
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

func TestDetectorNeedsCDCActivation(t *testing.T) {
	r := &fakeRunner{
		outputs: map[string]string{
			"networksetup -listallhardwareports": "Hardware Port: Wi-Fi\nDevice: en0\nEthernet Address: aa:bb:cc:dd:ee:ff\n",
			"ioreg -p IOUSB -w0 -l":              `+-o iPhone@01100000  <class IOUSBHostDevice>\n  "USB Product Name" = "iPhone"`,
		},
		errs: map[string]error{},
	}
	d := &Detector{Runner: r}
	st, err := d.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect error: %v", err)
	}
	if !st.USBConnected || !st.NeedsCDCActivation || st.InterfaceName != "" {
		t.Fatalf("expected USBConnected + NeedsCDCActivation, got %+v", st)
	}
}

func TestDetectorBothCommandsFail(t *testing.T) {
	r := &fakeRunner{
		errs: map[string]error{
			"networksetup -listallhardwareports": errors.New("not darwin"),
			"ioreg -p IOUSB -w0 -l":              errors.New("not darwin"),
		},
	}
	d := &Detector{Runner: r}
	if _, err := d.Detect(context.Background()); err == nil {
		t.Fatal("expected error when both detection commands fail")
	}
}

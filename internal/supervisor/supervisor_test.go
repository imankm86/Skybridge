package supervisor

import (
	"context"
	"net/netip"
	"sync"
	"testing"
	"time"

	"skybridge/internal/config"
	"skybridge/internal/netif"
	"skybridge/internal/pf"
	"skybridge/internal/usb"
	"skybridge/internal/usbmux"
)

type fakeUSB struct {
	mu       sync.Mutex
	status   usb.DeviceStatus
	enables  int
	disables int
}

func (f *fakeUSB) Detect(context.Context) (usb.DeviceStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, nil
}
func (f *fakeUSB) EnableTether(context.Context) error {
	f.mu.Lock()
	f.enables++
	f.status.Tether.Active = true
	f.status.NeedsCDCActivation = false
	f.mu.Unlock()
	return nil
}
func (f *fakeUSB) DisableTether(context.Context) error {
	f.mu.Lock()
	f.disables++
	f.status.Tether.Active = false
	f.mu.Unlock()
	return nil
}

type fakeNet struct {
	mu       sync.Mutex
	upstream netif.UpstreamState
	online   bool
	captive  bool
	counters netif.Counters
	cleared  int
}

func (f *fakeNet) DetectUpstream(context.Context, string, string) (netif.UpstreamState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.upstream, nil
}
func (f *fakeNet) ConfigureUSBInterface(context.Context, string, netip.Addr, netip.Addr) error {
	return nil
}
func (f *fakeNet) ClearUSBInterface(context.Context, string, netip.Addr) error {
	f.mu.Lock()
	f.cleared++
	f.mu.Unlock()
	return nil
}
func (f *fakeNet) ReadCounters(context.Context, string) (netif.Counters, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counters, nil
}
func (f *fakeNet) ProbeInternet(context.Context, string) (bool, bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.online, f.captive, "ok"
}

type fakePF struct {
	mu        sync.Mutex
	active    bool
	applies   int
	teardowns int
	lastSpec  pf.RuleSpec
}

func (f *fakePF) Apply(_ context.Context, spec pf.RuleSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = true
	f.applies++
	f.lastSpec = spec
	return nil
}
func (f *fakePF) Teardown(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = false
	f.teardowns++
	return nil
}
func (f *fakePF) Active() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}
func (f *fakePF) InspectRules(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.active {
		return "", nil
	}
	return "scrub out on en0 all min-ttl 64 fragment reassemble", nil
}

type fakeDNS struct{}

func (fakeDNS) Upstreams(context.Context) ([]string, error) { return []string{"172.19.0.1:53"}, nil }

type fakeUSBMux struct {
	mu       sync.Mutex
	devices  []usbmux.Device
	probeErr error
}

func (f *fakeUSBMux) ListUSBDevices(context.Context) ([]usbmux.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]usbmux.Device(nil), f.devices...), nil
}
func (f *fakeUSBMux) ProbePort(context.Context, uint16) (usbmux.Device, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.probeErr != nil {
		return usbmux.Device{}, f.probeErr
	}
	if len(f.devices) == 0 {
		return usbmux.Device{}, context.DeadlineExceeded
	}
	return f.devices[0], nil
}

type fakeSysProxy struct {
	mu       sync.Mutex
	active   bool
	applies  int
	restores int
}

func (f *fakeSysProxy) Apply(context.Context, string, int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = true
	f.applies++
	return nil
}
func (f *fakeSysProxy) Restore(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = false
	f.restores++
	return nil
}
func (f *fakeSysProxy) Active() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

func TestSupervisorLifecycleAndRecovery(t *testing.T) {
	cfg := config.Default()
	cfg.PollInterval = time.Second

	fu := &fakeUSB{status: usb.DeviceStatus{USBConnected: true, InterfaceName: "en7", HardwarePort: "iPhone USB"}}
	fn := &fakeNet{
		upstream: netif.UpstreamState{Interface: "en0", IPv4: "172.19.0.42", Gateway: "172.19.0.1"},
		online:   true,
	}
	fp := &fakePF{}

	sup := New(cfg, Deps{
		USB:          fu,
		Net:          fn,
		PF:           fp,
		DNSResolver:  fakeDNS{},
		DisablePorts: true,
	})

	ctx := context.Background()

	// Default autoStart=false -> stays idle even with iPhone connected.
	sup.Reconcile(ctx)
	if st := sup.Status(); st.State != "idle" || fp.Active() {
		t.Fatalf("expected idle before StartSharing, got %+v", st)
	}

	// User enables sharing -> transitions to active & applies pf NAT + TTL scrub.
	if err := sup.StartSharing(ctx); err != nil {
		t.Fatalf("StartSharing: %v", err)
	}
	st := sup.Status()
	if st.State != "active" || !fp.Active() || fp.lastSpec.MinTTL != 65 {
		t.Fatalf("expected active with min-ttl 65, got state=%s pfActive=%v spec=%+v", st.State, fp.Active(), fp.lastSpec)
	}

	// Switch mode to proxy -> re-applies pf in proxy-only mode.
	if err := sup.SetMode(ctx, config.ModeProxy); err != nil {
		t.Fatalf("SetMode: %v", err)
	}
	if fp.lastSpec.Mode != config.ModeProxy || fp.applies < 2 {
		t.Fatalf("expected pf re-apply in proxy mode, applies=%d mode=%s", fp.applies, fp.lastSpec.Mode)
	}

	// Simulate iPhone unplug -> cleanly tears down pf and transitions to waiting_usb.
	fu.mu.Lock()
	fu.status = usb.DeviceStatus{USBConnected: false}
	fu.mu.Unlock()
	sup.Reconcile(ctx)
	if st := sup.Status(); st.State != "waiting_usb" || fp.Active() {
		t.Fatalf("expected waiting_usb and inactive pf on unplug, got state=%s pf=%v", st.State, fp.Active())
	}

	// Simulate Personal Hotspot conflict on replug -> conflict state.
	fu.mu.Lock()
	fu.status = usb.DeviceStatus{USBConnected: true, InterfaceName: "en7", HotspotConflict: true, ExistingIPv4: "172.20.10.2"}
	fu.mu.Unlock()
	sup.Reconcile(ctx)
	if st := sup.Status(); st.State != "conflict" {
		t.Fatalf("expected conflict state when hotspot is on, got %s", st.State)
	}

	// Doctor report should surface the conflict cleanly.
	doc := sup.Doctor(ctx)
	if len(doc.Checks) == 0 || doc.Checks[0].Status != "fail" {
		t.Fatalf("expected doctor fail check on hotspot conflict, got %+v", doc.Checks)
	}
}

func TestSupervisorNativeTetheratorFlow(t *testing.T) {
	cfg := config.Default()
	fu := &fakeUSB{status: usb.DeviceStatus{USBConnected: true, NeedsCDCActivation: true}}
	fn := &fakeNet{
		upstream: netif.UpstreamState{Interface: "en0", IPv4: "192.168.8.166", Gateway: "192.168.8.1"},
		online:   true,
	}
	fp := &fakePF{}

	sup := New(cfg, Deps{USB: fu, Net: fn, PF: fp, DNSResolver: fakeDNS{}, DisablePorts: true})
	ctx := context.Background()

	if err := sup.StartSharing(ctx); err != nil {
		t.Fatalf("StartSharing: %v", err)
	}
	if st := sup.Status(); st.State != "active" || fu.enables != 1 || !fp.lastSpec.TetheredScrubOnly {
		t.Fatalf("expected active native tetherator with scrub-only pf, got state=%s enables=%d spec=%+v", st.State, fu.enables, fp.lastSpec)
	}

	if err := sup.StopSharing(ctx); err != nil {
		t.Fatalf("StopSharing: %v", err)
	}
	if fu.disables != 1 || fp.Active() {
		t.Fatalf("expected DisableTether and pf teardown, disables=%d pfActive=%v", fu.disables, fp.Active())
	}
}

func TestSupervisorMultiDeviceNativeTetherator(t *testing.T) {
	cfg := config.Default()
	fu := &fakeUSB{status: usb.DeviceStatus{
		USBConnected:       true,
		DeviceCount:        2,
		Devices:            []string{"iPhone", "iPhone"},
		NeedsCDCActivation: true,
	}}
	fn := &fakeNet{
		upstream: netif.UpstreamState{Interface: "en0", IPv4: "192.168.8.166", Gateway: "192.168.8.1"},
		online:   true,
	}
	fp := &fakePF{}

	sup := New(cfg, Deps{USB: fu, Net: fn, PF: fp, DNSResolver: fakeDNS{}, DisablePorts: true})
	ctx := context.Background()

	if err := sup.StartSharing(ctx); err != nil {
		t.Fatalf("StartSharing: %v", err)
	}
	st := sup.Status()
	if st.State != "active" || st.USB.DeviceCount != 2 || fu.enables != 1 || !fp.lastSpec.TetheredScrubOnly {
		t.Fatalf("expected active multi-device tetherator, got st=%+v enables=%d spec=%+v", st, fu.enables, fp.lastSpec)
	}

	// Plugging in a 3rd device while active keeps the session up without re-enabling or tearing down.
	fu.mu.Lock()
	fu.status.DeviceCount = 3
	fu.status.Devices = []string{"iPhone 1", "iPhone 2", "iPad"}
	fu.status.InterfaceName = "bridge100"
	fu.mu.Unlock()
	sup.Reconcile(ctx)
	if st := sup.Status(); st.State != "active" || st.USB.DeviceCount != 3 || fu.enables != 1 || fu.disables != 0 {
		t.Fatalf("expected seamless 3-device expansion, got st=%+v enables=%d disables=%d", st, fu.enables, fu.disables)
	}
}

func TestSupervisorPhoneToMacDirection(t *testing.T) {
	cfg := config.Default()
	fu := &fakeUSB{status: usb.DeviceStatus{USBConnected: true, DeviceCount: 1, Devices: []string{"iPhone"}}}
	fm := &fakeUSBMux{
		devices:  []usbmux.Device{{DeviceID: 4, SerialNumber: "IPHONE-TEST", ConnectionType: "USB"}},
		probeErr: context.DeadlineExceeded,
	}
	fs := &fakeSysProxy{}
	fn := &fakeNet{upstream: netif.UpstreamState{Interface: "en0"}}
	fp := &fakePF{}

	sup := New(cfg, Deps{
		USB:          fu,
		USBMux:       fm,
		SysProxy:     fs,
		Net:          fn,
		PF:           fp,
		DNSResolver:  fakeDNS{},
		DisablePorts: true,
	})
	ctx := context.Background()

	if err := sup.SetDirection(ctx, config.DirectionPhoneToMac, 8888); err != nil {
		t.Fatalf("SetDirection: %v", err)
	}
	if err := sup.StartSharing(ctx); err != nil {
		t.Fatalf("StartSharing: %v", err)
	}

	// While iOS relay app isn't listening yet, state should wait cleanly without touching macOS System Proxy.
	if st := sup.Status(); st.State != "waiting_phone_proxy" || fs.Active() {
		t.Fatalf("expected waiting_phone_proxy before iOS relay starts, got state=%s sysproxy=%v", st.State, fs.Active())
	}

	// User starts iOS relay app -> next reconcile brings session active and enables System Proxy.
	fm.mu.Lock()
	fm.probeErr = nil
	fm.mu.Unlock()
	sup.Reconcile(ctx)
	if st := sup.Status(); st.State != "active" || !st.SysProxyActive || !st.PhoneProxyReachable || fs.applies != 1 {
		t.Fatalf("expected active phone_to_mac session, got %+v applies=%d", st, fs.applies)
	}

	// Stopping sharing cleanly restores macOS System Proxy.
	if err := sup.StopSharing(ctx); err != nil {
		t.Fatalf("StopSharing: %v", err)
	}
	if fs.Active() || fs.restores != 1 {
		t.Fatalf("expected sysproxy restored cleanly, active=%v restores=%d", fs.Active(), fs.restores)
	}
}

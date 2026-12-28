package supervisor

import (
	"context"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"skybridge/internal/config"
	"skybridge/internal/control"
	"skybridge/internal/dhcp"
	"skybridge/internal/dns"
	"skybridge/internal/netif"
	"skybridge/internal/pf"
	"skybridge/internal/proxy"
	"skybridge/internal/sysproxy"
	"skybridge/internal/usb"
	"skybridge/internal/usbmux"
)

// USBDetector abstracts internal/usb.Detector for testing.
type USBDetector interface {
	Detect(ctx context.Context) (usb.DeviceStatus, error)
	EnableTether(ctx context.Context) error
	DisableTether(ctx context.Context) error
}

// USBMuxClient abstracts internal/usbmux.Client for testing.
type USBMuxClient interface {
	ListUSBDevices(ctx context.Context) ([]usbmux.Device, error)
	ProbePort(ctx context.Context, phonePort uint16) (usbmux.Device, error)
}

// SysProxyManager abstracts internal/sysproxy.Manager for testing.
type SysProxyManager interface {
	Apply(ctx context.Context, host string, port int) error
	Restore(ctx context.Context) error
	Active() bool
}

// NetManager abstracts internal/netif.Manager for testing.
type NetManager interface {
	DetectUpstream(ctx context.Context, overrideIface, excludeIface string) (netif.UpstreamState, error)
	ConfigureUSBInterface(ctx context.Context, iface string, hostIP, mask netip.Addr) error
	ClearUSBInterface(ctx context.Context, iface string, hostIP netip.Addr) error
	ReadCounters(ctx context.Context, iface string) (netif.Counters, error)
	ProbeInternet(ctx context.Context, probeURL string) (online bool, captive bool, msg string)
}

// PFManager abstracts internal/pf.Manager for testing.
type PFManager interface {
	Apply(ctx context.Context, spec pf.RuleSpec) error
	Teardown(ctx context.Context) error
	Active() bool
	InspectRules(ctx context.Context) (string, error)
}

// ServiceRunner abstracts a long-running background network service (DHCP/DNS/Proxy).
type ServiceRunner interface {
	Start(ctx context.Context) error
	Stop()
}

// Deps allows injecting real or fake platform dependencies.
type Deps struct {
	USB          USBDetector
	USBMux       USBMuxClient
	SysProxy     SysProxyManager
	Net          NetManager
	PF           PFManager
	DNSResolver  dns.UpstreamResolver
	DisablePorts bool // Used in unit tests to skip binding privileged ports 53/67
}

// Supervisor manages the SkyBridge state machine, services, sleep/wake recovery, and telemetry.
type Supervisor struct {
	cfg  config.Config
	deps Deps

	reconcileMu sync.Mutex // Serializes state transitions & port bind/teardown across ticker and API calls.

	mu                  sync.RWMutex
	state               string
	enabled             bool
	autoStart           bool
	direction           config.Direction
	phoneProxyPort      int
	phoneProxyReachable bool
	mode                config.Mode
	usbStatus           usb.DeviceStatus
	upstream            netif.UpstreamState
	activeUSB           string
	activeUpstream      string
	nativeTetherActive  bool
	phoneRelayActive    bool
	lastError           string
	startedAt           *time.Time
	lastPollWall        time.Time
	lastHealthCheck     time.Time

	baseCounters    netif.Counters
	prevCounters    netif.Counters
	prevCounterTime time.Time
	hasBaseCounters bool
	sessionBytesIn  uint64
	sessionBytesOut uint64
	rateInBPS       float64
	rateOutBPS      float64

	sessionCancel context.CancelFunc
	dhcpSrv       *dhcp.Server
	dnsSrv        *dns.Forwarder
	proxySrv      *proxy.Server
	usbRelay      *usbmux.Relay

	logMu sync.Mutex
	logs  []string
}

// New creates a Supervisor with the given config and dependencies.
func New(cfg config.Config, deps Deps) *Supervisor {
	if deps.USB == nil {
		deps.USB = usb.NewDetector(cfg.USBInterface)
	}
	if deps.USBMux == nil {
		deps.USBMux = usbmux.NewClient(usbmux.DefaultSocketPath)
	}
	if deps.SysProxy == nil {
		deps.SysProxy = sysproxy.NewManager()
	}
	if deps.Net == nil {
		deps.Net = netif.NewManager()
	}
	if deps.PF == nil {
		deps.PF = pf.NewManager(cfg.PFAnchor)
	}
	if deps.DNSResolver == nil {
		deps.DNSResolver = dns.ScutilResolver{ExcludeIP: cfg.HostIP.String()}
	}
	dir := cfg.Direction
	if !dir.Valid() {
		dir = config.DirectionMacToPhone
	}
	phonePort := cfg.PhoneProxyPort
	if phonePort <= 0 {
		phonePort = 8888
	}
	if cfg.LocalRelayPort <= 0 {
		cfg.LocalRelayPort = 10888
	}

	return &Supervisor{
		cfg:            cfg,
		deps:           deps,
		state:          "idle",
		autoStart:      cfg.AutoStart,
		direction:      dir,
		phoneProxyPort: phonePort,
		mode:           cfg.Mode,
		logs:           make([]string, 0, 200),
	}
}

// Run starts the main supervisor reconciliation loop until ctx is canceled.
func (s *Supervisor) Run(ctx context.Context) {
	s.logf("skybridged started (mode=%s auto_start=%v subnet=%s)", s.mode, s.autoStart, s.cfg.SubnetCIDR)
	s.mu.Lock()
	s.lastPollWall = time.Now()
	s.mu.Unlock()

	s.Reconcile(ctx)

	ticker := time.NewTicker(s.cfg.PollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			_ = s.Shutdown(context.Background())
			return
		case <-ticker.C:
			s.Reconcile(ctx)
		}
	}
}

// Shutdown cleanly tears down all running services, pf rules, and USB IP configuration.
func (s *Supervisor) Shutdown(ctx context.Context) error {
	s.logf("shutting down skybridged")
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	s.mu.Lock()
	s.enabled = false
	s.mu.Unlock()
	return s.teardownSession(ctx, "idle")
}

// StartSharing enables internet sharing and immediately reconciles.
func (s *Supervisor) StartSharing(ctx context.Context) error {
	s.mu.Lock()
	s.enabled = true
	s.lastError = ""
	s.mu.Unlock()
	s.logf("sharing enabled by user")
	s.Reconcile(ctx)
	return nil
}

// StopSharing disables internet sharing and cleanly tears down rules/services.
func (s *Supervisor) StopSharing(ctx context.Context) error {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	s.mu.Lock()
	s.enabled = false
	s.mu.Unlock()
	s.logf("sharing disabled by user")
	return s.teardownSession(ctx, "idle")
}

// SetMode switches between nat, proxy, and both; reapplies live if currently active.
func (s *Supervisor) SetMode(ctx context.Context, mode config.Mode) error {
	if !mode.Valid() {
		return fmt.Errorf("invalid mode %q", mode)
	}
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	s.mu.Lock()
	prev := s.mode
	s.mode = mode
	wasActive := s.state == "active" && s.direction == config.DirectionMacToPhone
	s.mu.Unlock()

	s.logf("mode changed: %s -> %s", prev, mode)
	if wasActive {
		_ = s.teardownSession(ctx, "recovering")
		s.reconcileLocked(ctx)
	}
	return nil
}

// SetDirection switches between mac_to_phone (Mac Wi-Fi -> iPhone) and phone_to_mac (iPhone Wi-Fi -> Mac over USB).
func (s *Supervisor) SetDirection(ctx context.Context, dir config.Direction, phoneProxyPort int) error {
	if !dir.Valid() {
		return fmt.Errorf("invalid direction %q", dir)
	}
	if phoneProxyPort < 0 || phoneProxyPort > 65535 {
		return fmt.Errorf("invalid phone proxy port %d", phoneProxyPort)
	}

	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	s.mu.Lock()
	prevDir := s.direction
	prevPort := s.phoneProxyPort
	s.direction = dir
	if phoneProxyPort > 0 {
		s.phoneProxyPort = phoneProxyPort
	}
	s.lastError = ""
	needRestart := s.state != "idle" && (prevDir != dir || (dir == config.DirectionPhoneToMac && prevPort != s.phoneProxyPort))
	enabled := s.enabled
	s.mu.Unlock()

	s.logf("direction changed: %s -> %s (phone_port=%d)", prevDir, dir, s.phoneProxyPort)
	if needRestart {
		_ = s.teardownSession(ctx, "recovering")
	}
	if enabled || needRestart {
		s.reconcileLocked(ctx)
	}
	return nil
}

// SetAutoStart enables or disables automatic sharing whenever an iPhone is plugged in.
func (s *Supervisor) SetAutoStart(enabled bool) {
	s.mu.Lock()
	s.autoStart = enabled
	s.mu.Unlock()
	s.logf("auto_start set to %v", enabled)
}

// CheckUSB triggers an immediate live check of the iPhone USB cable, CDC-NCM interface, and upstream Wi-Fi.
func (s *Supervisor) CheckUSB(ctx context.Context) (control.StatusSnapshot, error) {
	s.mu.Lock()
	s.lastHealthCheck = time.Time{} // force fresh captive portal probe
	s.mu.Unlock()
	s.Reconcile(ctx)

	// If idle (sharing toggled off), still refresh upstream Wi-Fi so the UI shows live readiness.
	s.mu.RLock()
	idle := s.state == "idle"
	usbIf := s.usbStatus.InterfaceName
	s.mu.RUnlock()
	if idle {
		if upSt, err := s.deps.Net.DetectUpstream(ctx, s.cfg.UpstreamInterface, usbIf); err == nil {
			online, captive, msg := s.deps.Net.ProbeInternet(ctx, s.cfg.CaptiveProbeURL)
			upSt.Online = online
			upSt.CaptivePortal = captive
			upSt.ProbeMessage = msg
			s.mu.Lock()
			s.upstream = upSt
			s.lastHealthCheck = time.Now()
			s.mu.Unlock()
		}
	}
	return s.Status(), nil
}

// Reconcile runs one iteration of hardware detection, sleep/wake recovery, and session management.
func (s *Supervisor) Reconcile(ctx context.Context) {
	s.reconcileMu.Lock()
	defer s.reconcileMu.Unlock()
	s.reconcileLocked(ctx)
}

func (s *Supervisor) reconcileLocked(ctx context.Context) {
	now := time.Now()

	// Detect macOS sleep/wake via wall-clock gap much larger than PollInterval.
	s.mu.Lock()
	gap := now.Sub(s.lastPollWall)
	s.lastPollWall = now
	wasActive := s.state == "active"
	s.mu.Unlock()

	if wasActive && s.cfg.PollInterval > 0 && gap > s.cfg.PollInterval*5 && gap > 15*time.Second {
		s.logf("sleep/wake detected (gap=%s); resetting session for clean recovery", gap.Round(time.Second))
		_ = s.teardownSession(ctx, "recovering")
	}

	usbSt, usbErr := s.deps.USB.Detect(ctx)
	s.mu.Lock()
	prevDeviceCount := s.usbStatus.DeviceCount
	s.usbStatus = usbSt
	enabled := s.enabled
	autoStart := s.autoStart
	dir := s.direction
	phonePort := s.phoneProxyPort
	s.mu.Unlock()

	if wasActive && usbSt.DeviceCount != prevDeviceCount && usbSt.DeviceCount > 0 {
		s.logf("connected iOS USB devices changed: %d -> %d (%v)", prevDeviceCount, usbSt.DeviceCount, usbSt.Devices)
	}

	if usbErr != nil {
		s.setError(fmt.Sprintf("usb detect: %v", usbErr))
	}

	// Determine whether sharing should be active right now.
	shouldRun := enabled || (autoStart && usbSt.USBConnected)
	if !shouldRun {
		if dir == config.DirectionPhoneToMac && usbSt.USBConnected {
			// Passive reachability probe when idle so the UI shows whether SkyBridge Relay is ready on iPhone.
			_, probeErr := s.deps.USBMux.ProbePort(ctx, uint16(phonePort))
			s.mu.Lock()
			s.phoneProxyReachable = probeErr == nil
			s.mu.Unlock()
		}
		if s.currentState() != "idle" {
			_ = s.teardownSession(ctx, "idle")
		}
		return
	}

	if dir == config.DirectionPhoneToMac {
		s.reconcilePhoneToMac(ctx, usbSt, phonePort, now)
		return
	}

	if !usbSt.USBConnected {
		if s.currentState() == "active" {
			s.logf("iPhone unplugged; tearing down active session")
			_ = s.teardownSession(ctx, "waiting_usb")
		} else {
			s.setState("waiting_usb")
		}
		return
	}

	if usbSt.HotspotConflict {
		s.setError("iPhone Personal Hotspot is ON (172.20.10.x); turn OFF Personal Hotspot on iPhone")
		if s.currentState() == "active" {
			_ = s.teardownSession(ctx, "conflict")
		} else {
			s.setState("conflict")
		}
		return
	}

	upSt, upErr := s.deps.Net.DetectUpstream(ctx, s.cfg.UpstreamInterface, usbSt.InterfaceName)
	if upErr != nil {
		s.setError(fmt.Sprintf("upstream route: %v", upErr))
		if s.currentState() == "active" {
			_ = s.teardownSession(ctx, "waiting_upstream")
		} else {
			s.setState("waiting_upstream")
		}
		return
	}

	// Periodic internet/captive-portal probe (not every 2s poll).
	s.mu.RLock()
	needProbe := now.Sub(s.lastHealthCheck) >= s.cfg.HealthInterval || s.lastHealthCheck.IsZero()
	prevUp := s.upstream
	s.mu.RUnlock()

	if needProbe {
		online, captive, msg := s.deps.Net.ProbeInternet(ctx, s.cfg.CaptiveProbeURL)
		upSt.Online = online
		upSt.CaptivePortal = captive
		upSt.ProbeMessage = msg
		s.mu.Lock()
		s.lastHealthCheck = now
		s.upstream = upSt
		s.mu.Unlock()
	} else {
		upSt.Online = prevUp.Online
		upSt.CaptivePortal = prevUp.CaptivePortal
		upSt.ProbeMessage = prevUp.ProbeMessage
		s.mu.Lock()
		s.upstream = upSt
		s.mu.Unlock()
	}

	useNativeTether := usbSt.NeedsCDCActivation || usbSt.Tether.Active || usbSt.DeviceCount > 1 || usbSt.InterfaceName == "" || usbSt.InterfaceName == "bridge100" || usbSt.InterfaceName == "bridge101"

	// Check if already active on the exact same interfaces/mode.
	s.mu.RLock()
	sameSession := s.state == "active" && s.activeUpstream == upSt.Interface &&
		((useNativeTether && s.nativeTetherActive) || (!useNativeTether && !s.nativeTetherActive && s.activeUSB == usbSt.InterfaceName))
	counterIf := s.activeUSB
	s.mu.RUnlock()

	if sameSession {
		if usbSt.InterfaceName != "" {
			counterIf = usbSt.InterfaceName
		}
		s.updateCounters(ctx, counterIf, now)
		return
	}

	// Interfaces changed or starting fresh.
	if s.currentState() == "active" {
		s.logf("interface change detected (%s/%s -> %s/%s); re-arming", s.activeUSB, s.activeUpstream, usbSt.InterfaceName, upSt.Interface)
		_ = s.teardownSession(ctx, "attaching")
	}

	var startErr error
	if useNativeTether {
		startErr = s.startNativeTetherSession(ctx, usbSt.InterfaceName, upSt.Interface)
	} else {
		startErr = s.startSession(ctx, usbSt.InterfaceName, upSt.Interface)
	}
	if startErr != nil {
		s.setError(startErr.Error())
		s.logf("failed to start session: %v", startErr)
		_ = s.teardownSession(ctx, "error")
	}
}

func (s *Supervisor) reconcilePhoneToMac(ctx context.Context, usbSt usb.DeviceStatus, phonePort int, now time.Time) {
	muxDevices, muxErr := s.deps.USBMux.ListUSBDevices(ctx)
	hasUSB := len(muxDevices) > 0 || (muxErr != nil && usbSt.USBConnected)

	if !hasUSB {
		s.mu.Lock()
		s.phoneProxyReachable = false
		s.mu.Unlock()
		if s.currentState() == "active" {
			s.logf("iPhone unplugged; stopping USB relay and restoring macOS system proxy")
			_ = s.teardownSession(ctx, "waiting_usb")
		} else {
			s.setState("waiting_usb")
		}
		return
	}

	s.mu.RLock()
	relayActive := s.state == "active" && s.phoneRelayActive
	relay := s.usbRelay
	s.mu.RUnlock()

	if relayActive {
		if relay != nil {
			s.updateRelayCounters(relay.Stats(), now)
		}
		return
	}

	// Probe the iPhone proxy port over /var/run/usbmuxd before applying macOS System Proxy.
	dev, err := s.deps.USBMux.ProbePort(ctx, uint16(phonePort))
	if err != nil {
		s.mu.Lock()
		s.phoneProxyReachable = false
		s.lastError = fmt.Sprintf("Open SkyBridge Relay on your iPhone and tap Start (port %d)", phonePort)
		s.state = "waiting_phone_proxy"
		s.mu.Unlock()
		return
	}

	if s.currentState() == "active" {
		_ = s.teardownSession(ctx, "attaching")
	}

	if err := s.startPhoneToMacSession(ctx, usbSt, dev.DeviceID, phonePort); err != nil {
		s.setError(err.Error())
		s.logf("failed to start phone->mac session: %v", err)
		_ = s.teardownSession(ctx, "error")
	}
}

func (s *Supervisor) startPhoneToMacSession(ctx context.Context, usbSt usb.DeviceStatus, deviceID, phonePort int) error {
	s.setState("attaching")

	// Make sure macOS Tetherator (Mac -> iPhone) is off so it doesn't hijack the iPhone's route.
	if usbSt.Tether.Active {
		_ = s.deps.USB.DisableTether(ctx)
	}

	sessCtx, cancel := context.WithCancel(context.Background())
	var relay *usbmux.Relay
	listenAddr := fmt.Sprintf("127.0.0.1:%d", s.cfg.LocalRelayPort)

	if !s.deps.DisablePorts {
		var muxClient *usbmux.Client
		if realCli, ok := s.deps.USBMux.(*usbmux.Client); ok {
			muxClient = realCli
		}
		relay = usbmux.NewRelay(usbmux.RelayOptions{
			ListenAddr: listenAddr,
			DeviceID:   deviceID,
			PhonePort:  uint16(phonePort),
			Client:     muxClient,
		})
		go func() {
			if err := relay.Start(sessCtx); err != nil {
				s.logf("usbmux relay exited: %v", err)
			}
		}()
	}

	if err := s.deps.SysProxy.Apply(ctx, "127.0.0.1", s.cfg.LocalRelayPort); err != nil {
		cancel()
		if relay != nil {
			relay.Stop()
		}
		return err
	}

	now := time.Now()
	s.mu.Lock()
	s.sessionCancel = cancel
	s.usbRelay = relay
	s.phoneRelayActive = true
	s.phoneProxyReachable = true
	s.nativeTetherActive = false
	s.activeUSB = "usbmuxd"
	s.activeUpstream = "iPhone Wi-Fi"
	s.state = "active"
	s.lastError = ""
	s.startedAt = &now
	s.hasBaseCounters = false
	s.sessionBytesIn = 0
	s.sessionBytesOut = 0
	s.rateInBPS = 0
	s.rateOutBPS = 0
	s.mu.Unlock()

	s.logf("session ACTIVE (iPhone -> Mac via usbmuxd): local=%s -> iPhone:%d (macOS System Proxy enabled)",
		listenAddr, phonePort)
	return nil
}

func (s *Supervisor) updateRelayCounters(st usbmux.Stats, now time.Time) {
	// Map Download (iPhone -> Mac = BytesRX) to sessionBytesOut and Upload (Mac -> iPhone = BytesTX) to sessionBytesIn
	// so UI down/up arrows stay consistent across both directions.
	c := netif.Counters{BytesIn: st.BytesTX, BytesOut: st.BytesRX}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasBaseCounters {
		s.baseCounters = c
		s.prevCounters = c
		s.prevCounterTime = now
		s.hasBaseCounters = true
		return
	}
	if c.BytesIn >= s.baseCounters.BytesIn {
		s.sessionBytesIn = c.BytesIn - s.baseCounters.BytesIn
	}
	if c.BytesOut >= s.baseCounters.BytesOut {
		s.sessionBytesOut = c.BytesOut - s.baseCounters.BytesOut
	}
	dt := now.Sub(s.prevCounterTime).Seconds()
	if dt > 0 {
		if c.BytesIn >= s.prevCounters.BytesIn {
			s.rateInBPS = float64(c.BytesIn-s.prevCounters.BytesIn) / dt
		}
		if c.BytesOut >= s.prevCounters.BytesOut {
			s.rateOutBPS = float64(c.BytesOut-s.prevCounters.BytesOut) / dt
		}
	}
	s.prevCounters = c
	s.prevCounterTime = now
}

func (s *Supervisor) startNativeTetherSession(ctx context.Context, usbIface, upstreamIface string) error {
	s.setState("attaching")
	s.mu.RLock()
	mode := s.mode
	s.mu.RUnlock()

	s.logf("enabling macOS native USB Tetherator (AssetCacheTetheratorUtil enable)...")
	if err := s.deps.USB.EnableTether(ctx); err != nil {
		return err
	}

	// Layer non-conflicting TTL=64 normalization on Wi-Fi egress so airline gateways see TTL=64.
	if err := s.deps.PF.Apply(ctx, pf.RuleSpec{
		Anchor:            s.cfg.PFAnchor,
		UpstreamInterface: upstreamIface,
		MinTTL:            64,
		Mode:              mode,
		TetheredScrubOnly: true,
	}); err != nil {
		s.logf("pf TTL scrub warning (tethering still active): %v", err)
	}

	sessCtx, cancel := context.WithCancel(context.Background())
	var proxySrv *proxy.Server
	if !s.deps.DisablePorts && (mode == config.ModeProxy || mode == config.ModeBoth) {
		proxyHost := s.cfg.HostIP.String()
		s.mu.RLock()
		if s.usbStatus.ExistingIPv4 != "" && !s.usbStatus.HotspotConflict {
			proxyHost = s.usbStatus.ExistingIPv4
		}
		s.mu.RUnlock()
		proxySrv = proxy.NewServer(proxy.Options{
			ProxyListenAddr: fmt.Sprintf("0.0.0.0:%d", s.cfg.ProxyListenPort),
			WPADListenAddr:  fmt.Sprintf("0.0.0.0:%d", s.cfg.WPADListenPort),
			ProxyHost:       proxyHost,
			ProxyPort:       s.cfg.ProxyListenPort,
		})
		go func() {
			if err := proxySrv.Start(sessCtx); err != nil {
				s.logf("proxy server exited: %v", err)
			}
		}()
	}

	if usbIface == "" {
		usbIface = "bridge100"
	}

	now := time.Now()
	s.mu.Lock()
	s.sessionCancel = cancel
	s.proxySrv = proxySrv
	s.nativeTetherActive = true
	s.activeUSB = usbIface
	s.activeUpstream = upstreamIface
	s.state = "active"
	s.lastError = ""
	s.startedAt = &now
	s.hasBaseCounters = false
	s.sessionBytesIn = 0
	s.sessionBytesOut = 0
	s.rateInBPS = 0
	s.rateOutBPS = 0
	s.mu.Unlock()

	s.logf("session ACTIVE (macOS native USB Tetherator): bridge=%s upstream=%s ttl_scrub=64 mode=%s",
		usbIface, upstreamIface, mode)
	return nil
}

func (s *Supervisor) startSession(ctx context.Context, usbIface, upstreamIface string) error {
	s.setState("attaching")
	s.mu.RLock()
	mode := s.mode
	s.mu.RUnlock()

	if err := s.deps.Net.ConfigureUSBInterface(ctx, usbIface, s.cfg.HostIP, s.cfg.SubnetMask); err != nil {
		return err
	}

	if err := s.deps.PF.Apply(ctx, pf.RuleSpec{
		Anchor:            s.cfg.PFAnchor,
		USBInterface:      usbIface,
		UpstreamInterface: upstreamIface,
		SubnetCIDR:        s.cfg.SubnetCIDR,
		HostIP:            s.cfg.HostIP.String(),
		MinTTL:            s.cfg.MinTTL,
		Mode:              mode,
	}); err != nil {
		return err
	}

	sessCtx, cancel := context.WithCancel(context.Background())

	var dhcpSrv *dhcp.Server
	var dnsSrv *dns.Forwarder
	var proxySrv *proxy.Server

	if !s.deps.DisablePorts {
		wpadURL := ""
		if mode == config.ModeProxy || mode == config.ModeBoth {
			wpadURL = s.cfg.WPADURL()
		}

		dhcpSrv = dhcp.NewServer(dhcp.Options{
			Interface:     usbIface,
			ListenAddr:    "0.0.0.0:67",
			ServerIP:      s.cfg.HostIP,
			ClientIP:      s.cfg.ClientIP,
			SubnetMask:    s.cfg.SubnetMask,
			LeaseDuration: s.cfg.LeaseDuration,
			WPADURL:       wpadURL,
			OnLease: func(l dhcp.Lease) {
				s.logf("DHCP lease granted: %s -> %s (%s)", l.MAC, l.IP, l.Hostname)
			},
		})
		go func() {
			if err := dhcpSrv.Start(sessCtx); err != nil {
				s.logf("dhcp server exited: %v", err)
			}
		}()

		dnsSrv = dns.NewForwarder(dns.Options{
			ListenAddr: fmt.Sprintf("%s:%d", s.cfg.HostIP.String(), s.cfg.DNSListenPort),
			Resolver:   s.deps.DNSResolver,
		})
		go func() {
			if err := dnsSrv.Start(sessCtx); err != nil {
				s.logf("dns forwarder exited: %v", err)
			}
		}()

		if mode == config.ModeProxy || mode == config.ModeBoth {
			proxySrv = proxy.NewServer(proxy.Options{
				ProxyListenAddr: fmt.Sprintf("%s:%d", s.cfg.HostIP.String(), s.cfg.ProxyListenPort),
				WPADListenAddr:  fmt.Sprintf("%s:%d", s.cfg.HostIP.String(), s.cfg.WPADListenPort),
				ProxyHost:       s.cfg.HostIP.String(),
				ProxyPort:       s.cfg.ProxyListenPort,
			})
			go func() {
				if err := proxySrv.Start(sessCtx); err != nil {
					s.logf("proxy server exited: %v", err)
				}
			}()
		}
	}

	now := time.Now()
	s.mu.Lock()
	s.sessionCancel = cancel
	s.dhcpSrv = dhcpSrv
	s.dnsSrv = dnsSrv
	s.proxySrv = proxySrv
	s.nativeTetherActive = false
	s.activeUSB = usbIface
	s.activeUpstream = upstreamIface
	s.state = "active"
	s.lastError = ""
	s.startedAt = &now
	s.hasBaseCounters = false
	s.sessionBytesIn = 0
	s.sessionBytesOut = 0
	s.rateInBPS = 0
	s.rateOutBPS = 0
	s.mu.Unlock()

	s.logf("session ACTIVE: usb=%s (%s -> %s) upstream=%s mode=%s ttl_scrub=%d",
		usbIface, s.cfg.HostIP, s.cfg.ClientIP, upstreamIface, mode, s.cfg.MinTTL)
	return nil
}

func (s *Supervisor) teardownSession(ctx context.Context, nextState string) error {
	s.mu.Lock()
	cancel := s.sessionCancel
	s.sessionCancel = nil
	dhcpSrv := s.dhcpSrv
	dnsSrv := s.dnsSrv
	proxySrv := s.proxySrv
	usbRelay := s.usbRelay
	s.dhcpSrv = nil
	s.dnsSrv = nil
	s.proxySrv = nil
	s.usbRelay = nil
	wasNativeTether := s.nativeTetherActive
	wasPhoneRelay := s.phoneRelayActive
	s.nativeTetherActive = false
	s.phoneRelayActive = false
	usbIf := s.activeUSB
	s.activeUSB = ""
	s.activeUpstream = ""
	s.startedAt = nil
	s.rateInBPS = 0
	s.rateOutBPS = 0
	s.state = nextState
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if dhcpSrv != nil {
		_ = dhcpSrv.Stop()
	}
	if dnsSrv != nil {
		dnsSrv.Stop()
	}
	if proxySrv != nil {
		proxySrv.Stop()
	}
	if usbRelay != nil {
		usbRelay.Stop()
	}

	var pfErr error
	if s.deps.PF.Active() {
		pfErr = s.deps.PF.Teardown(ctx)
	}
	if wasPhoneRelay || s.deps.SysProxy.Active() {
		s.logf("restoring macOS System Proxy settings")
		if err := s.deps.SysProxy.Restore(ctx); err != nil && pfErr == nil {
			pfErr = err
		}
	}
	if wasNativeTether {
		s.logf("disabling macOS native USB Tetherator")
		_ = s.deps.USB.DisableTether(ctx)
	} else if usbIf != "" && usbIf != "usbmuxd" {
		_ = s.deps.Net.ClearUSBInterface(ctx, usbIf, s.cfg.HostIP)
	}
	return pfErr
}

func (s *Supervisor) updateCounters(ctx context.Context, usbIface string, now time.Time) {
	c, err := s.deps.Net.ReadCounters(ctx, usbIface)
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasBaseCounters {
		s.baseCounters = c
		s.prevCounters = c
		s.prevCounterTime = now
		s.hasBaseCounters = true
		return
	}
	if c.BytesIn >= s.baseCounters.BytesIn {
		s.sessionBytesIn = c.BytesIn - s.baseCounters.BytesIn
	}
	if c.BytesOut >= s.baseCounters.BytesOut {
		s.sessionBytesOut = c.BytesOut - s.baseCounters.BytesOut
	}
	dt := now.Sub(s.prevCounterTime).Seconds()
	if dt > 0 {
		if c.BytesIn >= s.prevCounters.BytesIn {
			s.rateInBPS = float64(c.BytesIn-s.prevCounters.BytesIn) / dt
		}
		if c.BytesOut >= s.prevCounters.BytesOut {
			s.rateOutBPS = float64(c.BytesOut-s.prevCounters.BytesOut) / dt
		}
	}
	s.prevCounters = c
	s.prevCounterTime = now
}

// Status returns a thread-safe snapshot for the CLI and Menu Bar UI.
func (s *Supervisor) Status() control.StatusSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()

	hostIP := s.cfg.HostIP.String()
	if s.nativeTetherActive && s.usbStatus.ExistingIPv4 != "" && !s.usbStatus.HotspotConflict {
		hostIP = s.usbStatus.ExistingIPv4
	}

	snap := control.StatusSnapshot{
		State:               s.state,
		Enabled:             s.enabled,
		AutoStart:           s.autoStart,
		Direction:           s.direction,
		PhoneProxyPort:      s.phoneProxyPort,
		LocalRelayAddr:      fmt.Sprintf("127.0.0.1:%d", s.cfg.LocalRelayPort),
		PhoneProxyReachable: s.phoneProxyReachable,
		SysProxyActive:      s.deps.SysProxy.Active(),
		Mode:                s.mode,
		HostIP:              hostIP,
		ClientIP:            s.cfg.ClientIP.String(),
		USB:                 s.usbStatus,
		Upstream:            s.upstream,
		PFActive:            s.deps.PF.Active(),
		SessionBytesIn:      s.sessionBytesIn,
		SessionBytesOut:     s.sessionBytesOut,
		RateInBPS:           s.rateInBPS,
		RateOutBPS:          s.rateOutBPS,
		LastError:           s.lastError,
		UpdatedAt:           time.Now(),
	}
	if s.startedAt != nil {
		t := *s.startedAt
		snap.StartedAt = &t
	}
	if s.mode == config.ModeProxy || s.mode == config.ModeBoth {
		snap.ProxyAddr = fmt.Sprintf("%s:%d", hostIP, s.cfg.ProxyListenPort)
		snap.WPADURL = fmt.Sprintf("http://%s:%d/wpad.dat", hostIP, s.cfg.WPADListenPort)
	}
	if s.dhcpSrv != nil {
		if l, ok := s.dhcpSrv.Lease(); ok {
			snap.Lease = &l
		}
	}
	if s.dnsSrv != nil {
		snap.DNSUpstreams = s.dnsSrv.Upstreams()
		snap.DNSQueries, snap.DNSCacheHits = s.dnsSrv.Stats()
	}
	if s.proxySrv != nil {
		snap.ProxyStats = s.proxySrv.Stats()
	}
	return snap
}

// Doctor runs live diagnostics to help troubleshoot airline Wi-Fi or iPhone USB issues.
func (s *Supervisor) Doctor(ctx context.Context) control.DoctorReport {
	var checks []control.DoctorCheck

	usbSt, err := s.deps.USB.Detect(ctx)
	switch {
	case err != nil:
		checks = append(checks, control.DoctorCheck{
			Name: "iPhone USB Link", Status: "fail", Detail: err.Error(),
			Hint: "Run skybridged on macOS with a data-capable USB cable.",
		})
	case !usbSt.USBConnected:
		checks = append(checks, control.DoctorCheck{
			Name: "iPhone USB Link", Status: "warn", Detail: "No iPhone detected over USB",
			Hint: "Plug in your iPhone with a data cable, unlock it, and tap 'Trust This Computer'.",
		})
	case usbSt.HotspotConflict:
		checks = append(checks, control.DoctorCheck{
			Name: "iPhone USB Link", Status: "fail", Detail: fmt.Sprintf("Personal Hotspot active on %s (%s)", usbSt.InterfaceName, usbSt.ExistingIPv4),
			Hint: "On your iPhone go to Settings -> Personal Hotspot and turn OFF 'Allow Others to Join'.",
		})
	case usbSt.NeedsCDCActivation:
		detail := "iPhone connected over USB (ready for macOS Tetherator)"
		if usbSt.DeviceCount > 1 {
			detail = fmt.Sprintf("%d iOS devices connected over USB (ready for macOS Tetherator)", usbSt.DeviceCount)
		}
		checks = append(checks, control.DoctorCheck{
			Name: "iPhone USB Link", Status: "ok", Detail: detail,
			Hint: "Toggle Share Flight Wi-Fi ON to activate USB Ethernet automatically.",
		})
	default:
		detail := fmt.Sprintf("%s (%s)", usbSt.InterfaceName, usbSt.HardwarePort)
		if usbSt.DeviceCount > 1 {
			detail = fmt.Sprintf("%d iOS devices on %s", usbSt.DeviceCount, usbSt.InterfaceName)
		}
		checks = append(checks, control.DoctorCheck{
			Name: "iPhone USB Link", Status: "ok", Detail: detail,
		})
	}

	s.mu.RLock()
	dir := s.direction
	phonePort := s.phoneProxyPort
	s.mu.RUnlock()

	if dir == config.DirectionPhoneToMac {
		if devs, err := s.deps.USBMux.ListUSBDevices(ctx); err != nil {
			checks = append(checks, control.DoctorCheck{
				Name: "Apple usbmuxd USB", Status: "fail", Detail: err.Error(),
				Hint: "Verify your iPhone is plugged in via USB and trusted.",
			})
		} else if len(devs) == 0 {
			checks = append(checks, control.DoctorCheck{
				Name: "Apple usbmuxd USB", Status: "warn", Detail: "No USB iPhone visible to usbmuxd",
				Hint: "Plug in your iPhone with a data cable and tap Trust This Computer.",
			})
		} else {
			checks = append(checks, control.DoctorCheck{
				Name: "Apple usbmuxd USB", Status: "ok", Detail: fmt.Sprintf("%d USB device(s) ready (serial %s)", len(devs), devs[0].SerialNumber),
			})
			if _, pErr := s.deps.USBMux.ProbePort(ctx, uint16(phonePort)); pErr != nil {
				checks = append(checks, control.DoctorCheck{
					Name: "iPhone Relay App", Status: "warn", Detail: fmt.Sprintf("Port %d not listening on iPhone", phonePort),
					Hint: "Open SkyBridge Relay (or your iOS proxy app) on your iPhone and start it.",
				})
			} else {
				checks = append(checks, control.DoctorCheck{
					Name: "iPhone Relay App", Status: "ok", Detail: fmt.Sprintf("Listening on iPhone port %d over USB", phonePort),
				})
			}
		}

		sysState := "inactive"
		if s.deps.SysProxy.Active() {
			sysState = fmt.Sprintf("active (127.0.0.1:%d)", s.cfg.LocalRelayPort)
		}
		checks = append(checks, control.DoctorCheck{
			Name: "macOS System Proxy", Status: "ok", Detail: sysState,
		})
		return control.DoctorReport{CheckedAt: time.Now(), Checks: checks}
	}

	upSt, err := s.deps.Net.DetectUpstream(ctx, s.cfg.UpstreamInterface, usbSt.InterfaceName)
	if err != nil {
		checks = append(checks, control.DoctorCheck{
			Name: "Upstream Wi-Fi", Status: "fail", Detail: err.Error(),
			Hint: "Connect your MacBook to the airline Wi-Fi network.",
		})
	} else {
		checks = append(checks, control.DoctorCheck{
			Name: "Upstream Wi-Fi", Status: "ok", Detail: fmt.Sprintf("%s (IP %s, gw %s)", upSt.Interface, upSt.IPv4, upSt.Gateway),
		})
		online, captive, msg := s.deps.Net.ProbeInternet(ctx, s.cfg.CaptiveProbeURL)
		switch {
		case online:
			checks = append(checks, control.DoctorCheck{Name: "Internet / Captive Portal", Status: "ok", Detail: "Online (no captive portal block)"})
		case captive:
			checks = append(checks, control.DoctorCheck{
				Name: "Internet / Captive Portal", Status: "warn", Detail: msg,
				Hint: "Complete the airline Wi-Fi sign-in/purchase page in your MacBook browser first.",
			})
		default:
			checks = append(checks, control.DoctorCheck{
				Name: "Internet / Captive Portal", Status: "fail", Detail: msg,
				Hint: "Verify your MacBook has working internet access.",
			})
		}
	}

	if upstreams, err := s.deps.DNSResolver.Upstreams(ctx); err == nil && len(upstreams) > 0 {
		checks = append(checks, control.DoctorCheck{
			Name: "Upstream DNS", Status: "ok", Detail: fmt.Sprintf("%v", upstreams),
		})
	} else {
		checks = append(checks, control.DoctorCheck{
			Name: "Upstream DNS", Status: "warn", Detail: "No system IPv4 DNS resolvers detected; fallback DNS will be used",
			Hint: "Airline Wi-Fi often requires DHCP-assigned DNS; reconnect Wi-Fi if lookups fail.",
		})
	}

	pfStatus := "inactive"
	pfCheckStatus := "ok"
	pfHint := ""
	if s.deps.PF.Active() {
		if liveRules, err := s.deps.PF.InspectRules(ctx); err == nil && liveRules != "" {
			pfStatus = fmt.Sprintf("active (%s: %s)", s.cfg.PFAnchor, liveRules)
		} else if err == nil {
			pfStatus = fmt.Sprintf("active (%s) — no filter/scrub rules visible", s.cfg.PFAnchor)
			pfCheckStatus = "warn"
			pfHint = "Toggle sharing off and back on to reload the pf TTL=64 scrub rule."
		} else {
			pfStatus = fmt.Sprintf("active (anchor %s)", s.cfg.PFAnchor)
		}
	}
	checks = append(checks, control.DoctorCheck{
		Name:   "macOS pf NAT/TTL Anchor",
		Status: pfCheckStatus,
		Detail: pfStatus,
		Hint:   pfHint,
	})

	return control.DoctorReport{CheckedAt: time.Now(), Checks: checks}
}

// Logs returns a copy of the recent in-memory daemon log ring buffer.
func (s *Supervisor) Logs() []string {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	out := make([]string, len(s.logs))
	copy(out, s.logs)
	return out
}

func (s *Supervisor) currentState() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state
}

func (s *Supervisor) setState(st string) {
	s.mu.Lock()
	s.state = st
	s.mu.Unlock()
}

func (s *Supervisor) setError(msg string) {
	s.mu.Lock()
	s.lastError = msg
	s.mu.Unlock()
}

func (s *Supervisor) logf(format string, args ...any) {
	line := fmt.Sprintf("%s %s", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	s.logMu.Lock()
	if len(s.logs) >= 200 {
		s.logs = s.logs[1:]
	}
	s.logs = append(s.logs, line)
	s.logMu.Unlock()
}

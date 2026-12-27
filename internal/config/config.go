package config

import (
	"fmt"
	"net/netip"
	"time"
)

// Direction controls which device provides internet over the USB cable.
type Direction string

const (
	// DirectionMacToPhone shares MacBook Wi-Fi -> iPhone(s) over USB (default, zero iOS apps).
	DirectionMacToPhone Direction = "mac_to_phone"
	// DirectionPhoneToMac shares iPhone Wi-Fi -> MacBook over USB via /var/run/usbmuxd + iOS relay app.
	DirectionPhoneToMac Direction = "phone_to_mac"
)

// Valid returns true if d is a supported sharing direction.
func (d Direction) Valid() bool {
	return d == DirectionMacToPhone || d == DirectionPhoneToMac
}

// Mode controls how iPhone traffic is routed through the MacBook.
type Mode string

const (
	// ModeNAT routes all L3 IPv4 traffic via macOS pf NAT with TTL normalization.
	ModeNAT Mode = "nat"
	// ModeProxy routes HTTP/HTTPS/SOCKS5 traffic via the local userspace proxy (100% Mac TCP stack).
	ModeProxy Mode = "proxy"
	// ModeBoth enables both full L3 NAT (for iMessage/QUIC/UDP) and the local HTTP/SOCKS5/WPAD proxy.
	ModeBoth Mode = "both"
)

// Valid returns true if m is a supported sharing mode.
func (m Mode) Valid() bool {
	return m == ModeNAT || m == ModeProxy || m == ModeBoth
}

// Config holds runtime settings for skybridged.
type Config struct {
	SubnetCIDR        string
	HostIP            netip.Addr
	ClientIP          netip.Addr
	SubnetMask        netip.Addr
	LeaseDuration     time.Duration
	DNSListenPort     int
	ProxyListenPort   int
	WPADListenPort    int
	PFAnchor          string
	MinTTL            int
	Direction         Direction
	PhoneProxyPort    int
	LocalRelayPort    int
	Mode              Mode
	AutoStart         bool
	SocketPath        string
	PollInterval      time.Duration
	HealthInterval    time.Duration
	CaptiveProbeURL   string
	UpstreamInterface string // Optional override (empty = auto-detect default route)
	USBInterface      string // Optional override (empty = auto-detect iPhone USB / CDC-NCM)
}

// Default returns sensible defaults tailored for macOS -> iPhone in-flight USB sharing.
func Default() Config {
	return Config{
		SubnetCIDR:      "10.188.0.0/24",
		HostIP:          netip.MustParseAddr("10.188.0.1"),
		ClientIP:        netip.MustParseAddr("10.188.0.2"),
		SubnetMask:      netip.MustParseAddr("255.255.255.0"),
		LeaseDuration:   time.Hour,
		DNSListenPort:   53,
		ProxyListenPort: 8888,
		WPADListenPort:  8080,
		PFAnchor:        "com.apple/skybridge",
		MinTTL:          65, // Incremented on USB ingress so packets exit en0 with TTL=64
		Direction:       DirectionMacToPhone,
		PhoneProxyPort:  8888,
		LocalRelayPort:  10888,
		Mode:            ModeNAT,
		AutoStart:       false, // Safe default: opt-in toggle so home charging doesn't trigger sharing
		SocketPath:      "/var/run/skybridge.sock",
		PollInterval:    2 * time.Second,
		HealthInterval:  10 * time.Second,
		CaptiveProbeURL: "http://captive.apple.com/hotspot-detect.html",
	}
}

// Validate checks that configuration values are coherent and safe.
func (c Config) Validate() error {
	if c.Direction != "" && !c.Direction.Valid() {
		return fmt.Errorf("invalid direction %q (expected mac_to_phone or phone_to_mac)", c.Direction)
	}
	if !c.Mode.Valid() {
		return fmt.Errorf("invalid mode %q (expected nat, proxy, or both)", c.Mode)
	}
	if !c.HostIP.Is4() || !c.ClientIP.Is4() || !c.SubnetMask.Is4() {
		return fmt.Errorf("host, client, and subnet mask must be valid IPv4 addresses")
	}
	if c.HostIP == c.ClientIP {
		return fmt.Errorf("host IP and client IP must differ")
	}
	if _, err := netip.ParsePrefix(c.SubnetCIDR); err != nil {
		return fmt.Errorf("invalid subnet CIDR %q: %w", c.SubnetCIDR, err)
	}
	if c.DNSListenPort <= 0 || c.DNSListenPort > 65535 {
		return fmt.Errorf("invalid DNS port %d", c.DNSListenPort)
	}
	if c.ProxyListenPort <= 0 || c.ProxyListenPort > 65535 {
		return fmt.Errorf("invalid proxy port %d", c.ProxyListenPort)
	}
	if c.WPADListenPort <= 0 || c.WPADListenPort > 65535 {
		return fmt.Errorf("invalid WPAD port %d", c.WPADListenPort)
	}
	if c.MinTTL < 1 || c.MinTTL > 255 {
		return fmt.Errorf("invalid min-ttl %d", c.MinTTL)
	}
	if c.SocketPath == "" {
		return fmt.Errorf("socket path must not be empty")
	}
	return nil
}

// WPADURL returns the HTTP URL for the proxy auto-config file.
func (c Config) WPADURL() string {
	return fmt.Sprintf("http://%s:%d/wpad.dat", c.HostIP.String(), c.WPADListenPort)
}

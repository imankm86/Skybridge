package netif

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Runner executes OS networking commands.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// ExecRunner executes real system commands.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// UpstreamState describes the MacBook's active internet interface.
type UpstreamState struct {
	Interface     string `json:"interface"`
	IPv4          string `json:"ipv4,omitempty"`
	Gateway       string `json:"gateway,omitempty"`
	Online        bool   `json:"online"`
	CaptivePortal bool   `json:"captive_portal"`
	ProbeMessage  string `json:"probe_message,omitempty"`
}

// Counters holds interface RX/TX byte totals.
type Counters struct {
	BytesIn  uint64 `json:"bytes_in"`
	BytesOut uint64 `json:"bytes_out"`
}

// Manager manages macOS network interfaces, default route detection, and reachability probes.
type Manager struct {
	Runner     Runner
	HTTPClient *http.Client
}

// NewManager creates a Manager with default command runner and short-timeout HTTP client.
func NewManager() *Manager {
	return &Manager{
		Runner: ExecRunner{},
		HTTPClient: &http.Client{
			Timeout: 4 * time.Second,
			// Do not follow captive-portal redirects automatically so we can detect them.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// DetectUpstream returns the default-route interface and its IP/gateway, skipping excludeIface if needed.
func (m *Manager) DetectUpstream(ctx context.Context, overrideIface, excludeIface string) (UpstreamState, error) {
	var st UpstreamState

	if overrideIface != "" {
		st.Interface = overrideIface
	} else {
		out, err := m.Runner.Run(ctx, "route", "-n", "get", "default")
		if err != nil {
			return st, fmt.Errorf("route -n get default: %w", err)
		}
		iface, gw := ParseDefaultRoute(out)
		if iface == "" {
			return st, fmt.Errorf("no default route interface found")
		}
		if iface == excludeIface {
			return st, fmt.Errorf("default route points to USB interface %s (check Personal Hotspot)", iface)
		}
		st.Interface = iface
		st.Gateway = gw
	}

	if ipOut, err := m.Runner.Run(ctx, "ipconfig", "getifaddr", st.Interface); err == nil {
		st.IPv4 = strings.TrimSpace(ipOut)
	}
	return st, nil
}

// ConfigureUSBInterface brings up the CDC-NCM interface with the host IPv4 address.
func (m *Manager) ConfigureUSBInterface(ctx context.Context, iface string, hostIP, mask netip.Addr) error {
	if iface == "" {
		return fmt.Errorf("USB interface name is empty")
	}
	out, err := m.Runner.Run(ctx, "ifconfig", iface, "inet", hostIP.String(), "netmask", mask.String(), "up")
	if err != nil {
		return fmt.Errorf("ifconfig %s failed: %w (%s)", iface, err, strings.TrimSpace(out))
	}
	return nil
}

// ClearUSBInterface removes our temporary host IPv4 alias cleanly on teardown.
func (m *Manager) ClearUSBInterface(ctx context.Context, iface string, hostIP netip.Addr) error {
	if iface == "" {
		return nil
	}
	_, err := m.Runner.Run(ctx, "ifconfig", iface, "inet", hostIP.String(), "-alias")
	return err
}

// ReadCounters reads RX/TX byte totals for iface via `netstat -ibn -I <iface>`.
func (m *Manager) ReadCounters(ctx context.Context, iface string) (Counters, error) {
	if iface == "" {
		return Counters{}, fmt.Errorf("empty interface name")
	}
	out, err := m.Runner.Run(ctx, "netstat", "-ibn", "-I", iface)
	if err != nil {
		return Counters{}, err
	}
	return ParseNetstatCounters(out, iface)
}

// ProbeInternet tests upstream connectivity and detects airline captive portals.
func (m *Manager) ProbeInternet(ctx context.Context, probeURL string) (online bool, captive bool, msg string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return false, false, err.Error()
	}
	req.Header.Set("User-Agent", "CaptiveNetworkSupport-448.100.1 wispr")

	resp, err := m.HTTPClient.Do(req)
	if err != nil {
		return false, false, fmt.Sprintf("offline: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return false, true, fmt.Sprintf("captive portal redirect (%d -> %s)", resp.StatusCode, resp.Header.Get("Location"))
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusOK && strings.Contains(string(body), "Success") {
		return true, false, "online"
	}
	return false, true, fmt.Sprintf("captive portal detected (HTTP %d)", resp.StatusCode)
}

// ParseDefaultRoute extracts interface and gateway from macOS `route -n get default`.
func ParseDefaultRoute(output string) (iface, gateway string) {
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "interface:") {
			iface = strings.TrimSpace(strings.TrimPrefix(line, "interface:"))
		} else if strings.HasPrefix(line, "gateway:") {
			gateway = strings.TrimSpace(strings.TrimPrefix(line, "gateway:"))
		}
	}
	return iface, gateway
}

// ParseNetstatCounters parses macOS `netstat -ibn -I <iface>` link-layer row counters.
// Columns on macOS: Name Mtu Network Address Ipkts Ierrs Ibytes Opkts Oerrs Obytes Coll
func ParseNetstatCounters(output, iface string) (Counters, error) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		if fields[0] != iface {
			continue
		}
		// Match the <Link#N> row which holds total interface bytes.
		if !strings.HasPrefix(fields[2], "<Link#") {
			continue
		}
		ibytes, err1 := strconv.ParseUint(fields[6], 10, 64)
		obytes, err2 := strconv.ParseUint(fields[9], 10, 64)
		if err1 == nil && err2 == nil {
			return Counters{BytesIn: ibytes, BytesOut: obytes}, nil
		}
	}
	return Counters{}, fmt.Errorf("no link counters found for %s", iface)
}

package sysproxy

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"sync"
)

// Runner executes macOS networksetup and scutil commands (injectable for unit tests).
type Runner interface {
	Run(ctx context.Context, stdin string, name string, args ...string) (string, error)
}

// ExecRunner invokes real OS commands.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = bytes.NewBufferString(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ProxyEntry captures the pre-existing state of one macOS networksetup proxy type.
type ProxyEntry struct {
	Enabled bool
	Server  string
	Port    int
}

// ServiceSnapshot holds the original HTTP, HTTPS, and SOCKS proxy settings for one macOS service.
type ServiceSnapshot struct {
	Service string
	Web     ProxyEntry
	Secure  ProxyEntry
	SOCKS   ProxyEntry
}

// Manager safely applies and restores macOS System HTTP/HTTPS/SOCKS Proxy settings.
type Manager struct {
	mu            sync.Mutex
	Runner        Runner
	active        bool
	appliedHost   string
	appliedPort   int
	snapshots     []ServiceSnapshot
	scutilApplied bool
}

// NewManager creates a Manager using real macOS networksetup/scutil binaries.
func NewManager() *Manager {
	return &Manager{Runner: ExecRunner{}}
}

// Apply snapshots existing macOS proxy settings, then routes HTTP/HTTPS/SOCKS through host:port.
func (m *Manager) Apply(ctx context.Context, host string, port int) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if host == "" || port <= 0 {
		return fmt.Errorf("invalid proxy address %s:%d", host, port)
	}
	if m.active && m.appliedHost == host && m.appliedPort == port {
		return nil
	}

	services := m.detectTargetServices(ctx)
	if len(services) == 0 {
		services = []string{"Wi-Fi"}
	}

	// Only snapshot once per active cycle so repeated Apply calls never overwrite the user's original state.
	if len(m.snapshots) == 0 {
		for _, svc := range services {
			snap := ServiceSnapshot{Service: svc}
			if out, err := m.Runner.Run(ctx, "", "networksetup", "-getwebproxy", svc); err == nil {
				snap.Web = ParseNetworksetupProxy(out)
			}
			if out, err := m.Runner.Run(ctx, "", "networksetup", "-getsecurewebproxy", svc); err == nil {
				snap.Secure = ParseNetworksetupProxy(out)
			}
			if out, err := m.Runner.Run(ctx, "", "networksetup", "-getsocksfirewallproxy", svc); err == nil {
				snap.SOCKS = ParseNetworksetupProxy(out)
			}
			m.snapshots = append(m.snapshots, snap)
		}
	}

	portStr := strconv.Itoa(port)
	var errs []string
	for _, svc := range services {
		for _, args := range [][]string{
			{"-setwebproxy", svc, host, portStr},
			{"-setwebproxystate", svc, "on"},
			{"-setsecurewebproxy", svc, host, portStr},
			{"-setsecurewebproxystate", svc, "on"},
			{"-setsocksfirewallproxy", svc, host, portStr},
			{"-setsocksfirewallproxystate", svc, "on"},
		} {
			if out, err := m.Runner.Run(ctx, "", "networksetup", args...); err != nil {
				errs = append(errs, fmt.Sprintf("networksetup %s: %v (%s)", strings.Join(args, " "), err, strings.TrimSpace(out)))
			}
		}
	}

	// If macOS Wi-Fi is completely OFF/disconnected (e.g. in-flight), networksetup alone may not populate
	// State:/Network/Global/Proxies. Check scutil --proxy and apply a dynamic global fallback if needed.
	if scOut, err := m.Runner.Run(ctx, "", "scutil", "--proxy"); err == nil {
		if !strings.Contains(scOut, "HTTPEnable : 1") || !strings.Contains(scOut, host) {
			script := fmt.Sprintf(
				"d.init\n"+
					"d.add HTTPEnable # 1\n"+
					"d.add HTTPProxy %s\n"+
					"d.add HTTPPort # %d\n"+
					"d.add HTTPSEnable # 1\n"+
					"d.add HTTPSProxy %s\n"+
					"d.add HTTPSPort # %d\n"+
					"d.add SOCKSEnable # 1\n"+
					"d.add SOCKSProxy %s\n"+
					"d.add SOCKSPort # %d\n"+
					"d.add ExceptionsList * *.local 169.254/16 localhost 127.0.0.1\n"+
					"set State:/Network/Global/Proxies\n",
				host, port, host, port, host, port,
			)
			if _, err := m.Runner.Run(ctx, script, "scutil"); err == nil {
				m.scutilApplied = true
			}
		}
	}

	if len(errs) > 0 && !m.scutilApplied {
		return fmt.Errorf("apply macOS system proxy: %s", strings.Join(errs, "; "))
	}

	m.active = true
	m.appliedHost = host
	m.appliedPort = port
	return nil
}

// Restore rolls back macOS System Proxy settings to the exact pre-session snapshot.
func (m *Manager) Restore(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var errs []string
	for _, snap := range m.snapshots {
		m.restoreEntry(ctx, snap.Service, "-setwebproxy", "-setwebproxystate", snap.Web, &errs)
		m.restoreEntry(ctx, snap.Service, "-setsecurewebproxy", "-setsecurewebproxystate", snap.Secure, &errs)
		m.restoreEntry(ctx, snap.Service, "-setsocksfirewallproxy", "-setsocksfirewallproxystate", snap.SOCKS, &errs)
	}

	if m.scutilApplied {
		script := "d.init\nd.add ExceptionsList * *.local 169.254/16\nd.add FTPPassive # 1\nset State:/Network/Global/Proxies\n"
		if out, err := m.Runner.Run(ctx, script, "scutil"); err != nil {
			errs = append(errs, fmt.Sprintf("scutil restore: %v (%s)", err, strings.TrimSpace(out)))
		}
		m.scutilApplied = false
	}

	m.snapshots = nil
	m.active = false
	m.appliedHost = ""
	m.appliedPort = 0

	if len(errs) > 0 {
		return fmt.Errorf("restore macOS system proxy: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Active reports whether SkyBridge is currently managing the macOS System Proxy.
func (m *Manager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *Manager) restoreEntry(ctx context.Context, svc, setFlag, stateFlag string, prev ProxyEntry, errs *[]string) {
	if prev.Enabled && prev.Server != "" && prev.Port > 0 {
		if out, err := m.Runner.Run(ctx, "", "networksetup", setFlag, svc, prev.Server, strconv.Itoa(prev.Port)); err != nil {
			*errs = append(*errs, fmt.Sprintf("restore %s %s: %v (%s)", setFlag, svc, err, strings.TrimSpace(out)))
		}
		if out, err := m.Runner.Run(ctx, "", "networksetup", stateFlag, svc, "on"); err != nil {
			*errs = append(*errs, fmt.Sprintf("restore %s %s on: %v (%s)", stateFlag, svc, err, strings.TrimSpace(out)))
		}
		return
	}
	if out, err := m.Runner.Run(ctx, "", "networksetup", stateFlag, svc, "off"); err != nil {
		*errs = append(*errs, fmt.Sprintf("restore %s %s off: %v (%s)", stateFlag, svc, err, strings.TrimSpace(out)))
	}
}

func (m *Manager) detectTargetServices(ctx context.Context) []string {
	out, err := m.Runner.Run(ctx, "", "networksetup", "-listallnetworkservices")
	if err != nil {
		return []string{"Wi-Fi"}
	}
	var found []string
	hasWiFi := false
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "An asterisk") || strings.HasPrefix(line, "*") {
			continue
		}
		if line == "Wi-Fi" {
			hasWiFi = true
			found = append(found, line)
		} else if strings.Contains(line, "Ethernet") || strings.Contains(line, "USB 10/100") || strings.Contains(line, "iPhone USB") {
			found = append(found, line)
		}
	}
	if !hasWiFi && len(found) == 0 {
		return []string{"Wi-Fi"}
	}
	return found
}

// ParseNetworksetupProxy parses the output of `networksetup -getwebproxy / -getsecurewebproxy / -getsocksfirewallproxy`.
func ParseNetworksetupProxy(output string) ProxyEntry {
	var e ProxyEntry
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(parts[0]))
		v := strings.TrimSpace(parts[1])
		switch k {
		case "enabled":
			e.Enabled = strings.EqualFold(v, "yes")
		case "server":
			e.Server = v
		case "port":
			e.Port, _ = strconv.Atoi(v)
		}
	}
	return e
}

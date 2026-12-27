package pf

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"

	"skybridge/internal/config"
)

// Runner executes pfctl and sysctl commands (injectable for tests).
type Runner interface {
	Run(ctx context.Context, stdin string, name string, args ...string) (string, error)
}

// ExecRunner invokes real macOS pfctl / sysctl binaries.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, stdin string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = bytes.NewBufferString(stdin)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// RuleSpec describes the parameters for SkyBridge's isolated pf anchor.
type RuleSpec struct {
	Anchor            string
	USBInterface      string
	UpstreamInterface string
	SubnetCIDR        string
	HostIP            string
	MinTTL            int
	Mode              config.Mode
	TetheredScrubOnly bool // When Apple's native AssetCacheTetheratorService owns NAT, only apply egress TTL=64 scrub.
}

// RenderRules builds a clean, self-contained macOS pf anchor ruleset.
func RenderRules(spec RuleSpec) (string, error) {
	var b strings.Builder
	b.WriteString("# Managed by skybridged — do not edit manually\n")

	if spec.TetheredScrubOnly {
		if spec.UpstreamInterface == "" {
			return "", fmt.Errorf("upstream interface is required for TTL scrub")
		}
		ttl := spec.MinTTL
		if ttl <= 0 || ttl == 65 {
			ttl = 64
		}
		fmt.Fprintf(&b, "scrub out on %s all min-ttl %d\n", spec.UpstreamInterface, ttl)
		return b.String(), nil
	}

	if spec.USBInterface == "" {
		return "", fmt.Errorf("USB interface is required")
	}
	if spec.SubnetCIDR == "" {
		return "", fmt.Errorf("subnet CIDR is required")
	}

	if spec.Mode == config.ModeNAT || spec.Mode == config.ModeBoth {
		if spec.UpstreamInterface == "" {
			return "", fmt.Errorf("upstream interface is required for NAT mode")
		}
		if spec.MinTTL > 0 {
			// Enforce min-ttl on USB ingress so after IP forwarding decrements TTL by 1,
			// packets leave the MacBook Wi-Fi interface with TTL=64 (matching macOS default).
			fmt.Fprintf(&b, "scrub in on %s all min-ttl %d\n", spec.USBInterface, spec.MinTTL)
		}
		fmt.Fprintf(&b, "nat on %s inet from %s to any -> (%s)\n",
			spec.UpstreamInterface, spec.SubnetCIDR, spec.UpstreamInterface)
		fmt.Fprintf(&b, "pass quick on %s inet all keep state\n", spec.USBInterface)
	} else {
		// Proxy-only mode: only allow traffic between the iPhone and the MacBook's local USB IP
		// (DHCP, DNS, HTTP/SOCKS5 proxy, WPAD) — no raw L3 forwarding out en0.
		if spec.HostIP == "" {
			return "", fmt.Errorf("host IP is required for proxy-only mode")
		}
		fmt.Fprintf(&b, "pass in quick on %s inet proto udp from any port 68 to any port 67\n", spec.USBInterface)
		fmt.Fprintf(&b, "pass quick on %s inet from %s to %s keep state\n", spec.USBInterface, spec.SubnetCIDR, spec.HostIP)
		fmt.Fprintf(&b, "block drop in quick on %s inet from %s to any\n", spec.USBInterface, spec.SubnetCIDR)
	}

	return b.String(), nil
}

// Manager handles idempotent installation and clean teardown of the macOS pf anchor and ip.forwarding.
type Manager struct {
	mu             sync.Mutex
	Runner         Runner
	anchor         string
	pfToken        string
	prevForwarding string
	active         bool
	lastRules      string
}

// NewManager constructs a pf Manager for the given anchor name (e.g. "com.apple/skybridge").
func NewManager(anchor string) *Manager {
	return &Manager{
		Runner: ExecRunner{},
		anchor: anchor,
	}
}

// Apply enables pf (holding a reference token), loads the anchor rules, and toggles ip.forwarding.
func (m *Manager) Apply(ctx context.Context, spec RuleSpec) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if spec.Anchor == "" {
		spec.Anchor = m.anchor
	}
	rules, err := RenderRules(spec)
	if err != nil {
		return err
	}

	needForwarding := !spec.TetheredScrubOnly && (spec.Mode == config.ModeNAT || spec.Mode == config.ModeBoth)
	if needForwarding {
		if m.prevForwarding == "" {
			if prev, err := m.Runner.Run(ctx, "", "sysctl", "-n", "net.inet.ip.forwarding"); err == nil {
				m.prevForwarding = strings.TrimSpace(prev)
			}
		}
		if out, err := m.Runner.Run(ctx, "", "sysctl", "-w", "net.inet.ip.forwarding=1"); err != nil {
			return fmt.Errorf("enable ip forwarding: %w (%s)", err, strings.TrimSpace(out))
		}
	} else if m.prevForwarding != "" {
		_, _ = m.Runner.Run(ctx, "", "sysctl", "-w", "net.inet.ip.forwarding="+m.prevForwarding)
		m.prevForwarding = ""
	}

	if m.pfToken == "" {
		out, err := m.Runner.Run(ctx, "", "pfctl", "-E")
		if err != nil {
			return fmt.Errorf("pfctl -E failed: %w (%s)", err, strings.TrimSpace(out))
		}
		m.pfToken = ParsePFToken(out)
	}

	if out, err := m.Runner.Run(ctx, rules, "pfctl", "-a", spec.Anchor, "-f", "-"); err != nil {
		return fmt.Errorf("pfctl load anchor %s failed: %w (%s)", spec.Anchor, err, strings.TrimSpace(out))
	}

	m.anchor = spec.Anchor
	m.lastRules = rules
	m.active = true
	return nil
}

// Teardown flushes the anchor, releases our pf reference token, and restores ip.forwarding.
func (m *Manager) Teardown(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	var errs []string

	if m.active && m.anchor != "" {
		if out, err := m.Runner.Run(ctx, "", "pfctl", "-a", m.anchor, "-F", "all"); err != nil {
			errs = append(errs, fmt.Sprintf("flush anchor: %v (%s)", err, strings.TrimSpace(out)))
		}
	}
	if m.pfToken != "" {
		if out, err := m.Runner.Run(ctx, "", "pfctl", "-X", m.pfToken); err != nil {
			errs = append(errs, fmt.Sprintf("release pf token: %v (%s)", err, strings.TrimSpace(out)))
		}
		m.pfToken = ""
	}
	if m.prevForwarding != "" {
		if out, err := m.Runner.Run(ctx, "", "sysctl", "-w", "net.inet.ip.forwarding="+m.prevForwarding); err != nil {
			errs = append(errs, fmt.Sprintf("restore ip.forwarding: %v (%s)", err, strings.TrimSpace(out)))
		}
		m.prevForwarding = ""
	}

	m.active = false
	m.lastRules = ""
	if len(errs) > 0 {
		return fmt.Errorf("pf teardown errors: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Active reports whether SkyBridge pf rules are currently installed.
func (m *Manager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

// LastRules returns the currently installed ruleset text.
func (m *Manager) LastRules() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastRules
}

// InspectRules queries the live kernel rules currently loaded in the anchor via `pfctl -a <anchor> -sr`.
func (m *Manager) InspectRules(ctx context.Context) (string, error) {
	m.mu.Lock()
	anchor := m.anchor
	runner := m.Runner
	m.mu.Unlock()
	if anchor == "" {
		return "", nil
	}
	out, err := runner.Run(ctx, "", "pfctl", "-a", anchor, "-sr")
	if err != nil {
		return "", err
	}
	var lines []string
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "No ALTQ") || strings.HasPrefix(line, "ALTQ") || strings.HasPrefix(line, "TRANSLATION") {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "; "), nil
}

// ParsePFToken extracts the reference token number from macOS `pfctl -E` output.
func ParsePFToken(output string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "Token") {
			parts := strings.SplitN(line, ":", 2)
			if len(parts) == 2 {
				return strings.TrimSpace(parts[1])
			}
		}
	}
	return ""
}

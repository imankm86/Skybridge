package usb

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
)

// Runner executes system commands (injectable for testing).
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// ExecRunner runs real OS commands via os/exec.
type ExecRunner struct{}

// Run executes the command and returns combined stdout/stderr text.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TetherState represents the status reported by macOS `AssetCacheTetheratorUtil`.
type TetherState struct {
	Active           bool     `json:"active"`
	PrimaryInterface string   `json:"primary_interface,omitempty"`
	Devices          []string `json:"devices,omitempty"`
}

// DeviceStatus summarizes the iPhone USB connection state on macOS.
type DeviceStatus struct {
	USBConnected       bool        `json:"usb_connected"`
	InterfaceName      string      `json:"interface_name,omitempty"`
	HardwarePort       string      `json:"hardware_port,omitempty"`
	MACAddress         string      `json:"mac_address,omitempty"`
	ExistingIPv4       string      `json:"existing_ipv4,omitempty"`
	HotspotConflict    bool        `json:"hotspot_conflict"`
	NeedsCDCActivation bool        `json:"needs_cdc_activation"`
	Tether             TetherState `json:"tether"`
}

// Detector inspects macOS hardware ports, IOUSB tree, and AssetCacheTetheratorUtil for an attached iPhone.
type Detector struct {
	Runner        Runner
	OverrideIface string
}

// NewDetector returns a Detector using ExecRunner.
func NewDetector(overrideIface string) *Detector {
	return &Detector{
		Runner:        ExecRunner{},
		OverrideIface: overrideIface,
	}
}

// Detect returns the current iPhone USB and native Tetherator status.
func (d *Detector) Detect(ctx context.Context) (DeviceStatus, error) {
	var st DeviceStatus

	if d.OverrideIface != "" {
		st.USBConnected = true
		st.InterfaceName = d.OverrideIface
		st.HardwarePort = "override"
		d.inspectInterfaceIP(ctx, &st)
		return st, nil
	}

	if tetherOut, err := d.Runner.Run(ctx, "AssetCacheTetheratorUtil", "-j", "status"); err == nil {
		st.Tether = ParseTetherStatus(tetherOut)
	}

	hwOut, err := d.Runner.Run(ctx, "networksetup", "-listallhardwareports")
	if err == nil {
		if iface, port, mac, ok := ParseHardwarePorts(hwOut); ok {
			st.USBConnected = true
			st.InterfaceName = iface
			st.HardwarePort = port
			st.MACAddress = mac
			d.inspectInterfaceIP(ctx, &st)
			return st, nil
		}
	}

	// Check the fast IOUSB tree for a physically connected iPhone/iPad.
	usbOut, usbErr := d.Runner.Run(ctx, "ioreg", "-p", "IOUSB", "-w0")
	if usbErr == nil && HasAppleMobileUSB(usbOut) {
		st.USBConnected = true
		st.HardwarePort = "iPhone USB"
		if st.Tether.Active {
			// When Apple's Tetherator is active, traffic flows over macOS's tethered USB bridge (bridge100).
			st.InterfaceName = d.findTetherBridge(ctx)
		} else {
			st.NeedsCDCActivation = true
		}
	}

	if err != nil && usbErr != nil {
		return st, fmt.Errorf("detecting iPhone USB: networksetup (%v), ioreg (%v)", err, usbErr)
	}
	return st, nil
}

// EnableTether idempotently activates macOS Content Caching and enables native USB reverse tethering
// via Apple's AssetCacheTetheratorUtil.
func (d *Detector) EnableTether(ctx context.Context) error {
	// 1. Check whether Content Caching is already activated before calling activate.
	isActOut, _ := d.Runner.Run(ctx, "AssetCacheManagerUtil", "-j", "isActivated")
	if !strings.Contains(strings.ToLower(isActOut), "true") {
		if out, err := d.Runner.Run(ctx, "AssetCacheManagerUtil", "activate"); err != nil {
			// Ignore "already activated" races.
			if !strings.Contains(strings.ToLower(out), "already") {
				return fmt.Errorf("AssetCacheManagerUtil activate failed: %w (%s)", err, strings.TrimSpace(out))
			}
		}
	}

	// 2. Enable Apple's USB Tetherator (switches attached iPhones into CDC-NCM Ethernet mode).
	out, err := d.Runner.Run(ctx, "AssetCacheTetheratorUtil", "enable")
	if err != nil && !strings.Contains(strings.ToLower(out), "already") {
		return fmt.Errorf("AssetCacheTetheratorUtil enable failed: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

// DisableTether cleanly disables macOS USB reverse tethering via AssetCacheTetheratorUtil.
func (d *Detector) DisableTether(ctx context.Context) error {
	out, err := d.Runner.Run(ctx, "AssetCacheTetheratorUtil", "disable")
	if err != nil && !strings.Contains(strings.ToLower(out), "not enabled") && !strings.Contains(strings.ToLower(out), "already") {
		return fmt.Errorf("AssetCacheTetheratorUtil disable failed: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

func (d *Detector) findTetherBridge(ctx context.Context) string {
	for _, candidate := range []string{"bridge100", "bridge101"} {
		if out, err := d.Runner.Run(ctx, "ifconfig", candidate); err == nil && strings.Contains(out, "status: active") {
			return candidate
		}
	}
	return "bridge100"
}

func (d *Detector) inspectInterfaceIP(ctx context.Context, st *DeviceStatus) {
	if st.InterfaceName == "" {
		return
	}
	out, err := d.Runner.Run(ctx, "ipconfig", "getifaddr", st.InterfaceName)
	if err != nil {
		return
	}
	ip := strings.TrimSpace(out)
	st.ExistingIPv4 = ip
	// iOS Personal Hotspot hands out 172.20.10.x to the MacBook.
	if strings.HasPrefix(ip, "172.20.10.") {
		st.HotspotConflict = true
	}
}

// ParseTetherStatus parses `AssetCacheTetheratorUtil -j status` (JSON or plain-text fallback).
func ParseTetherStatus(output string) TetherState {
	var st TetherState
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return st
	}

	// Try JSON format: {"result": {"Active": true, "Primary Interface": "en0", "Device Roster": [...]}}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err == nil {
		obj := raw
		if inner, ok := raw["result"].(map[string]any); ok {
			obj = inner
		}
		for k, v := range obj {
			switch strings.ToLower(k) {
			case "active":
				if b, ok := v.(bool); ok {
					st.Active = b
				}
			case "primary interface", "primaryinterface":
				if s, ok := v.(string); ok {
					st.PrimaryInterface = s
				}
			case "device roster", "deviceroster":
				if arr, ok := v.([]any); ok {
					for _, item := range arr {
						st.Devices = append(st.Devices, fmt.Sprint(item))
					}
				}
			}
		}
		return st
	}

	// Plain-text fallback
	for _, line := range strings.Split(trimmed, "\n") {
		l := strings.TrimSpace(line)
		lower := strings.ToLower(l)
		if strings.HasPrefix(lower, "active:") {
			st.Active = strings.Contains(lower, "true")
		} else if strings.HasPrefix(lower, "primary interface:") {
			val := strings.TrimSpace(l[len("Primary Interface:"):])
			if val != "(none)" {
				st.PrimaryInterface = val
			}
		}
	}
	return st
}

// ParseHardwarePorts extracts the iPhone/iPad USB CDC-NCM device name from `networksetup -listallhardwareports`.
func ParseHardwarePorts(output string) (device, portName, mac string, found bool) {
	blocks := strings.Split(output, "\n\n")
	for _, block := range blocks {
		var curPort, curDev, curMAC string
		for _, rawLine := range strings.Split(block, "\n") {
			line := strings.TrimSpace(rawLine)
			switch {
			case strings.HasPrefix(line, "Hardware Port:"):
				curPort = strings.TrimSpace(strings.TrimPrefix(line, "Hardware Port:"))
			case strings.HasPrefix(line, "Device:"):
				curDev = strings.TrimSpace(strings.TrimPrefix(line, "Device:"))
			case strings.HasPrefix(line, "Ethernet Address:"):
				curMAC = strings.TrimSpace(strings.TrimPrefix(line, "Ethernet Address:"))
			}
		}
		lower := strings.ToLower(curPort)
		if curDev != "" && (strings.Contains(lower, "iphone usb") || strings.Contains(lower, "ipad usb")) {
			return curDev, curPort, curMAC, true
		}
	}
	return "", "", "", false
}

// HasAppleMobileUSB checks `ioreg -p IOUSB -w0` (or `-l`) output for an attached iPhone or iPad.
func HasAppleMobileUSB(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "iphone@") ||
		strings.Contains(lower, "ipad@") ||
		strings.Contains(lower, "\"iphone\"") ||
		strings.Contains(lower, "\"ipad\"")
}

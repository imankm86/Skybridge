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

// HardwarePortInfo represents one iPhone/iPad USB hardware port from `networksetup -listallhardwareports`.
type HardwarePortInfo struct {
	Device   string
	PortName string
	MAC      string
}

// DeviceStatus summarizes the attached iPhone/iPad USB connection state on macOS.
type DeviceStatus struct {
	USBConnected       bool        `json:"usb_connected"`
	DeviceCount        int         `json:"device_count,omitempty"`
	Devices            []string    `json:"devices,omitempty"`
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

// Detect returns the current iPhone/iPad USB (single or multi-device) and native Tetherator status.
func (d *Detector) Detect(ctx context.Context) (DeviceStatus, error) {
	var st DeviceStatus

	if d.OverrideIface != "" {
		st.USBConnected = true
		st.DeviceCount = 1
		st.Devices = []string{d.OverrideIface}
		st.InterfaceName = d.OverrideIface
		st.HardwarePort = "override"
		d.inspectInterfaceIP(ctx, &st)
		return st, nil
	}

	if tetherOut, err := d.Runner.Run(ctx, "AssetCacheTetheratorUtil", "-j", "status"); err == nil {
		st.Tether = ParseTetherStatus(tetherOut)
	}

	hwOut, hwErr := d.Runner.Run(ctx, "networksetup", "-listallhardwareports")
	var hwPorts []HardwarePortInfo
	if hwErr == nil {
		hwPorts = ParseAllHardwarePorts(hwOut)
		// Inspect every attached iPhone/iPad hardware port so a Personal Hotspot conflict
		// on a second plugged-in iPhone is never missed.
		for _, p := range hwPorts {
			if st.InterfaceName == "" {
				st.InterfaceName = p.Device
				st.HardwarePort = p.PortName
				st.MACAddress = p.MAC
			}
			ip := d.readInterfaceIP(ctx, p.Device)
			if ip != "" && st.ExistingIPv4 == "" {
				st.ExistingIPv4 = ip
			}
			if strings.HasPrefix(ip, "172.20.10.") {
				st.HotspotConflict = true
				st.InterfaceName = p.Device
				st.HardwarePort = p.PortName
				st.MACAddress = p.MAC
				st.ExistingIPv4 = ip
				break
			}
		}
	}

	// Check the fast IOUSB tree to enumerate all physically connected iPhones/iPads
	// (including multiple devices plugged into USB-C ports or a USB hub).
	usbOut, usbErr := d.Runner.Run(ctx, "ioreg", "-p", "IOUSB", "-w0")
	var usbDevices []string
	if usbErr == nil {
		usbDevices = FindAppleMobileUSBDevices(usbOut)
	}

	count := len(usbDevices)
	if len(hwPorts) > count {
		count = len(hwPorts)
	}
	if len(st.Tether.Devices) > count {
		count = len(st.Tether.Devices)
	}

	if count > 0 {
		st.USBConnected = true
		st.DeviceCount = count
		switch {
		case len(st.Tether.Devices) >= count:
			st.Devices = append([]string(nil), st.Tether.Devices...)
		case len(usbDevices) > 0:
			st.Devices = usbDevices
		default:
			for _, p := range hwPorts {
				st.Devices = append(st.Devices, fmt.Sprintf("%s (%s)", p.PortName, p.Device))
			}
		}

		if st.HardwarePort == "" {
			if count > 1 {
				st.HardwarePort = fmt.Sprintf("%d iOS USB Devices", count)
			} else {
				st.HardwarePort = "iPhone USB"
			}
		}

		if st.Tether.Active {
			// When Apple's Tetherator is active, all tethered iPhones/iPads are bridged on bridge100.
			st.InterfaceName = d.findTetherBridge(ctx)
			st.NeedsCDCActivation = false
			if bridgeIP := d.readInterfaceIP(ctx, st.InterfaceName); bridgeIP != "" {
				st.ExistingIPv4 = bridgeIP
			}
		} else if !st.HotspotConflict {
			// Always prefer macOS native Tetherator for iPhones/iPads so single and multi-device
			// Airplane Mode USB sharing works seamlessly over bridge100.
			st.NeedsCDCActivation = true
		}
	}

	if hwErr != nil && usbErr != nil {
		return st, fmt.Errorf("detecting iPhone USB: networksetup (%v), ioreg (%v)", hwErr, usbErr)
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

func (d *Detector) readInterfaceIP(ctx context.Context, iface string) string {
	if iface == "" {
		return ""
	}
	out, err := d.Runner.Run(ctx, "ipconfig", "getifaddr", iface)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (d *Detector) inspectInterfaceIP(ctx context.Context, st *DeviceStatus) {
	ip := d.readInterfaceIP(ctx, st.InterfaceName)
	if ip == "" {
		return
	}
	st.ExistingIPv4 = ip
	// iOS Personal Hotspot hands out 172.20.10.x to the MacBook.
	if strings.HasPrefix(ip, "172.20.10.") {
		st.HotspotConflict = true
	}
}

// ParseTetherStatus parses `AssetCacheTetheratorUtil -j status` (JSON, combined stderr+JSON, or plain-text fallback).
func ParseTetherStatus(output string) TetherState {
	var st TetherState
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return st
	}

	// `AssetCacheTetheratorUtil -j status` prints human-readable lines to stderr and a JSON object to stdout,
	// so CombinedOutput() contains both. Extract the JSON object line if present.
	jsonPayload := trimmed
	if !strings.HasPrefix(jsonPayload, "{") {
		lines := strings.Split(trimmed, "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if strings.HasPrefix(line, "{") && strings.HasSuffix(line, "}") {
				jsonPayload = line
				break
			}
		}
	}

	// Try JSON format:
	// {"name":"status","result":{"Active":true,"Primary Interface":{"BSD Name":"en0",...},"Device Roster":[...]}}
	var raw map[string]any
	if err := json.Unmarshal([]byte(jsonPayload), &raw); err == nil {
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
				switch pv := v.(type) {
				case string:
					if pv != "" && !strings.EqualFold(pv, "unknown") && pv != "(none)" {
						st.PrimaryInterface = pv
					}
				case map[string]any:
					for pk, val := range pv {
						if strings.EqualFold(pk, "bsd name") || strings.EqualFold(pk, "bsdname") {
							if s, ok := val.(string); ok && s != "" && !strings.EqualFold(s, "unknown") && s != "(none)" {
								st.PrimaryInterface = s
							}
						}
					}
				}
			case "device roster", "deviceroster":
				if arr, ok := v.([]any); ok {
					for _, item := range arr {
						switch iv := item.(type) {
						case string:
							if iv != "" {
								st.Devices = append(st.Devices, iv)
							}
						case map[string]any:
							if name, ok := iv["Name"].(string); ok && name != "" {
								st.Devices = append(st.Devices, name)
							} else if ecid, ok := iv["ECID"]; ok {
								st.Devices = append(st.Devices, fmt.Sprint(ecid))
							} else {
								st.Devices = append(st.Devices, fmt.Sprint(iv))
							}
						default:
							st.Devices = append(st.Devices, fmt.Sprint(item))
						}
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
			if val != "(none)" && !strings.EqualFold(val, "unknown") {
				st.PrimaryInterface = val
			}
		}
	}
	return st
}

// ParseAllHardwarePorts extracts every iPhone/iPad USB CDC-NCM port from `networksetup -listallhardwareports`.
func ParseAllHardwarePorts(output string) []HardwarePortInfo {
	var ports []HardwarePortInfo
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
			ports = append(ports, HardwarePortInfo{
				Device:   curDev,
				PortName: curPort,
				MAC:      curMAC,
			})
		}
	}
	return ports
}

// ParseHardwarePorts extracts the first iPhone/iPad USB CDC-NCM device name from `networksetup -listallhardwareports`.
func ParseHardwarePorts(output string) (device, portName, mac string, found bool) {
	ports := ParseAllHardwarePorts(output)
	if len(ports) == 0 {
		return "", "", "", false
	}
	return ports[0].Device, ports[0].PortName, ports[0].MAC, true
}

// FindAppleMobileUSBDevices extracts all attached iPhone/iPad device nodes from `ioreg -p IOUSB -w0` (or `-l`).
func FindAppleMobileUSBDevices(output string) []string {
	var devices []string
	seen := make(map[string]struct{})
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		lower := strings.ToLower(line)
		// Match top-level IOUSB device nodes like: +-o iPhone@00100000  <class IOUSBHostDevice, ...>
		if idx := strings.Index(line, "+-o "); idx >= 0 {
			rest := line[idx+4:]
			name := rest
			if sp := strings.Index(rest, "  <"); sp >= 0 {
				name = strings.TrimSpace(rest[:sp])
			} else if sp := strings.Index(rest, " <"); sp >= 0 {
				name = strings.TrimSpace(rest[:sp])
			}
			nameLower := strings.ToLower(name)
			if strings.HasPrefix(nameLower, "iphone@") || strings.HasPrefix(nameLower, "ipad@") ||
				nameLower == "iphone" || nameLower == "ipad" {
				if _, dup := seen[name]; !dup {
					seen[name] = struct{}{}
					label := name
					if at := strings.Index(label, "@"); at > 0 {
						label = label[:at]
					}
					devices = append(devices, label)
				}
			}
			continue
		}
		// Fallback for `-l` property output containing "USB Product Name" = "iPhone" / "iPad"
		if strings.Contains(lower, "\"iphone\"") || strings.Contains(lower, "\"ipad\"") {
			key := "prop:" + lower
			if _, dup := seen[key]; !dup && len(devices) == 0 {
				seen[key] = struct{}{}
				if strings.Contains(lower, "\"ipad\"") {
					devices = append(devices, "iPad")
				} else {
					devices = append(devices, "iPhone")
				}
			}
		}
	}
	return devices
}

// HasAppleMobileUSB checks `ioreg -p IOUSB -w0` (or `-l`) output for an attached iPhone or iPad.
func HasAppleMobileUSB(output string) bool {
	return len(FindAppleMobileUSBDevices(output)) > 0
}

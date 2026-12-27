package usb

import (
	"context"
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

// DeviceStatus summarizes the iPhone USB connection state on macOS.
type DeviceStatus struct {
	USBConnected       bool   `json:"usb_connected"`
	InterfaceName      string `json:"interface_name,omitempty"`
	HardwarePort       string `json:"hardware_port,omitempty"`
	MACAddress         string `json:"mac_address,omitempty"`
	ExistingIPv4       string `json:"existing_ipv4,omitempty"`
	HotspotConflict    bool   `json:"hotspot_conflict"`
	NeedsCDCActivation bool   `json:"needs_cdc_activation"`
}

// Detector inspects macOS hardware ports and IOUSB tree for an attached iPhone.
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

// Detect returns the current iPhone USB/CDC-NCM status.
func (d *Detector) Detect(ctx context.Context) (DeviceStatus, error) {
	var st DeviceStatus

	if d.OverrideIface != "" {
		st.USBConnected = true
		st.InterfaceName = d.OverrideIface
		st.HardwarePort = "override"
		d.inspectInterfaceIP(ctx, &st)
		return st, nil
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

	// No iPhone USB network interface yet; check if an iPhone is physically plugged in via IOUSB.
	usbOut, usbErr := d.Runner.Run(ctx, "ioreg", "-p", "IOUSB", "-w0", "-l")
	if usbErr == nil && HasAppleMobileUSB(usbOut) {
		st.USBConnected = true
		st.NeedsCDCActivation = true
	}

	if err != nil && usbErr != nil {
		return st, fmt.Errorf("detecting iPhone USB: networksetup (%v), ioreg (%v)", err, usbErr)
	}
	return st, nil
}

// ActivateTetheredMode asks macOS's built-in AssetCacheManagerUtil to enable USB tethered networking
// when an iPhone is attached in Mode 1 (usbmux-only) and has not yet enumerated CDC-NCM.
func (d *Detector) ActivateTetheredMode(ctx context.Context) error {
	out, err := d.Runner.Run(ctx, "AssetCacheManagerUtil", "activate")
	if err != nil {
		return fmt.Errorf("AssetCacheManagerUtil activate failed: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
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

// HasAppleMobileUSB checks `ioreg -p IOUSB -w0 -l` output for an attached iPhone or iPad.
func HasAppleMobileUSB(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "\"iphone\"") ||
		strings.Contains(lower, "\"ipad\"") ||
		strings.Contains(lower, "usb product name\" = \"iphone") ||
		strings.Contains(lower, "usb product name\" = \"ipad")
}

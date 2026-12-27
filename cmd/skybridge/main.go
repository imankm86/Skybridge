package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"skybridge/internal/config"
	"skybridge/internal/control"
	"skybridge/internal/ui"
)

var version = "0.1.0-dev"

func main() {
	socketPath := flag.String("socket", config.Default().SocketPath, "path to skybridged Unix socket")
	jsonOut := flag.Bool("json", false, "output raw JSON")
	uiAddr := flag.String("addr", "127.0.0.1:18800", "listen address for `skybridge ui`")
	noOpen := flag.Bool("no-open", false, "do not auto-open browser for `skybridge ui`")
	flag.Usage = printUsage
	flag.Parse()

	args := flag.Args()
	if len(args) == 0 {
		args = []string{"status"}
	}

	cmd := strings.ToLower(args[0])
	if cmd == "version" || cmd == "-v" || cmd == "--version" {
		fmt.Printf("skybridge %s\n", version)
		return
	}
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		printUsage()
		return
	}

	client := control.NewClient(*socketPath)

	if cmd == "ui" {
		url := "http://" + *uiAddr
		fmt.Printf("SkyBridge UI running at %s (Ctrl+C to stop)\n", url)
		if !*noOpen && runtime.GOOS == "darwin" {
			_ = exec.Command("open", url).Start()
		}
		srv := &http.Server{
			Addr:              *uiAddr,
			Handler:           ui.Handler(client),
			ReadHeaderTimeout: 5 * time.Second,
		}
		must(srv.ListenAndServe())
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	switch cmd {
	case "status":
		st, err := client.Status(ctx)
		must(err)
		renderStatus(st, *jsonOut)

	case "check-usb":
		st, err := client.CheckUSB(ctx)
		must(err)
		renderStatus(st, *jsonOut)

	case "start":
		st, err := client.Start(ctx)
		must(err)
		renderStatus(st, *jsonOut)

	case "stop":
		st, err := client.Stop(ctx)
		must(err)
		renderStatus(st, *jsonOut)

	case "toggle":
		cur, err := client.Status(ctx)
		must(err)
		var st control.StatusSnapshot
		if cur.Enabled {
			st, err = client.Stop(ctx)
		} else {
			st, err = client.Start(ctx)
		}
		must(err)
		renderStatus(st, *jsonOut)

	case "mode":
		if len(args) < 2 {
			fatalf("usage: skybridge mode <nat|proxy|both>")
		}
		m := config.Mode(strings.ToLower(args[1]))
		if !m.Valid() {
			fatalf("invalid mode %q (choose: nat, proxy, both)", args[1])
		}
		st, err := client.SetMode(ctx, m)
		must(err)
		renderStatus(st, *jsonOut)

	case "direction", "dir":
		if len(args) < 2 {
			fatalf("usage: skybridge direction <mac-to-phone|phone-to-mac> [iphone-port]")
		}
		raw := strings.ReplaceAll(strings.ToLower(args[1]), "-", "_")
		var d config.Direction
		switch raw {
		case "mac_to_phone", "mac", "send":
			d = config.DirectionMacToPhone
		case "phone_to_mac", "phone", "receive", "reverse":
			d = config.DirectionPhoneToMac
		default:
			fatalf("invalid direction %q (choose: mac-to-phone, phone-to-mac)", args[1])
		}
		port := 0
		if len(args) >= 3 {
			p, err := strconv.Atoi(args[2])
			if err != nil || p <= 0 || p > 65535 {
				fatalf("invalid iPhone proxy port %q", args[2])
			}
			port = p
		}
		st, err := client.SetDirection(ctx, d, port)
		must(err)
		renderStatus(st, *jsonOut)

	case "auto":
		if len(args) < 2 {
			fatalf("usage: skybridge auto <on|off>")
		}
		var enable bool
		switch strings.ToLower(args[1]) {
		case "on", "true", "1":
			enable = true
		case "off", "false", "0":
			enable = false
		default:
			fatalf("usage: skybridge auto <on|off>")
		}
		st, err := client.SetAutoStart(ctx, enable)
		must(err)
		renderStatus(st, *jsonOut)

	case "doctor":
		rep, err := client.Doctor(ctx)
		must(err)
		if *jsonOut {
			printJSON(rep)
			return
		}
		fmt.Println("SkyBridge Diagnostics")
		fmt.Println("------------------------------------------------------------")
		for _, c := range rep.Checks {
			badge := "[ OK ]"
			if c.Status == "warn" {
				badge = "[WARN]"
			} else if c.Status == "fail" {
				badge = "[FAIL]"
			}
			fmt.Printf("%s %-26s %s\n", badge, c.Name, c.Detail)
			if c.Hint != "" {
				fmt.Printf("       -> %s\n", c.Hint)
			}
		}

	case "logs":
		lines, err := client.Logs(ctx)
		must(err)
		if *jsonOut {
			printJSON(lines)
			return
		}
		if len(lines) == 0 {
			fmt.Println("(no log lines yet)")
			return
		}
		for _, line := range lines {
			fmt.Println(line)
		}

	default:
		printUsage()
		os.Exit(2)
	}
}

func renderStatus(st control.StatusSnapshot, asJSON bool) {
	if asJSON {
		printJSON(st)
		return
	}

	fmt.Printf("SkyBridge Status: %s\n", strings.ToUpper(st.State))
	fmt.Println("------------------------------------------------------------")
	dirLabel := "MacBook -> iPhone (share Mac Wi-Fi)"
	if st.Direction == config.DirectionPhoneToMac {
		dirLabel = fmt.Sprintf("iPhone -> MacBook (receive iPhone Wi-Fi via USB port %d)", st.PhoneProxyPort)
	}
	fmt.Printf("Direction       : %s\n", dirLabel)
	fmt.Printf("Sharing Enabled : %v (auto-start on plug-in: %v)\n", st.Enabled, st.AutoStart)
	if st.Direction == config.DirectionPhoneToMac {
		fmt.Printf("USB Relay Proxy : %s (iPhone port %d reachable: %v, macOS System Proxy: %v)\n",
			st.LocalRelayAddr, st.PhoneProxyPort, st.PhoneProxyReachable, st.SysProxyActive)
	} else {
		fmt.Printf("Traffic Mode    : %s (pf anchor active: %v)\n", st.Mode, st.PFActive)
	}

	usbDesc := "not connected"
	if st.USB.USBConnected {
		countPrefix := ""
		if st.USB.DeviceCount > 1 {
			countPrefix = fmt.Sprintf("%d devices — ", st.USB.DeviceCount)
		}
		if st.USB.InterfaceName != "" {
			usbDesc = fmt.Sprintf("%s%s (%s)", countPrefix, st.USB.InterfaceName, st.USB.HardwarePort)
		} else if st.USB.NeedsCDCActivation {
			usbDesc = fmt.Sprintf("%sdetected on USB (ready for macOS Tetherator)", countPrefix)
		}
		if len(st.USB.Devices) > 0 {
			usbDesc += fmt.Sprintf(" [%s]", strings.Join(st.USB.Devices, ", "))
		}
		if st.USB.HotspotConflict {
			usbDesc += " [CONFLICT: Personal Hotspot ON]"
		}
	}
	fmt.Printf("iPhone USB      : %s\n", usbDesc)

	if st.Direction != config.DirectionPhoneToMac {
		if st.Lease != nil {
			fmt.Printf("iPhone Lease    : %s (MAC %s, host %q)\n", st.Lease.IP, st.Lease.MAC, st.Lease.Hostname)
		} else if st.USB.Tether.Active {
			devices := "awaiting device attachment"
			if len(st.USB.Tether.Devices) > 0 {
				devices = strings.Join(st.USB.Tether.Devices, ", ")
			}
			fmt.Printf("USB Tetherator  : ACTIVE (macOS native, primary=%s, devices: %s)\n", st.USB.Tether.PrimaryInterface, devices)
		} else if st.Enabled {
			fmt.Printf("iPhone Lease    : waiting for USB tethering / DHCP (%s -> %s)\n", st.HostIP, st.ClientIP)
		}
	}

	upDesc := "none"
	if st.Upstream.Interface != "" {
		state := "offline"
		if st.Upstream.Online {
			state = "online"
		} else if st.Upstream.CaptivePortal {
			state = "captive portal login required"
		}
		upDesc = fmt.Sprintf("%s (IP %s) — %s", st.Upstream.Interface, st.Upstream.IPv4, state)
	}
	fmt.Printf("Upstream Wi-Fi  : %s\n", upDesc)

	if len(st.DNSUpstreams) > 0 {
		fmt.Printf("DNS Forwarder   : %s:53 -> %s (queries: %d, cache hits: %d)\n",
			st.HostIP, strings.Join(st.DNSUpstreams, ", "), st.DNSQueries, st.DNSCacheHits)
	}
	if st.ProxyAddr != "" {
		fmt.Printf("Proxy / WPAD    : %s  |  PAC: %s (conns: %d active / %d total)\n",
			st.ProxyAddr, st.WPADURL, st.ProxyStats.ActiveConns, st.ProxyStats.TotalConns)
	}
	if st.SessionBytesIn > 0 || st.SessionBytesOut > 0 {
		fmt.Printf("Session Traffic : RX %s (%s/s)  |  TX %s (%s/s)\n",
			humanBytes(st.SessionBytesIn), humanBytes(uint64(st.RateInBPS)),
			humanBytes(st.SessionBytesOut), humanBytes(uint64(st.RateOutBPS)))
	}
	if st.LastError != "" {
		fmt.Printf("Notice          : %s\n", st.LastError)
	}
}

func humanBytes(b uint64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := uint64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func printJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func must(err error) {
	if err != nil {
		fatalf("%v", err)
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	os.Exit(1)
}

func printUsage() {
	fmt.Print(`skybridge — MacBook -> iPhone USB in-flight internet sharing CLI

Usage:
  skybridge [flags] <command>

Commands:
  ui                   Launch compact local control UI in browser
  status               Show current USB, lease, upstream Wi-Fi, and traffic stats
  check-usb            Run an immediate live check of iPhone USB & Wi-Fi readiness
  start                Enable USB internet sharing now
  stop                 Disable sharing and cleanly flush pf rules
  toggle               Toggle sharing ON/OFF
  mode <nat|proxy|both> Switch routing mode (nat = full L3 + TTL=64, proxy = HTTP/SOCKS5)
  direction <mac-to-phone|phone-to-mac> [port]
                       Switch sharing direction (default mac-to-phone; phone-to-mac tunnels to iPhone proxy port)
  auto <on|off>        Auto-start sharing whenever your iPhone is plugged in
  doctor               Run live diagnostics (USB, Hotspot conflict, captive portal, DNS)
  logs                 Print recent skybridged daemon log lines
  version              Print CLI version

Flags:
  -socket string       Path to skybridged Unix socket (default "/var/run/skybridge.sock")
  -addr string         Listen address for ui (default "127.0.0.1:18800")
  -no-open             Do not auto-open browser on macOS for ui
  -json                Emit JSON output
`)
}

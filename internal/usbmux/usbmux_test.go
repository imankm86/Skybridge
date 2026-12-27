package usbmux

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startFakeUsbmuxd(t *testing.T, expectedPort uint16, refuseConnect bool) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "sbmux-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "mux.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				tag, payload, err := readPacket(c)
				if err != nil {
					return
				}
				val, err := parsePlistValue(payload)
				if err != nil {
					return
				}
				dict, _ := val.(map[string]any)
				msgType, _ := dict["MessageType"].(string)
				switch msgType {
				case "ListDevices":
					resp := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>DeviceList</key><array>
  <dict>
    <key>DeviceID</key><integer>7</integer>
    <key>Properties</key><dict>
      <key>ConnectionType</key><string>USB</string>
      <key>SerialNumber</key><string>TEST-IPHONE-01</string>
      <key>ProductID</key><integer>4776</integer>
    </dict>
  </dict>
  <dict>
    <key>DeviceID</key><integer>9</integer>
    <key>Properties</key><dict>
      <key>ConnectionType</key><string>Network</string>
      <key>SerialNumber</key><string>WIFI-ONLY</string>
    </dict>
  </dict>
</array></dict></plist>`
					_ = writePacket(c, tag, []byte(resp))
				case "Connect":
					gotPort := toInt(dict["PortNumber"])
					wantSwapped := int(htons(expectedPort))
					if refuseConnect || gotPort != wantSwapped || toInt(dict["DeviceID"]) != 7 {
						_ = writePacket(c, tag, buildPlist(map[string]any{
							"MessageType": "Result",
							"Number":      3,
						}))
						return
					}
					_ = writePacket(c, tag, buildPlist(map[string]any{
						"MessageType": "Result",
						"Number":      0,
					}))
					// Echo tunneled bytes back like an iPhone proxy/service.
					_, _ = io.Copy(c, c)
				}
			}(conn)
		}
	}()
	return sock
}

func TestUsbmuxListDialAndRelay(t *testing.T) {
	sock := startFakeUsbmuxd(t, 8888, false)
	cli := NewClient(sock)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// ListUSBDevices should filter out ConnectionType=Network and keep only USB.
	devs, err := cli.ListUSBDevices(ctx)
	if err != nil {
		t.Fatalf("ListUSBDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].DeviceID != 7 || devs[0].SerialNumber != "TEST-IPHONE-01" {
		t.Fatalf("unexpected devices: %+v", devs)
	}

	// ProbePort should succeed against port 8888.
	dev, err := cli.ProbePort(ctx, 8888)
	if err != nil || dev.DeviceID != 7 {
		t.Fatalf("ProbePort failed: dev=%+v err=%v", dev, err)
	}

	// Relay should tunnel TCP traffic bidirectionally and update byte counters.
	relayCtx, relayCancel := context.WithCancel(ctx)
	defer relayCancel()

	relay := NewRelay(RelayOptions{
		ListenAddr: "127.0.0.1:0",
		PhonePort:  8888,
		Client:     cli,
	})
	go func() { _ = relay.Start(relayCtx) }()

	deadline := time.Now().Add(2 * time.Second)
	for relay.Addr() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if relay.Addr() == "" {
		t.Fatal("relay did not bind listener")
	}

	conn, err := net.DialTimeout("tcp4", relay.Addr(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial relay: %v", err)
	}
	msg := "CONNECT example.com:443 HTTP/1.1\r\n\r\n"
	if _, err := conn.Write([]byte(msg)); err != nil {
		t.Fatalf("write: %v", err)
	}
	buf := make([]byte, len(msg))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read echoed bytes: %v", err)
	}
	if string(buf) != msg {
		t.Fatalf("expected %q, got %q", msg, string(buf))
	}
	_ = conn.Close()
	time.Sleep(30 * time.Millisecond)

	stats := relay.Stats()
	if stats.TotalConns != 1 || stats.BytesTX < uint64(len(msg)) || stats.BytesRX < uint64(len(msg)) {
		t.Fatalf("unexpected relay stats: %+v", stats)
	}
}

func TestUsbmuxProbeRefused(t *testing.T) {
	sock := startFakeUsbmuxd(t, 8888, true)
	cli := NewClient(sock)
	_, err := cli.ProbePort(context.Background(), 8888)
	if err == nil || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("expected connection refused (code 3), got: %v", err)
	}
	if htons(8888) != 47138 {
		t.Fatalf("expected htons(8888)=47138, got %d (%s)", htons(8888), fmt.Sprintf("0x%x", htons(8888)))
	}
}

func TestLiveMacOSUsbmuxd(t *testing.T) {
	if os.Getenv("SKYBRIDGE_LIVE_USBMUX") != "1" {
		t.Skip("set SKYBRIDGE_LIVE_USBMUX=1 to query real /var/run/usbmuxd")
	}
	cli := NewClient(DefaultSocketPath)
	devs, err := cli.ListUSBDevices(context.Background())
	if err != nil {
		t.Fatalf("live ListUSBDevices failed: %v", err)
	}
	t.Logf("live macOS /var/run/usbmuxd USB devices: %+v", devs)
}

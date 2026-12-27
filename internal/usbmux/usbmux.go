package usbmux

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultSocketPath is macOS's built-in Apple usbmuxd Unix domain socket.
	DefaultSocketPath = "/var/run/usbmuxd"

	protoVersionPlist uint32 = 1
	msgTypePlist      uint32 = 8
)

// Device represents one USB-attached iOS device reported by macOS usbmuxd.
type Device struct {
	DeviceID       int    `json:"device_id"`
	SerialNumber   string `json:"serial_number"`
	ConnectionType string `json:"connection_type"`
	ProductID      int    `json:"product_id,omitempty"`
	LocationID     int    `json:"location_id,omitempty"`
}

// Stats holds live byte and connection counters for the USB TCP relay.
type Stats struct {
	ActiveConns int64  `json:"active_conns"`
	TotalConns  uint64 `json:"total_conns"`
	BytesTX     uint64 `json:"bytes_tx"` // Mac -> iPhone
	BytesRX     uint64 `json:"bytes_rx"` // iPhone -> Mac
}

// Client speaks Apple's /var/run/usbmuxd v1 XML-plist protocol with zero external dependencies.
type Client struct {
	SocketPath  string
	DialTimeout time.Duration
	tag         atomic.Uint32
}

// NewClient constructs a usbmuxd Client targeting socketPath (or DefaultSocketPath if empty).
func NewClient(socketPath string) *Client {
	if socketPath == "" {
		socketPath = DefaultSocketPath
	}
	return &Client{
		SocketPath:  socketPath,
		DialTimeout: 4 * time.Second,
	}
}

// ListUSBDevices returns all physically USB-connected iOS devices known to usbmuxd.
func (c *Client) ListUSBDevices(ctx context.Context) ([]Device, error) {
	conn, err := c.dialSocket(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(c.timeout()))
	}

	req := buildPlist(map[string]any{
		"ClientVersionString": "skybridge-0.1",
		"MessageType":         "ListDevices",
		"ProgName":            "skybridged",
	})
	if err := writePacket(conn, c.nextTag(), req); err != nil {
		return nil, fmt.Errorf("usbmuxd write ListDevices: %w", err)
	}

	_, payload, err := readPacket(conn)
	if err != nil {
		return nil, fmt.Errorf("usbmuxd read ListDevices: %w", err)
	}

	parsed, err := parsePlistValue(payload)
	if err != nil {
		return nil, fmt.Errorf("usbmuxd parse ListDevices plist: %w", err)
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("usbmuxd unexpected ListDevices response")
	}

	rawList, _ := root["DeviceList"].([]any)
	var devices []Device
	for _, entry := range rawList {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		var dev Device
		dev.DeviceID = toInt(m["DeviceID"])
		if props, ok := m["Properties"].(map[string]any); ok {
			if dev.DeviceID == 0 {
				dev.DeviceID = toInt(props["DeviceID"])
			}
			dev.SerialNumber, _ = props["SerialNumber"].(string)
			dev.ConnectionType, _ = props["ConnectionType"].(string)
			dev.ProductID = toInt(props["ProductID"])
			dev.LocationID = toInt(props["LocationID"])
		}
		if dev.DeviceID > 0 && strings.EqualFold(dev.ConnectionType, "USB") {
			devices = append(devices, dev)
		}
	}
	return devices, nil
}

// DialDevicePort opens a raw bidirectional TCP stream over USB to localhost:<port> on deviceID.
func (c *Client) DialDevicePort(ctx context.Context, deviceID int, port uint16) (net.Conn, error) {
	conn, err := c.dialSocket(ctx)
	if err != nil {
		return nil, err
	}

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(c.timeout()))
	}

	req := buildPlist(map[string]any{
		"ClientVersionString": "skybridge-0.1",
		"DeviceID":            deviceID,
		"MessageType":         "Connect",
		"PortNumber":          int(htons(port)),
		"ProgName":            "skybridged",
	})
	if err := writePacket(conn, c.nextTag(), req); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("usbmuxd write Connect: %w", err)
	}

	_, payload, err := readPacket(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("usbmuxd read Connect reply: %w", err)
	}

	parsed, err := parsePlistValue(payload)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("usbmuxd parse Connect reply: %w", err)
	}
	root, _ := parsed.(map[string]any)
	code := toInt(root["Number"])
	if code != 0 {
		_ = conn.Close()
		switch code {
		case 2:
			return nil, fmt.Errorf("usbmuxd connect failed (code 2): iPhone not connected over USB")
		case 3:
			return nil, fmt.Errorf("usbmuxd connect refused (code 3): no proxy listening on iPhone port %d", port)
		default:
			return nil, fmt.Errorf("usbmuxd connect failed with code %d on port %d", code, port)
		}
	}

	// Clear handshake deadline so the tunneled TCP stream stays open for long-lived connections.
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// ProbePort verifies that a USB-connected iPhone is accepting connections on phonePort.
func (c *Client) ProbePort(ctx context.Context, phonePort uint16) (Device, error) {
	devices, err := c.ListUSBDevices(ctx)
	if err != nil {
		return Device{}, err
	}
	if len(devices) == 0 {
		return Device{}, errors.New("no USB iPhone found in usbmuxd")
	}
	var lastErr error
	for _, dev := range devices {
		conn, err := c.DialDevicePort(ctx, dev.DeviceID, phonePort)
		if err == nil {
			_ = conn.Close()
			return dev, nil
		}
		lastErr = err
	}
	return devices[0], lastErr
}

func (c *Client) dialSocket(ctx context.Context) (net.Conn, error) {
	d := net.Dialer{Timeout: c.timeout()}
	conn, err := d.DialContext(ctx, "unix", c.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("dial usbmuxd %s: %w", c.SocketPath, err)
	}
	return conn, nil
}

func (c *Client) timeout() time.Duration {
	if c.DialTimeout > 0 {
		return c.DialTimeout
	}
	return 4 * time.Second
}

func (c *Client) nextTag() uint32 {
	return c.tag.Add(1)
}

// htons converts a host-order uint16 port into network byte order (required by Apple's usbmuxd Connect plist).
func htons(port uint16) uint16 {
	return (port << 8) | (port >> 8)
}

// RelayOptions configures a local MacBook TCP listener that relays every connection to an iPhone USB port.
type RelayOptions struct {
	ListenAddr string // e.g. "127.0.0.1:10888"
	DeviceID   int    // Optional pinned DeviceID (0 = auto-discover first USB device)
	PhonePort  uint16 // Target localhost port on the iPhone (e.g. 8888)
	Client     *Client
}

// Relay bridges MacBook local TCP connections to an iPhone TCP port over /var/run/usbmuxd.
type Relay struct {
	opts RelayOptions

	mu       sync.Mutex
	ln       net.Listener
	deviceID int

	active  atomic.Int64
	total   atomic.Uint64
	bytesTX atomic.Uint64
	bytesRX atomic.Uint64
}

// NewRelay creates a Relay for forwarding local TCP connections over USB to an iPhone port.
func NewRelay(opts RelayOptions) *Relay {
	if opts.Client == nil {
		opts.Client = NewClient(DefaultSocketPath)
	}
	return &Relay{
		opts:     opts,
		deviceID: opts.DeviceID,
	}
}

// Start listens on ListenAddr and relays incoming connections until ctx is canceled or Stop is called.
func (r *Relay) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp4", r.opts.ListenAddr)
	if err != nil {
		return fmt.Errorf("usbmux relay listen %s: %w", r.opts.ListenAddr, err)
	}

	r.mu.Lock()
	r.ln = ln
	r.mu.Unlock()

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	for {
		clientConn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue
		}
		r.total.Add(1)
		go r.handleConn(ctx, clientConn)
	}
}

// Addr returns the bound listener address (useful when binding port 0 in tests).
func (r *Relay) Addr() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ln == nil {
		return ""
	}
	return r.ln.Addr().String()
}

// Stop closes the relay listener.
func (r *Relay) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ln != nil {
		_ = r.ln.Close()
		r.ln = nil
	}
}

// Stats returns a thread-safe snapshot of active connections and transferred bytes.
func (r *Relay) Stats() Stats {
	return Stats{
		ActiveConns: r.active.Load(),
		TotalConns:  r.total.Load(),
		BytesTX:     r.bytesTX.Load(),
		BytesRX:     r.bytesRX.Load(),
	}
}

func (r *Relay) handleConn(ctx context.Context, clientConn net.Conn) {
	r.active.Add(1)
	defer r.active.Add(-1)
	defer clientConn.Close()

	dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	usbConn, err := r.dialPhone(dialCtx)
	cancel()
	if err != nil {
		return
	}
	defer usbConn.Close()

	var wg sync.WaitGroup
	wg.Add(2)

	// Mac -> iPhone
	go func() {
		defer wg.Done()
		n, _ := io.Copy(usbConn, clientConn)
		r.bytesTX.Add(uint64(n))
		if cw, ok := usbConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	// iPhone -> Mac
	go func() {
		defer wg.Done()
		n, _ := io.Copy(clientConn, usbConn)
		r.bytesRX.Add(uint64(n))
		if cw, ok := clientConn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()

	wg.Wait()
}

func (r *Relay) dialPhone(ctx context.Context) (net.Conn, error) {
	r.mu.Lock()
	devID := r.deviceID
	r.mu.Unlock()

	if devID > 0 {
		conn, err := r.opts.Client.DialDevicePort(ctx, devID, r.opts.PhonePort)
		if err == nil {
			return conn, nil
		}
		// If the cached DeviceID disappeared (replug), refresh below.
	}

	devices, err := r.opts.Client.ListUSBDevices(ctx)
	if err != nil {
		return nil, err
	}
	if len(devices) == 0 {
		return nil, errors.New("no USB iPhone connected")
	}

	var lastErr error
	for _, dev := range devices {
		conn, err := r.opts.Client.DialDevicePort(ctx, dev.DeviceID, r.opts.PhonePort)
		if err == nil {
			r.mu.Lock()
			r.deviceID = dev.DeviceID
			r.mu.Unlock()
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// --- Wire Framing & Minimal Zero-Dependency XML Plist Helpers ---

func writePacket(w io.Writer, tag uint32, payload []byte) error {
	var hdr [16]byte
	binary.LittleEndian.PutUint32(hdr[0:4], uint32(16+len(payload)))
	binary.LittleEndian.PutUint32(hdr[4:8], protoVersionPlist)
	binary.LittleEndian.PutUint32(hdr[8:12], msgTypePlist)
	binary.LittleEndian.PutUint32(hdr[12:16], tag)
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func readPacket(r io.Reader) (tag uint32, payload []byte, err error) {
	var hdr [16]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	totalLen := binary.LittleEndian.Uint32(hdr[0:4])
	tag = binary.LittleEndian.Uint32(hdr[12:16])
	if totalLen < 16 || totalLen > 4*1024*1024 {
		return 0, nil, fmt.Errorf("invalid usbmuxd packet length %d", totalLen)
	}
	bodyLen := totalLen - 16
	payload = make([]byte, bodyLen)
	if bodyLen > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return tag, payload, nil
}

func buildPlist(dict map[string]any) []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	for k, v := range dict {
		b.WriteString("\t<key>")
		_ = xml.EscapeText(&b, []byte(k))
		b.WriteString("</key>\n")
		switch val := v.(type) {
		case string:
			b.WriteString("\t<string>")
			_ = xml.EscapeText(&b, []byte(val))
			b.WriteString("</string>\n")
		case int:
			fmt.Fprintf(&b, "\t<integer>%d</integer>\n", val)
		case int64:
			fmt.Fprintf(&b, "\t<integer>%d</integer>\n", val)
		case uint16:
			fmt.Fprintf(&b, "\t<integer>%d</integer>\n", val)
		case bool:
			if val {
				b.WriteString("\t<true/>\n")
			} else {
				b.WriteString("\t<false/>\n")
			}
		}
	}
	b.WriteString("</dict>\n</plist>\n")
	return b.Bytes()
}

func parsePlistValue(data []byte) (any, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "plist" {
			return decodeNextPlistElem(dec)
		}
	}
}

func decodeNextPlistElem(dec *xml.Decoder) (any, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return decodePlistElement(dec, t)
		case xml.EndElement:
			return nil, io.EOF
		}
	}
}

func decodePlistElement(dec *xml.Decoder, start xml.StartElement) (any, error) {
	switch start.Name.Local {
	case "dict":
		out := make(map[string]any)
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.EndElement:
				if t.Name.Local == "dict" {
					return out, nil
				}
			case xml.StartElement:
				if t.Name.Local == "key" {
					var key string
					if err := dec.DecodeElement(&key, &t); err != nil {
						return nil, err
					}
					val, err := decodeNextPlistElem(dec)
					if err != nil {
						return nil, err
					}
					out[key] = val
				} else {
					_, _ = decodePlistElement(dec, t)
				}
			}
		}
	case "array":
		var out []any
		for {
			tok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			switch t := tok.(type) {
			case xml.EndElement:
				if t.Name.Local == "array" {
					return out, nil
				}
			case xml.StartElement:
				val, err := decodePlistElement(dec, t)
				if err != nil {
					return nil, err
				}
				out = append(out, val)
			}
		}
	case "string", "data", "date":
		var s string
		if err := dec.DecodeElement(&s, &start); err != nil {
			return nil, err
		}
		return s, nil
	case "integer":
		var s string
		if err := dec.DecodeElement(&s, &start); err != nil {
			return nil, err
		}
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil {
			return 0, nil
		}
		return n, nil
	case "real":
		var s string
		if err := dec.DecodeElement(&s, &start); err != nil {
			return nil, err
		}
		f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
		return f, nil
	case "true":
		_ = dec.Skip()
		return true, nil
	case "false":
		_ = dec.Skip()
		return false, nil
	default:
		_ = dec.Skip()
		return nil, nil
	}
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(strings.TrimSpace(n))
		return i
	default:
		return 0
	}
}

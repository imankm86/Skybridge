package dhcp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
)

const (
	BootRequest = 1
	BootReply   = 2

	MsgDiscover = 1
	MsgOffer    = 2
	MsgRequest  = 3
	MsgDecline  = 4
	MsgAck      = 5
	MsgNak      = 6
	MsgRelease  = 7
	MsgInform   = 8

	OptSubnetMask  = 1
	OptRouter      = 3
	OptDNS         = 6
	OptHostname    = 12
	OptRequestedIP = 50
	OptLeaseTime   = 51
	OptMsgType     = 53
	OptServerID    = 54
	OptRenewalTime = 58
	OptRebindTime  = 59
	OptWPAD        = 252
	OptEnd         = 255

	minPacketLen = 240
)

var magicCookie = [4]byte{99, 130, 83, 99}

// Packet represents a decoded RFC 2131 DHCPv4 message.
type Packet struct {
	Op      byte
	HType   byte
	HLen    byte
	Hops    byte
	XID     uint32
	Secs    uint16
	Flags   uint16
	CIAddr  [4]byte
	YIAddr  [4]byte
	SIAddr  [4]byte
	GIAddr  [4]byte
	CHAddr  [16]byte
	Options map[byte][]byte
}

// ParsePacket decodes a raw UDP payload into a DHCPv4 Packet.
func ParsePacket(b []byte) (*Packet, error) {
	if len(b) < minPacketLen {
		return nil, fmt.Errorf("dhcp packet too short (%d bytes)", len(b))
	}
	if b[236] != magicCookie[0] || b[237] != magicCookie[1] || b[238] != magicCookie[2] || b[239] != magicCookie[3] {
		return nil, errors.New("invalid DHCP magic cookie")
	}

	p := &Packet{
		Op:      b[0],
		HType:   b[1],
		HLen:    b[2],
		Hops:    b[3],
		XID:     binary.BigEndian.Uint32(b[4:8]),
		Secs:    binary.BigEndian.Uint16(b[8:10]),
		Flags:   binary.BigEndian.Uint16(b[10:12]),
		Options: make(map[byte][]byte),
	}
	copy(p.CIAddr[:], b[12:16])
	copy(p.YIAddr[:], b[16:20])
	copy(p.SIAddr[:], b[20:24])
	copy(p.GIAddr[:], b[24:28])
	copy(p.CHAddr[:], b[28:44])

	i := 240
	for i < len(b) {
		code := b[i]
		i++
		if code == 0 {
			continue // Pad
		}
		if code == OptEnd {
			break
		}
		if i >= len(b) {
			break
		}
		length := int(b[i])
		i++
		if i+length > len(b) {
			return nil, fmt.Errorf("truncated DHCP option %d", code)
		}
		val := make([]byte, length)
		copy(val, b[i:i+length])
		p.Options[code] = val
		i += length
	}
	return p, nil
}

// MessageType returns the DHCP message type (Option 53) or 0 if absent.
func (p *Packet) MessageType() byte {
	if v := p.Options[OptMsgType]; len(v) == 1 {
		return v[0]
	}
	return 0
}

// ClientMAC returns the client hardware address formatted as a standard MAC string.
func (p *Packet) ClientMAC() net.HardwareAddr {
	n := int(p.HLen)
	if n <= 0 || n > 16 {
		n = 6
	}
	mac := make(net.HardwareAddr, n)
	copy(mac, p.CHAddr[:n])
	return mac
}

// Hostname returns Option 12 (client hostname) if present.
func (p *Packet) Hostname() string {
	return string(p.Options[OptHostname])
}

// RequestedIP returns Option 50 if present and 4 bytes long.
func (p *Packet) RequestedIP() (netip.Addr, bool) {
	v := p.Options[OptRequestedIP]
	if len(v) != 4 {
		return netip.Addr{}, false
	}
	return netip.AddrFrom4([4]byte{v[0], v[1], v[2], v[3]}), true
}

// Marshal serializes the DHCPv4 packet into wire format (padded to >= 300 bytes per RFC 2131).
func (p *Packet) Marshal(orderedOpts []Option) []byte {
	buf := make([]byte, 240, 576)
	buf[0] = p.Op
	buf[1] = p.HType
	buf[2] = p.HLen
	buf[3] = p.Hops
	binary.BigEndian.PutUint32(buf[4:8], p.XID)
	binary.BigEndian.PutUint16(buf[8:10], p.Secs)
	binary.BigEndian.PutUint16(buf[10:12], p.Flags)
	copy(buf[12:16], p.CIAddr[:])
	copy(buf[16:20], p.YIAddr[:])
	copy(buf[20:24], p.SIAddr[:])
	copy(buf[24:28], p.GIAddr[:])
	copy(buf[28:44], p.CHAddr[:])
	copy(buf[236:240], magicCookie[:])

	for _, opt := range orderedOpts {
		if len(opt.Value) > 255 {
			continue
		}
		buf = append(buf, opt.Code, byte(len(opt.Value)))
		buf = append(buf, opt.Value...)
	}
	buf = append(buf, OptEnd)

	// Pad to BOOTP minimum of 300 bytes for strict embedded clients.
	for len(buf) < 300 {
		buf = append(buf, 0)
	}
	return buf
}

// Option represents an ordered DHCP TLV option for marshaling.
type Option struct {
	Code  byte
	Value []byte
}

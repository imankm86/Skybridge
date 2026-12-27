package dhcp

import (
	"net"
	"net/netip"
	"testing"
	"time"
)

func makeClientPacket(msgType byte, xid uint32, reqIP []byte, hostname string) []byte {
	p := &Packet{
		Op:    BootRequest,
		HType: 1,
		HLen:  6,
		XID:   xid,
	}
	copy(p.CHAddr[:6], []byte{0x02, 0x11, 0x22, 0x33, 0x44, 0x55})
	opts := []Option{
		{Code: OptMsgType, Value: []byte{msgType}},
	}
	if len(reqIP) == 4 {
		opts = append(opts, Option{Code: OptRequestedIP, Value: reqIP})
	}
	if hostname != "" {
		opts = append(opts, Option{Code: OptHostname, Value: []byte(hostname)})
	}
	return p.Marshal(opts)
}

func TestDHCPDiscoverAndRequestHandshake(t *testing.T) {
	var granted Lease
	srv := NewServer(Options{
		ServerIP:      netip.MustParseAddr("10.188.0.1"),
		ClientIP:      netip.MustParseAddr("10.188.0.2"),
		SubnetMask:    netip.MustParseAddr("255.255.255.0"),
		LeaseDuration: time.Hour,
		WPADURL:       "http://10.188.0.1:8080/wpad.dat",
		OnLease: func(l Lease) {
			granted = l
		},
	})

	src := &net.UDPAddr{IP: net.IPv4zero, Port: 68}

	// 1. DISCOVER -> OFFER
	discRaw := makeClientPacket(MsgDiscover, 0x12345678, nil, "iPhone")
	offerRaw, dst, ok := srv.HandleBytes(discRaw, src)
	if !ok {
		t.Fatal("expected OFFER reply")
	}
	if dst.String() != "255.255.255.255:68" {
		t.Fatalf("unexpected dst: %s", dst)
	}
	offer, err := ParsePacket(offerRaw)
	if err != nil {
		t.Fatalf("parse OFFER: %v", err)
	}
	if offer.MessageType() != MsgOffer {
		t.Fatalf("expected MsgOffer, got %d", offer.MessageType())
	}
	if net.IP(offer.YIAddr[:]).String() != "10.188.0.2" {
		t.Fatalf("unexpected YIAddr: %s", net.IP(offer.YIAddr[:]))
	}
	if string(offer.Options[OptWPAD]) != "http://10.188.0.1:8080/wpad.dat" {
		t.Fatalf("unexpected WPAD option: %q", string(offer.Options[OptWPAD]))
	}

	// 2. REQUEST -> ACK + Lease callback
	reqRaw := makeClientPacket(MsgRequest, 0x12345678, []byte{10, 188, 0, 2}, "iPhone")
	ackRaw, _, ok := srv.HandleBytes(reqRaw, src)
	if !ok {
		t.Fatal("expected ACK reply")
	}
	ack, err := ParsePacket(ackRaw)
	if err != nil {
		t.Fatalf("parse ACK: %v", err)
	}
	if ack.MessageType() != MsgAck {
		t.Fatalf("expected MsgAck, got %d", ack.MessageType())
	}
	if granted.IP != "10.188.0.2" || granted.Hostname != "iPhone" || granted.MAC != "02:11:22:33:44:55" {
		t.Fatalf("unexpected granted lease: %+v", granted)
	}

	// 3. REQUEST wrong IP -> NAK
	wrongRaw := makeClientPacket(MsgRequest, 0x99999999, []byte{192, 168, 1, 50}, "iPhone")
	nakRaw, _, ok := srv.HandleBytes(wrongRaw, src)
	if !ok {
		t.Fatal("expected NAK reply")
	}
	nak, err := ParsePacket(nakRaw)
	if err != nil {
		t.Fatalf("parse NAK: %v", err)
	}
	if nak.MessageType() != MsgNak {
		t.Fatalf("expected MsgNak, got %d", nak.MessageType())
	}
}

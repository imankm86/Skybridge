package netif

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseDefaultRoute(t *testing.T) {
	sample := `   route to: default
destination: default
       mask: default
    gateway: 172.19.0.1
  interface: en0
      flags: <UP,GATEWAY,DONE,STATIC,PRCLONING,GLOBAL>
`
	iface, gw := ParseDefaultRoute(sample)
	if iface != "en0" || gw != "172.19.0.1" {
		t.Fatalf("got iface=%q gw=%q", iface, gw)
	}
}

func TestParseNetstatCounters(t *testing.T) {
	sample := `Name       Mtu   Network       Address            Ipkts Ierrs     Ibytes    Opkts Oerrs     Obytes  Coll
en7        1500  <Link#14>     02:1a:2b:3c:4d:5e    120     0      48210      240     0     192400     0
en7        1500  10.188.0/24   10.188.0.1           120     -      48210      240     -     192400     -
`
	c, err := ParseNetstatCounters(sample, "en7")
	if err != nil {
		t.Fatalf("ParseNetstatCounters failed: %v", err)
	}
	if c.BytesIn != 48210 || c.BytesOut != 192400 {
		t.Fatalf("unexpected counters: %+v", c)
	}
}

func TestProbeInternet(t *testing.T) {
	m := NewManager()

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<HTML><HEAD><TITLE>Success</TITLE></HEAD><BODY>Success</BODY></HTML>"))
	}))
	defer okSrv.Close()

	online, captive, _ := m.ProbeInternet(context.Background(), okSrv.URL)
	if !online || captive {
		t.Fatalf("expected online=true captive=false, got online=%v captive=%v", online, captive)
	}

	portalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://wifi.airline.example/login", http.StatusFound)
	}))
	defer portalSrv.Close()

	online, captive, _ = m.ProbeInternet(context.Background(), portalSrv.URL)
	if online || !captive {
		t.Fatalf("expected online=false captive=true, got online=%v captive=%v", online, captive)
	}
}

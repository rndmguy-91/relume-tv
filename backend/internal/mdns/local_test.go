package mdns

import (
	"io"
	"log/slog"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/miekg/dns"
	"github.com/trick77/relume-tv/internal/config"
)

func TestNormalizeUIHostname(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"", ""}, {"relume-tv.local", "relume-tv.local"},
		{" Relume-TV.LOCAL. ", "relume-tv.local"}, {"living-room-2.local", "living-room-2.local"},
	} {
		got, err := NormalizeUIHostname(tt.input)
		if err != nil || got != tt.want {
			t.Errorf("%q: %q, %v", tt.input, got, err)
		}
	}
	for _, input := range []string{"relume-tv", "local", ".local", "-tv.local", "tv-.local", "a.b.local", "a_b.local", "http://tv.local", "tv.local:33100", "tv.example.com", strings.Repeat("a", 64) + ".local"} {
		if _, err := NormalizeUIHostname(input); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestBrowserZoneAnswersWebNameWithoutChangingHueIdentity(t *testing.T) {
	a := New(config.Identity{Serial: "2c4d54ea2832"}, "192.0.2.10", 80, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.UIHostname = "relume-tv.local"
	ip := net.ParseIP(a.advIP)
	hue, err := newService(a.serviceSpec(), ip, a.port)
	if err != nil {
		t.Fatal(err)
	}
	zone, err := a.zone(hue, ip)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"relume-tv.local.", "ReLuMe-TV.LOCAL."} {
		for _, qt := range []uint16{dns.TypeA, dns.TypeANY} {
			records := zone.Records(dns.Question{Name: name, Qtype: qt, Qclass: dns.ClassINET})
			if len(records) != 1 {
				t.Fatalf("%s type %d: %v", name, qt, records)
			}
			a, ok := records[0].(*dns.A)
			if !ok || !a.A.Equal(ip) || a.Hdr.Name != "relume-tv.local." {
				t.Fatalf("wrong A record: %v", records)
			}
		}
	}
	for _, q := range []dns.Question{
		{Name: "_hue._tcp.local.", Qtype: dns.TypePTR},
		{Name: `Philips\ Hue\ -\ EA2832._hue._tcp.local.`, Qtype: dns.TypeSRV},
		{Name: "2c4d54ea2832.local.", Qtype: dns.TypeA},
	} {
		if got, want := zone.Records(q), hue.Records(q); !reflect.DeepEqual(got, want) {
			t.Fatalf("Hue answer changed: %v vs %v", got, want)
		}
	}
	web := zone.Records(dns.Question{Name: "_http._tcp.local.", Qtype: dns.TypePTR})
	var found bool
	for _, rr := range web {
		if srv, ok := rr.(*dns.SRV); ok && srv.Target == "relume-tv.local." && srv.Port == 80 {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing browser service target: %v", web)
	}
	if got := zone.Records(dns.Question{Name: "unrelated.local.", Qtype: dns.TypeA}); len(got) != 0 {
		t.Fatalf("answered unrelated name: %v", got)
	}
	if got := zone.Records(dns.Question{Name: "relume-tv.local.", Qtype: dns.TypeAAAA}); len(got) != 0 {
		t.Fatalf("published unexpected IPv6: %v", got)
	}
	a.UIHostname = ""
	disabled, err := a.zone(hue, ip)
	if err != nil || disabled != hue {
		t.Fatal("disabled web name changed the Hue zone")
	}
}

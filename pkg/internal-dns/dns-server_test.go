package internaldns

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"

	"github.com/miekg/dns"
	"github.com/takara9/marmot/pkg/marmotd"
)

type testDNSResponseWriter struct {
	msg *dns.Msg
}

func (w *testDNSResponseWriter) LocalAddr() net.Addr { return &net.UDPAddr{} }
func (w *testDNSResponseWriter) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
}
func (w *testDNSResponseWriter) WriteMsg(msg *dns.Msg) error   { w.msg = msg; return nil }
func (w *testDNSResponseWriter) Write(buf []byte) (int, error) { return len(buf), nil }
func (w *testDNSResponseWriter) Close() error                  { return nil }
func (w *testDNSResponseWriter) TsigStatus() error             { return nil }
func (w *testDNSResponseWriter) TsigTimersOnly(bool)           {}
func (w *testDNSResponseWriter) Hijack()                       {}

type stubAddr struct {
	network string
	addr    string
}

func (a stubAddr) Network() string { return a.network }

func (a stubAddr) String() string { return a.addr }

func TestDecodeDNSRecordIP(t *testing.T) {
	tests := []struct {
		name    string
		raw     []byte
		wantIP  net.IP
		wantStr string
		wantErr error
	}{
		{
			name:    "valid IPv4 JSON",
			raw:     []byte(`"192.168.100.2"`),
			wantIP:  net.ParseIP("192.168.100.2"),
			wantStr: "192.168.100.2",
		},
		{
			name:    "valid IPv6 JSON",
			raw:     []byte(`"2001:db8::10"`),
			wantIP:  net.ParseIP("2001:db8::10"),
			wantStr: "2001:db8::10",
		},
		{
			name:    "invalid JSON",
			raw:     []byte(`192.168.100.2`),
			wantErr: errors.New("json decode error"),
		},
		{
			name:    "invalid IP string",
			raw:     []byte(`"not-an-ip"`),
			wantStr: "not-an-ip",
			wantErr: errInvalidDNSRecordIP,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotIP, gotStr, err := decodeDNSRecordIP(tt.raw)

			if tt.wantErr == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.wantErr != nil {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if errors.Is(tt.wantErr, errInvalidDNSRecordIP) {
					if !errors.Is(err, errInvalidDNSRecordIP) {
						t.Fatalf("expected errInvalidDNSRecordIP, got: %v", err)
					}
				} else {
					if errors.Is(err, errInvalidDNSRecordIP) {
						t.Fatalf("unexpected errInvalidDNSRecordIP")
					}
				}
			}

			if tt.wantStr != gotStr {
				t.Fatalf("decoded string mismatch: want=%q got=%q", tt.wantStr, gotStr)
			}

			if tt.wantIP == nil && gotIP != nil {
				t.Fatalf("expected nil IP, got %v", gotIP)
			}
			if tt.wantIP != nil && !tt.wantIP.Equal(gotIP) {
				t.Fatalf("IP mismatch: want=%v got=%v", tt.wantIP, gotIP)
			}
		})
	}
}

func TestDomainToMarmotPath(t *testing.T) {
	tests := []struct {
		domain string
		want   string
	}{
		{domain: "vm1.test-net-1.", want: "/marmot/dns/test-net-1/vm1"},
		{domain: "api.example.local", want: "/marmot/dns/local/example/api"},
	}

	for _, tt := range tests {
		t.Run(tt.domain, func(t *testing.T) {
			got := DomainToMarmotPath(tt.domain)
			if got != tt.want {
				t.Fatalf("path mismatch: want=%q got=%q", tt.want, got)
			}
		})
	}
}

func TestDomainToMarmotPaths(t *testing.T) {
	tests := []struct {
		domain string
		want   []string
	}{
		{
			domain: "vm1.test-net-1.",
			want:   []string{"/marmot/dns/test-net-1/vm1"},
		},
		{
			domain: "server1.host-bridge.marmot1.labo.local",
			want: []string{
				"/marmot/dns/local/labo/marmot1/host-bridge/server1",
				"/marmot/dns/host-bridge/server1",
			},
		},
		{
			domain: "SeRvEr1.HoSt-BrIdGe.HV1.LaBo.LoCaL.",
			want: []string{
				"/marmot/dns/local/labo/hv1/host-bridge/server1",
				"/marmot/dns/LoCaL/LaBo/HV1/HoSt-BrIdGe/SeRvEr1",
				"/marmot/dns/host-bridge/server1",
				"/marmot/dns/HoSt-BrIdGe/SeRvEr1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.domain, func(t *testing.T) {
			got := DomainToMarmotPaths(tt.domain)
			if len(got) != len(tt.want) {
				t.Fatalf("candidate count mismatch: want=%d got=%d (%v)", len(tt.want), len(got), got)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("candidate mismatch at %d: want=%q got=%q", i, tt.want[i], got[i])
				}
			}
		})
	}
}

func TestHandleRequestMixedCaseRegisteredName(t *testing.T) {
	const qname = "SeRvEr1.HoSt-BrIdGe.HV1.LaBo.LoCaL."
	const expectedKey = "/marmot/dns/local/labo/hv1/host-bridge/server1"

	c := &controller{
		domain: "labo.local",
		lookupDNSRecord: func(_ context.Context, key string) ([]byte, bool, error) {
			if key == expectedKey {
				return []byte(`"192.0.2.10"`), true, nil
			}
			return nil, false, nil
		},
	}
	request := new(dns.Msg)
	request.SetQuestion(qname, dns.TypeA)
	writer := &testDNSResponseWriter{}

	c.handleRequest(writer, request)

	if writer.msg == nil {
		t.Fatal("expected a DNS response")
	}
	if writer.msg.Rcode != dns.RcodeSuccess {
		t.Fatalf("response code = %d, want %d", writer.msg.Rcode, dns.RcodeSuccess)
	}
	if len(writer.msg.Answer) != 1 {
		t.Fatalf("answer count = %d, want 1", len(writer.msg.Answer))
	}
	if got := writer.msg.Answer[0].Header().Name; got != qname {
		t.Fatalf("answer name = %q, want original query name %q", got, qname)
	}
	a, ok := writer.msg.Answer[0].(*dns.A)
	if !ok || !a.A.Equal(net.ParseIP("192.0.2.10")) {
		t.Fatalf("answer = %v, want A 192.0.2.10", writer.msg.Answer[0])
	}
}

func TestHandleRequestKeepsForwardedReplyCompressed(t *testing.T) {
	const qname = "host.example.test."

	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start test upstream listener: %v", err)
	}
	upstream := &dns.Server{PacketConn: conn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Compress = true
		for i := range 20 {
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: qname, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
				A:   net.IPv4(192, 0, 2, byte(i)),
			})
		}
		_ = w.WriteMsg(m)
	})}
	go func() { _ = upstream.ActivateAndServe() }()
	defer func() { _ = conn.Close() }()

	c := &controller{
		Upstream: conn.LocalAddr().String(),
		client:   &dns.Client{},
		lookupDNSRecord: func(context.Context, string) ([]byte, bool, error) {
			return nil, false, nil
		},
	}
	request := new(dns.Msg)
	request.SetQuestion(qname, dns.TypeA)
	writer := &testDNSResponseWriter{}

	c.handleRequest(writer, request)

	if writer.msg == nil || len(writer.msg.Answer) != 20 {
		t.Fatalf("response = %v, want 20 answers", writer.msg)
	}
	packed, err := writer.msg.Pack()
	if err != nil {
		t.Fatalf("failed to pack response: %v", err)
	}
	if len(packed) > dns.MinMsgSize {
		t.Fatalf("response size = %d, want <= %d", len(packed), dns.MinMsgSize)
	}
}

func TestShouldForwardUpstream(t *testing.T) {
	tests := []struct {
		name string
		addr net.Addr
		want bool
	}{
		{
			name: "loopback IPv4",
			addr: &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 53000},
			want: true,
		},
		{
			name: "loopback IPv6",
			addr: &net.UDPAddr{IP: net.ParseIP("::1"), Port: 53000},
			want: true,
		},
		{
			name: "non loopback IPv4",
			addr: &net.UDPAddr{IP: net.ParseIP("192.168.1.10"), Port: 53000},
			want: false,
		},
		{
			name: "malformed addr string",
			addr: stubAddr{network: "udp", addr: "bad-addr"},
			want: false,
		},
		{
			name: "nil addr",
			addr: nil,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := shouldForwardUpstream(tt.addr, nil)
			if got != tt.want {
				t.Fatalf("forward mismatch: want=%v got=%v", tt.want, got)
			}
		})
	}
}

func TestShouldForwardUpstreamWithAllowlist(t *testing.T) {
	allowed := []netip.Prefix{
		netip.MustParsePrefix("192.168.1.0/24"),
		netip.MustParsePrefix("fd00::/64"),
	}

	tests := []struct {
		name string
		addr net.Addr
		want bool
	}{
		{
			name: "allowed IPv4",
			addr: &net.UDPAddr{IP: net.ParseIP("192.168.1.10"), Port: 53000},
			want: true,
		},
		{
			name: "allowed IPv6 ula",
			addr: &net.UDPAddr{IP: net.ParseIP("fd00::10"), Port: 53000},
			want: true,
		},
		{
			name: "not listed private IPv4",
			addr: &net.UDPAddr{IP: net.ParseIP("10.0.0.10"), Port: 53000},
			want: false,
		},
		{
			name: "not listed link local IPv4",
			addr: &net.UDPAddr{IP: net.ParseIP("169.254.10.20"), Port: 53000},
			want: false,
		},
		{
			name: "public IPv4",
			addr: &net.UDPAddr{IP: net.ParseIP("8.8.8.8"), Port: 53000},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := shouldForwardUpstream(tt.addr, allowed)
			if got != tt.want {
				t.Fatalf("forward mismatch: want=%v got=%v", tt.want, got)
			}
		})
	}
}

func TestParseAllowedUpstreamCIDRs(t *testing.T) {
	tests := []struct {
		name    string
		cidrs   []string
		want    []netip.Prefix
		wantErr bool
	}{
		{
			name:  "valid list",
			cidrs: []string{"192.168.1.12/24", "fd00::1/64"},
			want: []netip.Prefix{
				netip.MustParsePrefix("192.168.1.0/24"),
				netip.MustParsePrefix("fd00::/64"),
			},
		},
		{
			name:    "invalid cidr",
			cidrs:   []string{"not-a-cidr"},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseAllowedUpstreamCIDRs(tt.cidrs)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("prefix count mismatch: want=%d got=%d", len(tt.want), len(got))
			}
			for index := range tt.want {
				if got[index] != tt.want[index] {
					t.Fatalf("prefix mismatch at %d: want=%s got=%s", index, tt.want[index], got[index])
				}
			}
		})
	}
}

func TestIsInOwnDomain(t *testing.T) {
	tests := []struct {
		name   string
		qname  string
		domain string
		want   bool
	}{
		{name: "subdomain host", qname: "vm1.labo.local.", domain: "labo.local", want: true},
		{name: "multi level", qname: "svc.ns.cluster.hv0.labo.local.", domain: "labo.local", want: true},
		{name: "domain itself", qname: "labo.local.", domain: "labo.local", want: true},
		{name: "case insensitive", qname: "VM1.Labo.Local.", domain: "labo.local.", want: true},
		{name: "other domain", qname: "www.example.com.", domain: "labo.local", want: false},
		{name: "suffix without label boundary", qname: "xlabo.local.", domain: "labo.local", want: false},
		{name: "domain unset", qname: "vm1.labo.local.", domain: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isInOwnDomain(tt.qname, tt.domain); got != tt.want {
				t.Fatalf("isInOwnDomain(%q, %q) = %v, want %v", tt.qname, tt.domain, got, tt.want)
			}
		})
	}
}

func TestParseDNSUpstreamAllowCIDRs(t *testing.T) {
	tests := []struct {
		name        string
		listenAddr  string
		mgmtCIDR    string
		clientIP    string
		mgmtAllowed bool
	}{
		{name: "wildcard listener allows management network", listenAddr: "0.0.0.0:53", clientIP: "10.245.0.10", mgmtAllowed: true},
		{name: "wildcard listener allows configured management network", listenAddr: "0.0.0.0:53", mgmtCIDR: "10.246.0.0/16", clientIP: "10.246.0.10", mgmtAllowed: true},
		{name: "specific listener does not allow management network", listenAddr: "127.0.0.1:53", clientIP: "10.245.0.10"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &marmotd.MarmotdConfig{}
			cfg.DNSListenAddr = tt.listenAddr
			cfg.ManagementNetworkCIDR = tt.mgmtCIDR
			allowed, err := parseDNSUpstreamAllowCIDRs(cfg)
			if err != nil {
				t.Fatalf("parseDNSUpstreamAllowCIDRs() error = %v", err)
			}
			addr := &net.UDPAddr{IP: net.ParseIP(tt.clientIP), Port: 53000}
			if got := shouldForwardUpstream(addr, allowed); got != tt.mgmtAllowed {
				t.Fatalf("shouldForwardUpstream() = %v, want %v", got, tt.mgmtAllowed)
			}
		})
	}
}

package marmotd

import (
	"net"
	"testing"
	"time"
)

// startUDPEchoUpstreamForTest は、受信したクエリに関わらず常に固定レスポンスを返す
// テスト用のダミー上位DNSサーバーを起動する。
func startUDPEchoUpstreamForTest(t *testing.T, response []byte) (addr string, closeFn func()) {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start test upstream listener: %v", err)
	}
	go func() {
		buf := make([]byte, managementDNSForwarderBufferSize)
		for {
			_, clientAddr, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			if _, err := conn.WriteTo(response, clientAddr); err != nil {
				return
			}
		}
	}()
	return conn.LocalAddr().String(), func() { _ = conn.Close() }
}

func TestStartUDPDNSForwarder_RelaysQueryAndResponse(t *testing.T) {
	wantResponse := []byte("fake-dns-response")
	upstreamAddr, closeUpstream := startUDPEchoUpstreamForTest(t, wantResponse)
	defer closeUpstream()

	forwarderConn, err := startUDPDNSForwarder("127.0.0.1:0", upstreamAddr)
	if err != nil {
		t.Fatalf("startUDPDNSForwarder() error = %v", err)
	}
	defer func() { _ = forwarderConn.Close() }()

	client, err := net.Dial("udp", forwarderConn.LocalAddr().String())
	if err != nil {
		t.Fatalf("failed to dial forwarder: %v", err)
	}
	defer func() { _ = client.Close() }()

	if _, err := client.Write([]byte("fake-dns-query")); err != nil {
		t.Fatalf("failed to send query: %v", err)
	}

	if err := client.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("failed to set read deadline: %v", err)
	}
	buf := make([]byte, managementDNSForwarderBufferSize)
	n, err := client.Read(buf)
	if err != nil {
		t.Fatalf("failed to read relayed response: %v", err)
	}
	if string(buf[:n]) != string(wantResponse) {
		t.Fatalf("relayed response = %q, want %q", buf[:n], wantResponse)
	}
}

func TestStartUDPDNSForwarder_RelaysResponseSlowerThanInternalDNSUpstreamTimeout(t *testing.T) {
	upstream, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to start test upstream listener: %v", err)
	}
	defer func() { _ = upstream.Close() }()
	go func() {
		buf := make([]byte, managementDNSForwarderBufferSize)
		_, addr, err := upstream.ReadFrom(buf)
		if err != nil {
			return
		}
		// internal-dnsが外部DNS待ち(5秒)の後に応答するケース
		time.Sleep(5200 * time.Millisecond)
		_, _ = upstream.WriteTo([]byte("late-response"), addr)
	}()

	forwarderConn, err := startUDPDNSForwarder("127.0.0.1:0", upstream.LocalAddr().String())
	if err != nil {
		t.Fatalf("startUDPDNSForwarder() error = %v", err)
	}
	defer func() { _ = forwarderConn.Close() }()

	client, err := net.Dial("udp", forwarderConn.LocalAddr().String())
	if err != nil {
		t.Fatalf("failed to dial forwarder: %v", err)
	}
	defer func() { _ = client.Close() }()

	if _, err := client.Write([]byte("fake-dns-query")); err != nil {
		t.Fatalf("failed to send query: %v", err)
	}
	if err := client.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatalf("failed to set read deadline: %v", err)
	}
	buf := make([]byte, managementDNSForwarderBufferSize)
	n, err := client.Read(buf)
	if err != nil {
		t.Fatalf("failed to read relayed response: %v", err)
	}
	if string(buf[:n]) != "late-response" {
		t.Fatalf("relayed response = %q, want %q", buf[:n], "late-response")
	}
}

func TestStartUDPDNSForwarder_InvalidListenAddrReturnsError(t *testing.T) {
	if _, err := startUDPDNSForwarder("not-a-valid-addr", "127.0.0.1:53"); err == nil {
		t.Fatal("startUDPDNSForwarder() error = nil, want error for invalid listen address")
	}
}

func TestEnsureManagementDNSForwarder_EmptyDNSListenAddrReturnsError(t *testing.T) {
	cfg := &MarmotdConfig{}
	if err := EnsureManagementDNSForwarder(cfg); err == nil {
		t.Fatal("EnsureManagementDNSForwarder() error = nil, want error for empty dns_listen_addr")
	}
}

func TestIsWildcardDNSListenAddr(t *testing.T) {
	tests := []struct {
		addr string
		want bool
	}{
		{addr: "0.0.0.0:53", want: true},
		{addr: "[::]:53", want: true},
		{addr: ":53", want: true},
		{addr: "127.0.0.1:53", want: false},
		{addr: "192.168.1.10:53", want: false},
		{addr: "invalid", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.addr, func(t *testing.T) {
			if got := isWildcardDNSListenAddr(tt.addr); got != tt.want {
				t.Fatalf("isWildcardDNSListenAddr(%q) = %v, want %v", tt.addr, got, tt.want)
			}
		})
	}
}

func TestStopManagementDNSForwarder_ClosesListenerAndIsIdempotent(t *testing.T) {
	conn, err := startUDPDNSForwarder("127.0.0.1:0", "127.0.0.1:9")
	if err != nil {
		t.Fatalf("startUDPDNSForwarder() error = %v", err)
	}
	listenAddr := conn.LocalAddr().String()

	managementDNSForwarderMu.Lock()
	orig := managementDNSForwarderConn
	managementDNSForwarderConn = conn
	managementDNSForwarderMu.Unlock()
	t.Cleanup(func() {
		managementDNSForwarderMu.Lock()
		managementDNSForwarderConn = orig
		managementDNSForwarderMu.Unlock()
	})

	StopManagementDNSForwarder()

	managementDNSForwarderMu.Lock()
	stopped := managementDNSForwarderConn == nil
	managementDNSForwarderMu.Unlock()
	if !stopped {
		t.Fatal("managementDNSForwarderConn is not nil after StopManagementDNSForwarder()")
	}

	rebound, err := net.ListenPacket("udp", listenAddr)
	if err != nil {
		t.Fatalf("listen address %s was not released: %v", listenAddr, err)
	}
	_ = rebound.Close()

	StopManagementDNSForwarder()
}

func TestManagementNetworkNameserversFromConfig_ReturnsMgmtHostAddress(t *testing.T) {
	ns := managementNetworkNameserversFromConfig()
	if ns == nil || ns.Addresses == nil {
		t.Fatal("managementNetworkNameserversFromConfig() = nil, want one address")
	}
	addrs := *ns.Addresses
	if len(addrs) != 1 || addrs[0] != "10.245.0.1" {
		t.Fatalf("addresses = %v, want [10.245.0.1]", addrs)
	}
}

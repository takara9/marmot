package internaldns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/miekg/dns"
	"github.com/takara9/marmot/pkg/db"
	"github.com/takara9/marmot/pkg/marmotd"
)

var errInvalidDNSRecordIP = errors.New("invalid IP address in DNS record")

type controller struct {
	db                   *db.Database
	marmot               *marmotd.Marmot
	server               *dns.Server // サーバーインスタンスを保持
	etcdUrl              string
	client               *dns.Client
	Upstream             string // 外部DNSサーバーのアドレス (例: "
	allowedUpstreamCIDRs []netip.Prefix
	domain               string // 自己ドメイン (例: "labo.local")
	lookupDNSRecord      func(context.Context, string) ([]byte, bool, error)
	stopped              chan struct{} // シャットダウン完了時にクローズされる
}

// Done は DNS サーバーの停止完了を通知するチャネルを返します。
func (c *controller) Done() <-chan struct{} {
	return c.stopped
}

// StartInternalDNSServer はサーバーを非同期で開始し、制御構造体を返します。
// cfg に nil を渡した場合はデフォルト設定が使用されます。
func StartInternalDNSServer(ctx context.Context, node string, etcdUrl string, cfg *marmotd.MarmotdConfig) (*controller, error) {
	if cfg == nil {
		loaded, err := marmotd.LoadEffectiveConfig(marmotd.DefaultConfigPath, node)
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
		for _, w := range loaded.Warnings {
			slog.Warn("Cluster config", "warning", w)
		}
		cfg = loaded.Config
	}

	allowedUpstreamCIDRs, err := parseDNSUpstreamAllowCIDRs(cfg)
	if err != nil {
		return nil, fmt.Errorf("parse dns upstream allowlist: %w", err)
	}

	m, err := marmotd.NewMarmot(node, etcdUrl)
	if err != nil {
		slog.Error("Failed to create marmot instance", "err", err)
		return nil, fmt.Errorf("marmot init: %w", err)
	}

	c := &controller{
		marmot:               m,
		db:                   m.Db,
		etcdUrl:              etcdUrl,
		Upstream:             cfg.DNSUpstream,
		domain:               cfg.Domain,
		client:               &dns.Client{Timeout: 5 * time.Second},
		allowedUpstreamCIDRs: allowedUpstreamCIDRs,
		stopped:              make(chan struct{}),
	}

	// DNSサーバーの実体を作成
	mux := dns.NewServeMux()
	mux.HandleFunc(".", c.handleRequest)
	c.server = &dns.Server{
		Addr:    cfg.DNSListenAddr,
		Net:     "udp",
		Handler: mux,
	}

	if err := c.startServer(); err != nil {
		return nil, fmt.Errorf("start dns server: %w", err)
	}

	// Graceful Shutdown 用の監視ゴルーチン
	go func() {
		defer close(c.stopped)
		<-ctx.Done() // 外部（main等）からの終了通知を待機
		slog.Debug("DNSサーバーのシャットダウンを開始します...")

		// シャットダウンに猶予（タイムアウト）を持たせる
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := c.server.ShutdownContext(shutCtx); err != nil {
			slog.Error("DNSサーバーの強制終了", "err", err)
		}
		slog.Debug("DNSサーバーが正常に停止しました")
	}()

	return c, nil
}

func parseDNSUpstreamAllowCIDRs(cfg *marmotd.MarmotdConfig) ([]netip.Prefix, error) {
	cidrs := append([]string(nil), cfg.DNSUpstreamAllowCIDRs...)
	if isWildcardDNSListenAddr(cfg.DNSListenAddr) {
		cidrs = append(cidrs, cfg.ManagementCIDR())
	} else if host, _, err := net.SplitHostPort(cfg.DNSListenAddr); err == nil {
		// mgmt DNSフォワーダーは dns_listen_addr のホストIPから上位へ転送するため、その/32を許可する
		if ip, err := netip.ParseAddr(host); err == nil {
			cidrs = append(cidrs, netip.PrefixFrom(ip, ip.BitLen()).String())
		}
	}
	return parseAllowedUpstreamCIDRs(cidrs)
}

func isWildcardDNSListenAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsUnspecified()
}

func (c *controller) startServer() error {
	packetConn, err := net.ListenPacket("udp", c.server.Addr)
	if err != nil {
		return err
	}
	c.server.PacketConn = packetConn

	go c.dnsServer()
	return nil
}

func (c *controller) dnsServer() {
	slog.Debug("DNSサーバーのリスナーを開始します", "addr", c.server.Addr)

	// ActivateAndServe は PacketConn を使って終了するまでここでブロックされる
	if err := c.server.ActivateAndServe(); err != nil {
		// Shutdown による正常終了以外の場合にログを出す
		slog.Error("DNSサーバーが予期せず停止しました", "err", err)
	}
}

func (c *controller) handleRequest(w dns.ResponseWriter, r *dns.Msg) {
	if len(r.Question) == 0 {
		slog.Error("Request Handler Error")
		dns.HandleFailed(w, r)
		return
	}

	q := r.Question[0]
	lookupKeys := DomainToMarmotPaths(q.Name)

	// etcd から IP アドレスを取得
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	foundInEtcd := false
	lookupDNSRecord := c.lookupDNSRecord
	if lookupDNSRecord == nil {
		lookupDNSRecord = func(ctx context.Context, key string) ([]byte, bool, error) {
			resp, err := c.db.Cli.Get(ctx, key)
			if err != nil {
				return nil, false, err
			}
			if len(resp.Kvs) == 0 {
				return nil, false, nil
			}
			return resp.Kvs[0].Value, true, nil
		}
	}
	for _, etcdKey := range lookupKeys {
		value, found, err := lookupDNSRecord(ctx, etcdKey)
		if err != nil {
			slog.Error("検索の失敗 Failed to query etcd", "err", err)
			dns.HandleFailed(w, r)
			return
		}

		if !found {
			continue
		}

		ip, ipStr, err := decodeDNSRecordIP(value)
		if err != nil {
			slog.Error("Failed to decode DNS record", "err", err, "key", etcdKey)
			dns.HandleFailed(w, r)
			return
		}

		foundInEtcd = true

		if ip != nil && (q.Qtype == dns.TypeA || q.Qtype == dns.TypeANY) {
			slog.Info("Resolved from etcd", "name", q.Name[:len(q.Name)-1], "ip", ipStr)
			m := new(dns.Msg)
			m.SetReply(r)
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 300},
				A:   ip,
			})
			_ = w.WriteMsg(m)
			return
		}
	}

	// marmot管理下のホストだがAレコード以外(AAAA等)の問い合わせはNODATAで即答し、
	// 上位DNSへ再転送してforwardループになるのを防ぐ
	if foundInEtcd {
		m := new(dns.Msg)
		m.SetReply(r)
		_ = w.WriteMsg(m)
		return
	}

	// 自己ドメイン配下で etcd に無い名前は、上位DNSがこのドメインを marmot へ
	// 転送し返す構成で転送ループになるため、転送せず NXDOMAIN で即答する
	if isInOwnDomain(q.Name, c.domain) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Rcode = dns.RcodeNameError
		_ = w.WriteMsg(m)
		return
	}

	// etcd にない場合は外部へ転送
	if !shouldForwardUpstream(w.RemoteAddr(), c.allowedUpstreamCIDRs) {
		m := new(dns.Msg)
		m.SetReply(r)
		m.Rcode = dns.RcodeRefused
		_ = w.WriteMsg(m)
		return
	}

	slog.Debug("Not found in etcd, forwarding", "q.Name", q.Name)
	reply, _, err := c.client.Exchange(r, c.Upstream)
	if err != nil {
		dns.HandleFailed(w, r)
		slog.Warn("Failed to resolve IP address by forwarding external DNS server", "q.Name", q.Name, "err", err)
		return
	}
	// 受信した応答は圧縮指定が落ちており、そのまま送るとクライアントの受信上限を超えることがある
	reply.Compress = true
	if err := w.WriteMsg(reply); err != nil {
		slog.Warn("Failed to send DNS response", "q.Name", q.Name, "client", w.RemoteAddr(), "err", err)
	}
}

// isInOwnDomain は qname が自己ドメイン(domain)自身またはその配下かを返す。
// domain が空の場合は常に false。
func isInOwnDomain(qname, domain string) bool {
	domain = strings.ToLower(strings.Trim(strings.TrimSpace(domain), "."))
	if domain == "" {
		return false
	}
	name := strings.ToLower(strings.TrimSuffix(qname, "."))
	return name == domain || strings.HasSuffix(name, "."+domain)
}

func decodeDNSRecordIP(raw []byte) (net.IP, string, error) {
	var ipStr string
	if err := json.Unmarshal(raw, &ipStr); err != nil {
		return nil, "", err
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return nil, ipStr, errInvalidDNSRecordIP
	}
	return ip, ipStr, nil
}

func parseAllowedUpstreamCIDRs(cidrs []string) ([]netip.Prefix, error) {
	if len(cidrs) == 0 {
		return nil, nil
	}

	allowed := make([]netip.Prefix, 0, len(cidrs))
	for _, cidr := range cidrs {
		prefix, err := netip.ParsePrefix(cidr)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", cidr, err)
		}
		allowed = append(allowed, prefix.Masked())
	}

	return allowed, nil
}

func shouldForwardUpstream(remoteAddr net.Addr, allowedCIDRs []netip.Prefix) bool {
	if remoteAddr == nil {
		return false
	}

	host, _, err := net.SplitHostPort(remoteAddr.String())
	if err != nil {
		host = remoteAddr.String()
	}

	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}

	if addr.IsLoopback() {
		return true
	}

	for _, prefix := range allowedCIDRs {
		if prefix.Contains(addr) {
			return true
		}
	}

	return false
}

// DomainToMarmotPath はドメイン名を /marmot/dns/ 形式のパスに変換します
func DomainToMarmotPath(domain string) string {
	parts := splitDomainLabels(domain)
	for i := range parts {
		parts[i] = strings.ToLower(parts[i])
	}
	return domainLabelsToMarmotPath(parts)
}

func domainLabelsToMarmotPath(parts []string) string {
	parts = append([]string(nil), parts...)
	// スライスの要素を逆順に入れ替え
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}

	// プレフィックス を先頭につけて結合
	return db.InternalDNSPrefix + "/" + strings.Join(parts, "/")
}

// DomainToMarmotPaths は問い合わせドメインから探索候補キーを返す。
// 1) 完全修飾名を逆順化したキー
// 2) host.network 形式へのフォールバックキー
func DomainToMarmotPaths(domain string) []string {
	parts := splitDomainLabels(domain)
	normalizedParts := append([]string(nil), parts...)
	for i := range normalizedParts {
		normalizedParts[i] = strings.ToLower(normalizedParts[i])
	}

	paths := make([]string, 0, 4)
	appendUnique := func(path string) {
		for _, existing := range paths {
			if existing == path {
				return
			}
		}
		paths = append(paths, path)
	}
	appendUnique(domainLabelsToMarmotPath(normalizedParts))
	appendUnique(domainLabelsToMarmotPath(parts))
	if len(normalizedParts) >= 2 {
		appendUnique(db.InternalDNSPrefix + "/" + normalizedParts[1] + "/" + normalizedParts[0])
	}
	if len(parts) >= 2 {
		appendUnique(db.InternalDNSPrefix + "/" + parts[1] + "/" + parts[0])
	}

	return paths
}

func splitDomainLabels(domain string) []string {
	domain = strings.TrimSuffix(domain, ".")
	parts := strings.Split(domain, ".")

	filtered := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		filtered = append(filtered, p)
	}

	return filtered
}

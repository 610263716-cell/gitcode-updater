package netutil

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"
)

var fallbackDNSServers = []string{
	"223.5.5.5:53",    // AliDNS (domestic)
	"119.29.29.29:53", // DNSPod (domestic)
}

// NewTransport builds a resilient HTTP transport that honors Windows WinINET system proxy
// settings, enables HTTP/2 connection pooling, and falls back to domestic public DNS
// resolvers when the OS resolver fails with "no such host".
func NewTransport() *http.Transport {
	baseDialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}

	return &http.Transport{
		Proxy:               systemProxyURL,
		DialContext:         resilientDialContext(baseDialer),
		MaxIdleConns:        32,
		MaxIdleConnsPerHost: 16,
		MaxConnsPerHost:     16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 12 * time.Second,
		ForceAttemptHTTP2:   true,
	}
}

// NewHTTPClient creates an HTTP client using the resilient transport and specified timeout.
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: NewTransport(),
	}
}

func resilientDialContext(base *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := base.DialContext(ctx, network, addr)
		if err == nil {
			return conn, nil
		}
		if !isDNSError(err) {
			return nil, err
		}

		host, port, splitErr := net.SplitHostPort(addr)
		if splitErr != nil || net.ParseIP(host) != nil {
			return nil, err
		}

		for _, dnsAddr := range fallbackDNSServers {
			ips, resolveErr := lookupWithServer(ctx, host, dnsAddr)
			if resolveErr != nil || len(ips) == 0 {
				continue
			}
			for _, ip := range ips {
				if c, dErr := base.DialContext(ctx, network, net.JoinHostPort(ip, port)); dErr == nil {
					return c, nil
				}
			}
		}
		return nil, err
	}
}

func isDNSError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such host") ||
		strings.Contains(msg, "lookup ") ||
		strings.Contains(msg, "temporary failure in name resolution")
}

func lookupWithServer(ctx context.Context, host, dnsServer string) ([]string, error) {
	r := &net.Resolver{
		PreferGo: true,
		Dial: func(dCtx context.Context, network, _ string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 4 * time.Second}
			return d.DialContext(dCtx, "udp", dnsServer)
		},
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return r.LookupHost(lookupCtx, host)
}

// FriendlyNetError converts verbose Go net/http errors into concise Chinese messages
// without leaking raw internal URLs into the desktop UI.
func FriendlyNetError(err error) string {
	if err == nil {
		return ""
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "no such host"), strings.Contains(low, "lookup "):
		return "域名解析失败（请检查网络/代理设置后重试，或点击手动下载）"
	case strings.Contains(low, "timeout"), strings.Contains(low, "deadline exceeded"):
		return "连接超时（请稍后重试或点击手动下载）"
	case strings.Contains(low, "connection refused"), strings.Contains(low, "proxyconnect"):
		return "无法连接到代理或目标服务器（请检查系统代理设置）"
	case strings.Contains(low, "tls"), strings.Contains(low, "x509"):
		return "HTTPS 安全连接校验失败（请检查系统时间或网络代理）"
	default:
		return "网络连接异常，请重试或点击手动下载"
	}
}

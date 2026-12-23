package netutil

import (
	"errors"
	"strings"
	"testing"
)

func TestFriendlyNetErrorHidesRawURL(t *testing.T) {
	rawErr := errors.New(`Get "https://gitcode.com/owner/repo/releases/download/v1.0.0/app.zip": dial tcp: lookup gitcode.com: no such host`)
	msg := FriendlyNetError(rawErr)
	if strings.Contains(msg, "gitcode.com") || strings.Contains(msg, "https://") {
		t.Fatalf("FriendlyNetError leaked raw URL: %s", msg)
	}
	if !strings.Contains(msg, "域名解析失败") {
		t.Fatalf("expected DNS hint, got: %s", msg)
	}

	enMsg := FriendlyNetErrorLang(rawErr, "en")
	if strings.Contains(enMsg, "gitcode.com") || strings.Contains(enMsg, "https://") {
		t.Fatalf("FriendlyNetErrorLang(en) leaked raw URL: %s", enMsg)
	}
	if !strings.Contains(enMsg, "DNS lookup failed") {
		t.Fatalf("expected English DNS hint, got: %s", enMsg)
	}
}

func TestFallbackDNSIncludesDomesticAndGlobal(t *testing.T) {
	servers := fallbackDNSOrder()
	if len(servers) != 4 {
		t.Fatalf("expected 4 fallback DNS servers, got %d: %v", len(servers), servers)
	}
	joined := strings.Join(servers, ",")
	for _, want := range []string{"223.5.5.5:53", "119.29.29.29:53", "1.1.1.1:53", "8.8.8.8:53"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing DNS server %s in %v", want, servers)
		}
	}
}

func TestPickProxyForScheme(t *testing.T) {
	if got := pickProxyForScheme("127.0.0.1:7890", "https"); got != "127.0.0.1:7890" {
		t.Fatalf("plain proxy mismatch: %q", got)
	}
	if got := pickProxyForScheme("http=127.0.0.1:7890;https=127.0.0.1:7891", "https"); got != "127.0.0.1:7891" {
		t.Fatalf("scheme proxy mismatch: %q", got)
	}
	if !shouldBypassProxy("localhost", "<local>") {
		t.Fatalf("expected localhost bypass")
	}
}

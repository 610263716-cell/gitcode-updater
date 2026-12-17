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

//go:build windows

package netutil

import (
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// systemProxyURL reads the current Windows WinINET system proxy (HKCU Internet Settings)
// when no HTTP_PROXY/HTTPS_PROXY environment variable is set.
func systemProxyURL(req *http.Request) (*url.URL, error) {
	if envURL, err := http.ProxyFromEnvironment(req); err != nil || envURL != nil {
		return envURL, err
	}

	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE)
	if err != nil {
		return nil, nil
	}
	defer k.Close()

	enabled, _, err := k.GetIntegerValue("ProxyEnable")
	if err != nil || enabled == 0 {
		return nil, nil
	}
	server, _, err := k.GetStringValue("ProxyServer")
	if err != nil || strings.TrimSpace(server) == "" {
		return nil, nil
	}
	override, _, _ := k.GetStringValue("ProxyOverride")
	if shouldBypassProxy(req.URL.Hostname(), override) {
		return nil, nil
	}

	raw := pickProxyForScheme(strings.TrimSpace(server), req.URL.Scheme)
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	return url.Parse(raw)
}

func pickProxyForScheme(server, scheme string) string {
	if !strings.Contains(server, "=") {
		return server
	}
	scheme = strings.ToLower(scheme)
	var fallback string
	for _, part := range strings.Split(server, ";") {
		part = strings.TrimSpace(part)
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(kv[0]))
		v := strings.TrimSpace(kv[1])
		if k == scheme {
			return v
		}
		if k == "http" && fallback == "" {
			fallback = v
		}
	}
	return fallback
}

func shouldBypassProxy(host, override string) bool {
	if host == "" || override == "" {
		return false
	}
	lowHost := strings.ToLower(host)
	if lowHost == "localhost" || lowHost == "127.0.0.1" || lowHost == "::1" {
		return true
	}
	for _, rule := range strings.Split(override, ";") {
		r := strings.ToLower(strings.TrimSpace(rule))
		if r == "" {
			continue
		}
		if r == "<local>" && !strings.Contains(lowHost, ".") {
			return true
		}
		if r == lowHost {
			return true
		}
		if strings.HasPrefix(r, "*.") && strings.HasSuffix(lowHost, r[1:]) {
			return true
		}
		if strings.HasSuffix(r, "*") && strings.HasPrefix(lowHost, strings.TrimSuffix(r, "*")) {
			return true
		}
	}
	return false
}

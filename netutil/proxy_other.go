//go:build !windows

package netutil

import (
	"net/http"
	"net/url"
)

func systemProxyURL(req *http.Request) (*url.URL, error) {
	return http.ProxyFromEnvironment(req)
}

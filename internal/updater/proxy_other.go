//go:build !windows

package updater

import (
	"net/http"
	"net/url"
)

// systemProxyFunc resolves proxy settings from standard environment variables on non-Windows platforms.
func systemProxyFunc(req *http.Request) (*url.URL, error) {
	return http.ProxyFromEnvironment(req)
}

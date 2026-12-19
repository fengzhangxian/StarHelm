//go:build windows

package updater

import (
	"net/http"
	"net/url"

	"golang.org/x/sys/windows/registry"
)

const internetSettingsRegPath = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// systemProxyFunc resolves proxy settings by checking standard HTTP(S)_PROXY environment variables first,
// then falling back to the Windows WinINET registry proxy configuration (Clash / FlClash / Mihomo / system proxy).
func systemProxyFunc(req *http.Request) (*url.URL, error) {
	if pURL, err := http.ProxyFromEnvironment(req); pURL != nil || err != nil {
		return pURL, err
	}
	if req == nil || req.URL == nil {
		return nil, nil
	}
	enable, server, override, ok := readWindowsInternetProxySettings()
	if !ok {
		return nil, nil
	}
	return resolveWindowsProxyURL(req, enable, server, override)
}

func readWindowsInternetProxySettings() (enable uint64, server string, override string, ok bool) {
	key, err := registry.OpenKey(registry.CURRENT_USER, internetSettingsRegPath, registry.QUERY_VALUE)
	if err != nil {
		return 0, "", "", false
	}
	defer key.Close()

	en, _, err := key.GetIntegerValue("ProxyEnable")
	if err != nil || en == 0 {
		return 0, "", "", false
	}
	srv, _, err := key.GetStringValue("ProxyServer")
	if err != nil || srv == "" {
		return 0, "", "", false
	}
	ovr, _, _ := key.GetStringValue("ProxyOverride")
	return en, srv, ovr, true
}

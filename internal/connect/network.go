package connect

import (
	"fmt"
	"net"
	"sort"
	"strings"

	"starhelm/internal/connectproto"
)

func isVirtualIfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range []string{
		"vethernet", "wsl", "hyper-v", "docker", "vmware", "virtualbox", "vbox",
		"loopback", "utun", "awdl", "llw", "clash", "flclash", "mihomo", "sing-box",
		"wireguard", "wintun", "tap", "tun", "zerotier", "radmin", "hamachi",
		"openvpn", "sangfor", "easyconnect", "meta",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func isTailscaleIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	// CGNAT 100.64.0.0/10 used by Tailscale
	return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

func isPrivateLANIPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4[0] == 10 {
		return true
	}
	if v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31 {
		return true
	}
	if v4[0] == 192 && v4[1] == 168 {
		return true
	}
	return false
}

type scoredIP struct {
	ip       string
	priority int
}

// DiscoverLocalRoutes inspects active network interfaces to build LAN and Tailscale route candidates.
func DiscoverLocalRoutes(port int, allowLAN, allowTailscale bool) (routes []connectproto.RouteCandidate, lanURL, tsURL string) {
	if port <= 0 {
		return nil, "", ""
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, "", ""
	}
	var lanIPs []scoredIP
	var tsIPs []string
	seen := map[string]bool{}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		virt := isVirtualIfaceName(iface.Name)
		isTSName := strings.Contains(strings.ToLower(iface.Name), "tailscale")
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			v4 := ip.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			ipStr := v4.String()
			if seen[ipStr] {
				continue
			}
			seen[ipStr] = true
			if isTailscaleIPv4(v4) || isTSName {
				if allowTailscale {
					tsIPs = append(tsIPs, ipStr)
				}
				continue
			}
			if allowLAN && isPrivateLANIPv4(v4) && !virt {
				score := 10
				if v4[0] == 192 && v4[1] == 168 {
					score = 1
				} else if v4[0] == 10 {
					score = 2
				}
				lanIPs = append(lanIPs, scoredIP{ip: ipStr, priority: score})
			}
		}
	}

	sort.SliceStable(lanIPs, func(i, j int) bool {
		if lanIPs[i].priority != lanIPs[j].priority {
			return lanIPs[i].priority < lanIPs[j].priority
		}
		return lanIPs[i].ip < lanIPs[j].ip
	})
	sort.Strings(tsIPs)

	for i, s := range lanIPs {
		if i >= 2 {
			break
		}
		u := fmt.Sprintf("http://%s:%d", s.ip, port)
		if lanURL == "" {
			lanURL = u
		}
		routes = append(routes, connectproto.RouteCandidate{
			Kind:     connectproto.RouteLAN,
			BaseURL:  u,
			Priority: 1,
		})
	}
	for i, ip := range tsIPs {
		if i >= 2 {
			break
		}
		u := fmt.Sprintf("http://%s:%d", ip, port)
		if tsURL == "" {
			tsURL = u
		}
		routes = append(routes, connectproto.RouteCandidate{
			Kind:     connectproto.RouteTailscale,
			BaseURL:  u,
			Priority: 2,
		})
	}
	return routes, lanURL, tsURL
}

// InterfaceFingerprint returns a deterministic string of active non-loopback interfaces and
// IPv4 addresses so VPN connect/disconnect and Wi-Fi switches trigger immediate tunnel self-healing.
// Uses net.Interfaces() + net.InterfaceAddrs() (2 OS calls total, O(N)) instead of calling
// iface.Addrs() per interface (O(N^2) GetAdaptersAddresses calls on Windows).
func InterfaceFingerprint() string {
	var parts []string
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				continue
			}
			parts = append(parts, "up:"+iface.Name)
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsLinkLocalUnicast() {
				parts = append(parts, "ip:"+v4.String())
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

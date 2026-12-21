package sources

import (
	"net/netip"
	"net/url"
	"testing"
)

func TestWave47IsBlockedMediaIPVectors(t *testing.T) {
	blocked := []struct {
		ip     string
		reason string
	}{
		// IPv4: 0.0.0.0/8 ("this network")
		{"0.0.0.0", "ipv4 this-network base"},
		{"0.1.2.3", "ipv4 this-network host"},
		{"0.255.255.255", "ipv4 this-network end"},
		// IPv4: 100.64.0.0/10 (CGNAT)
		{"100.64.0.0", "cgnat start"},
		{"100.64.0.1", "cgnat host"},
		{"100.127.255.254", "cgnat end"},
		// IPv4: 240.0.0.0/4 (reserved) & 255.255.255.255/32 (broadcast)
		{"240.0.0.0", "reserved start"},
		{"240.0.0.1", "reserved host"},
		{"250.1.2.3", "reserved mid"},
		{"254.255.255.254", "reserved near end"},
		{"255.255.255.255", "limited broadcast"},
		// IPv4-mapped IPv6 forms of newly blocked IPv4 ranges
		{"::ffff:0.1.2.3", "mapped this-network"},
		{"::ffff:100.64.0.1", "mapped cgnat"},
		{"::ffff:240.0.0.1", "mapped reserved"},
		{"::ffff:255.255.255.255", "mapped broadcast"},
		// IPv6: 64:ff9b::/96 (NAT64 well-known)
		{"64:ff9b::127.0.0.1", "nat64 loopback"},
		{"64:ff9b::169.254.169.254", "nat64 cloud metadata"},
		{"64:ff9b::10.0.0.1", "nat64 private"},
		{"64:ff9b::ffff:ffff", "nat64 end"},
		// IPv6: 64:ff9b:1::/48 (NAT64 local-use)
		{"64:ff9b:1::1", "nat64 local-use start"},
		{"64:ff9b:1:abcd::169.254.169.254", "nat64 local-use metadata"},
		// IPv6: 2001::/32 (Teredo)
		{"2001::1", "teredo start"},
		{"2001:0:4136:e378:8000:63bf:3fff:fdd2", "teredo client"},
		// IPv6: 100::/64 (Discard)
		{"100::", "discard base"},
		{"100::1", "discard host"},
		{"100::ffff:ffff:ffff:ffff", "discard end"},
		// IPv6: ::/96 (deprecated IPv4-compatible)
		{"::127.0.0.1", "ipv4-compatible loopback"},
		{"::169.254.169.254", "ipv4-compatible metadata"},
		{"::10.0.0.1", "ipv4-compatible private"},
		{"::8.8.8.8", "ipv4-compatible public"},
		// IPv6: 2002::/16 (6to4)
		{"2002:7f00:1::1", "6to4 loopback"},
		{"2002:a9fe:a9fe::1", "6to4 metadata"},
		{"2002:c0a8:101::1", "6to4 private"},
		// Zoned IPv6 must not bypass prefix checks
		{"64:ff9b::127.0.0.1%eth0", "zoned nat64"},
		{"2002:7f00:1::1%eth0", "zoned 6to4"},
	}
	for _, tc := range blocked {
		addr := netip.MustParseAddr(tc.ip)
		if !isBlockedMediaIP(addr) {
			t.Errorf("expected %s (%s) to be blocked by isBlockedMediaIP", tc.ip, tc.reason)
		}
	}

	allowed := []struct {
		ip     string
		reason string
	}{
		// Clash/Mihomo/FlClash TUN fake-IP range 198.18.0.0/15 MUST stay allowed!
		{"198.18.0.0", "fake-ip start"},
		{"198.18.0.1", "fake-ip host"},
		{"198.18.128.42", "fake-ip mid"},
		{"198.19.255.254", "fake-ip near end"},
		{"198.19.255.255", "fake-ip end"},
		{"::ffff:198.18.0.1", "mapped fake-ip"},
		// Public IPv4 & boundary checks outside blocked ranges
		{"1.1.1.1", "public ipv4 cloudflare"},
		{"8.8.8.8", "public ipv4 google"},
		{"93.184.216.34", "public ipv4 example"},
		{"100.63.255.255", "just below cgnat"},
		{"100.128.0.1", "just above cgnat"},
		{"223.255.255.254", "public ipv4 below multicast"},
		// Public IPv6 & boundary checks outside blocked prefixes
		{"2606:4700:4700::1111", "public ipv6 cloudflare"},
		{"2001:4860:4860::8888", "public ipv6 google (outside 2001::/32 Teredo)"},
		{"2001:1::1", "just above Teredo /32"},
		{"2003::1", "just above 6to4 /16"},
		{"100:0:0:1::1", "just above Discard /64"},
		{"64:ff9b:2::1", "outside NAT64 /96 and 64:ff9b:1::/48"},
	}
	for _, tc := range allowed {
		addr := netip.MustParseAddr(tc.ip)
		if isBlockedMediaIP(addr) {
			t.Errorf("expected %s (%s) NOT to be blocked by isBlockedMediaIP", tc.ip, tc.reason)
		}
	}
}

func TestWave47ValidateMediaDownloadURLBlocksTransitionIPv6AndReservedIPv4(t *testing.T) {
	prevAllow := allowPrivateMediaDownloadsForTest.Swap(false)
	t.Cleanup(func() { allowPrivateMediaDownloadsForTest.Store(prevAllow) })

	blockedURLs := []string{
		"http://[64:ff9b::169.254.169.254]/latest/meta-data/",
		"http://[64:ff9b:1::127.0.0.1]/internal.png",
		"http://[2001::1]/teredo.png",
		"http://[100::1]/discard.png",
		"http://[::127.0.0.1]/compat.png",
		"http://[2002:a9fe:a9fe::1]/6to4.png",
		"http://240.0.0.1/reserved.png",
		"http://255.255.255.255/broadcast.png",
		"http://100.64.0.1/cgnat.png",
		"http://0.1.2.3/thisnet.png",
	}
	for _, raw := range blockedURLs {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", raw, err)
		}
		if err := validateMediaDownloadURL(u); err == nil {
			t.Errorf("expected validateMediaDownloadURL(%q) to block SSRF target, got nil", raw)
		}
	}

	allowedURLs := []string{
		"http://198.18.0.1/clash-fake-ip.png",
		"https://198.19.10.20/mihomo-fake-ip.png",
		"https://[2606:4700:4700::1111]/public.png",
		"https://[2001:4860:4860::8888]/public.png",
	}
	for _, raw := range allowedURLs {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", raw, err)
		}
		if err := validateMediaDownloadURL(u); err != nil {
			t.Errorf("expected validateMediaDownloadURL(%q) to allow target, got %v", raw, err)
		}
	}
}

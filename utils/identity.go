package utils

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// FillPublicIPs retains the addresses already known for this run. An
// unavailable ASN or location service must not suppress a working family.
func FillPublicIPs(ctx context.Context, preCheck NetCheckResult, ipv4, ipv6 string) (string, string) {
	ipv4, ipv6 = validPublicIP(ipv4, "ipv4"), validPublicIP(ipv6, "ipv6")
	if !preCheck.Connected || (ipv4 != "" && ipv6 != "") {
		return ipv4, ipv6
	}
	need4 := preCheck.HasIPv4 || preCheck.StackType == "IPv4" || preCheck.StackType == "DualStack"
	need6 := preCheck.HasIPv6 || preCheck.StackType == "IPv6" || preCheck.StackType == "DualStack"
	if !need4 && !need6 {
		need4, need6 = true, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var wg sync.WaitGroup
	if ipv4 == "" && need4 {
		wg.Go(func() { ipv4 = lookupIdentity(ctx, "ipv4", "tcp4", "https://v4.ident.me/") })
	}
	if ipv6 == "" && need6 {
		wg.Go(func() { ipv6 = lookupIdentity(ctx, "ipv6", "tcp6", "https://v6.ident.me/") })
	}
	wg.Wait()
	return ipv4, ipv6
}

func lookupIdentity(ctx context.Context, version, family, alternate string) string {
	if ctx.Err() != nil {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	transport := &http.Transport{
		DialContext: func(dialCtx context.Context, _, address string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(dialCtx, family, address)
		},
		DisableKeepAlives: true,
	}
	client := &http.Client{
		Transport:     transport,
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, endpoint := range []string{"https://" + version + ".icanhazip.com/", alternate, "https://api64.ipify.org/", "https://ifconfig.co/ip"} {
		if probeCtx.Err() != nil {
			break
		}
		request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint, nil)
		if err != nil {
			continue
		}
		response, err := client.Do(request)
		if err != nil {
			continue
		}
		var ip string
		if response.StatusCode == http.StatusOK {
			ip = readPublicIP(response.Body, version)
		}
		response.Body.Close()
		if ip != "" {
			return ip
		}
	}
	return ""
}

func readPublicIP(body io.Reader, version string) string {
	const limit = 128
	buffer, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(buffer) > limit {
		return ""
	}
	return validPublicIP(strings.TrimSpace(string(buffer)), version)
}

func validPublicIP(address, version string) string {
	parsed, err := netip.ParseAddr(address)
	if err != nil || parsed.Zone() != "" || parsed.Is4In6() || !parsed.IsGlobalUnicast() || parsed.IsPrivate() || (version == "ipv4") != parsed.Is4() {
		return ""
	}
	return address
}

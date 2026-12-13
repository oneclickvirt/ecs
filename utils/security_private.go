//go:build !ecs_public

package utils

import (
	"context"
	"strings"
	"sync"

	"github.com/oneclickvirt/basics/model"
	"github.com/oneclickvirt/defaultset"
	"github.com/oneclickvirt/security/network"
	"github.com/oneclickvirt/security/network/printhead"
	"github.com/oneclickvirt/security/network/security"
)

// SecurityForAddresses uses the existing per-address APIs so the quality
// stage can reuse the basic stage's IPs with previously released modules.
func SecurityForAddresses(ctx context.Context, preCheck NetCheckResult, ipv4, ipv6, language string) string {
	ipv4, ipv6 = FillPublicIPs(ctx, preCheck, ipv4, ipv6)
	if ipv4 == "" && ipv6 == "" {
		if language == "zh" {
			return "未能获取公网 IP，无法检测 IP 质量。\n"
		}
		return "Public IP unavailable. Cannot check IP quality.\n"
	}

	// Keep each provider group independent and render in the original order.
	var quality, dns [2]string
	var wg sync.WaitGroup
	for i, addr := range []string{ipv4, ipv6} {
		if addr == "" {
			continue
		}
		family, check := "ipv4", network.Ipv4SecurityCheck
		if i == 1 {
			family, check = "ipv6", network.Ipv6SecurityCheck
		}
		wg.Go(func() {
			defer func() { _ = recover() }()
			quality[i], _ = check(&model.IpInfo{Ip: addr}, language)
		})
		wg.Go(func() {
			defer func() { _ = recover() }()
			dns[i] = security.BlackList(&model.IpInfo{Ip: addr}, family, language)
		})
	}
	wg.Wait()
	var body strings.Builder
	for i, label := range []string{"IPV4:", "IPV6:"} {
		if part := quality[i] + dns[i]; strings.TrimSpace(part) != "" {
			body.WriteString(defaultset.Green(label) + "\n" + part)
		}
	}
	if body.Len() == 0 {
		if language == "zh" {
			return "IP 质量检测源均未返回结果。\n"
		}
		return "No IP quality data source returned a result.\n"
	}
	head, _ := printhead.PrintDatabaseInfo(language)
	return head + body.String()
}

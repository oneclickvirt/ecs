package tests

import (
	"strings"
	"time"

	"github.com/oneclickvirt/UnlockTests/executor"
	unlockutils "github.com/oneclickvirt/UnlockTests/utils"
	"github.com/oneclickvirt/ecs/internal/unlockfmt"
	"github.com/oneclickvirt/ecs/utils"
)

// MediaTest retains the standalone API's configured addresses. A standalone
// call without prior identity setup performs the same connectivity precheck as the CLI.
func MediaTest(language, region, ipVersion string, showIP bool) string {
	network := utils.NetCheckResult{HasIPv4: IPV4 != "", HasIPv6: IPV6 != ""}
	if !network.HasIPv4 && !network.HasIPv6 {
		network = utils.CheckPublicAccess(3 * time.Second)
	}
	return MediaTestForNetwork(language, region, ipVersion, network)
}

// MediaTestForNetwork uses the connectivity already measured for this run.
// Probing a platform does not require an IP geolocation service to return an address.
func MediaTestForNetwork(language, region, ipVersion string, network utils.NetCheckResult) string {
	if region == "" {
		region = "0"
	}
	return mediaResults(language, ipVersion, network, func(version string) string {
		client := unlockutils.Ipv4HttpClient
		if version == "ipv6" {
			client = unlockutils.Ipv6HttpClient
		}
		output, err := executor.RunTestsForSelection(client, region, version, language, false)
		if err != nil {
			return mediaText(language, "解锁检测分组无效。\n", "Invalid unlock test selection.\n")
		}
		return output
	})
}

func mediaResults(language, requested string, network utils.NetCheckResult, probe func(string) string) string {
	auto := requested == "" || requested == "auto"
	hasIPv4 := network.HasIPv4 || network.StackType == "IPv4" || network.StackType == "DualStack"
	hasIPv6 := network.HasIPv6 || network.StackType == "IPv6" || network.StackType == "DualStack"
	var result strings.Builder
	if (auto || requested == "ipv4") && hasIPv4 {
		result.WriteString(mediaStackResult(language, "ipv4", probe))
	}
	if (auto || requested == "ipv6") && hasIPv6 {
		result.WriteString(mediaStackResult(language, "ipv6", probe))
	}
	if result.Len() == 0 {
		label := "IPv4/IPv6"
		if requested == "ipv4" || requested == "ipv6" {
			label = strings.ToUpper(requested)
		}
		return label + mediaText(language, " 网络不可用，已跳过解锁检测。\n", " unavailable. Unlock tests skipped.\n")
	}
	return result.String()
}

func mediaStackResult(language, version string, probe func(string) string) (output string) {
	label := strings.ToUpper(version)
	defer func() {
		if recover() != nil {
			output = label + mediaText(language, " 解锁检测异常。\n", " unlock check failed.\n")
		}
	}()
	output = unlockfmt.Normalize(version, probe(version))
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "===") {
			return output
		}
	}
	return label + mediaText(language, " 解锁检测未返回平台结果。\n", " unlock check returned no platform results.\n")
}

func mediaText(language, zh, en string) string {
	if language == "zh" {
		return zh
	}
	return en
}

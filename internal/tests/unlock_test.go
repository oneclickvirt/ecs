package tests

import (
	"slices"
	"strings"
	"testing"

	"github.com/oneclickvirt/ecs/utils"
)

func TestMediaResultsUsePrecheckedFamilies(t *testing.T) {
	for _, tc := range []struct {
		request string
		stack   utils.NetCheckResult
		want    []string
	}{
		{"auto", utils.NetCheckResult{HasIPv4: true}, []string{"ipv4"}},
		{"auto", utils.NetCheckResult{HasIPv6: true}, []string{"ipv6"}},
		{"", utils.NetCheckResult{StackType: "DualStack"}, []string{"ipv4", "ipv6"}},
		{"ipv6", utils.NetCheckResult{StackType: "DualStack"}, []string{"ipv6"}},
		{"ipv4", utils.NetCheckResult{StackType: "IPv6"}, nil},
		{"ipv6", utils.NetCheckResult{StackType: "IPv4"}, nil},
		{"auto", utils.NetCheckResult{}, nil},
	} {
		var ran []string
		output := mediaResults("en", tc.request, tc.stack, func(version string) string {
			ran = append(ran, version)
			return "Provider    YES\n"
		})
		if !slices.Equal(ran, tc.want) {
			t.Fatalf("request %q, stack %+v: ran %v, want %v", tc.request, tc.stack, ran, tc.want)
		}
		if len(ran) == 0 && !strings.Contains(output, "skipped") {
			t.Fatalf("no explanation for unavailable stack: %q", output)
		}
		if len(ran) > 0 && output != strings.Repeat("Provider    YES\n", len(ran)) {
			t.Fatalf("provider output changed: %q", output)
		}
	}
}

func TestMediaStackFailurePreservesOtherResults(t *testing.T) {
	for _, failed := range []string{"ipv4", "ipv6"} {
		for _, failure := range []string{"panic", "empty", "header only"} {
			t.Run(failed+"/"+failure, func(t *testing.T) {
				got := mediaResults("zh", "auto", utils.NetCheckResult{StackType: "DualStack"}, func(version string) string {
					if version != failed {
						return "Provider    NO\n"
					}
					switch failure {
					case "panic":
						panic("internal detail")
					case "header only":
						return "============[ Global ]============\n"
					default:
						return "\n"
					}
				})
				diagnostic := strings.ToUpper(failed) + " 解锁检测"
				if strings.Count(got, diagnostic) != 1 || strings.Count(got, "Provider    NO\n") != 1 || strings.Contains(got, "internal detail") {
					t.Fatalf("incomplete or unsafe report: %q", got)
				}
			})
		}
	}
}

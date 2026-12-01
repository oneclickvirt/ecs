package tests

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/oneclickvirt/UnlockTests/executor"
	bgptools "github.com/oneclickvirt/backtrace/bgptools"
	backtrace "github.com/oneclickvirt/backtrace/bk"
	backtracemodel "github.com/oneclickvirt/backtrace/model"
	. "github.com/oneclickvirt/defaultset"
	"github.com/oneclickvirt/ecs/utils"
)

type IpInfo struct {
	Ip      string `json:"ip"`
	City    string `json:"city"`
	Region  string `json:"region"`
	Country string `json:"country"`
	Org     string `json:"org"`
}

type ConcurrentResults struct {
	bgpResult       string
	backtraceResult string
	bgpError        error
	// backtraceError  error
}

var IPV4, IPV6 string

func UpstreamsCheck(language string) {
	fmt.Print(UpstreamsCheckText(language))
}

// UpstreamsCheckText runs the upstream probes without writing to the process
// terminal. The orchestrator can therefore run it concurrently and publish
// the complete section later without interleaving another section's output.
func UpstreamsCheckText(language string) string {
	return UpstreamsCheckTextContext(context.Background(), language, utils.StackType == "IPv6")
}

func UpstreamsCheckTextContext(ctx context.Context, language string, ipv6Only bool) (output string) {
	var builder strings.Builder
	defer func() {
		if r := recover(); r != nil {
			if language == "zh" {
				builder.WriteString("上游检测出现错误，已跳过\n")
			} else {
				builder.WriteString("Upstream check failed, skipped\n")
			}
			output = builder.String()
		}
	}()

	results := ConcurrentResults{}
	var wg sync.WaitGroup
	if ipv4 := IPV4; ipv4 != "" && !ipv6Only {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				_ = recover()
			}()
			for i := 0; i < 2; i++ {
				result, err := bgptools.GetPoPInfo(ipv4)
				results.bgpError = err
				if err == nil && result != nil && result.Result != "" {
					results.bgpResult = result.Result
					return
				}
				if i == 0 {
					select {
					case <-time.After(3 * time.Second):
					case <-ctx.Done():
						return
					}
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			_ = recover()
		}()
		var result string
		if ipv6Only {
			report := backtrace.RunRouteReport(ctx, backtrace.RouteReportConfig{Targets: IPv6BacktraceTargets()})
			result = backtrace.RenderRouteReport(report)
		} else {
			result = backtrace.BackTrace(executor.IPV6)
		}
		results.backtraceResult = result
	}()
	wg.Wait()
	if results.bgpResult == "" && results.backtraceResult == "" {
		if language == "zh" {
			return "未返回上游或回程检测结果。\n"
		}
		return "No upstream or return route results.\n"
	}
	builder.WriteString(results.bgpResult)
	if results.backtraceResult != "" {
		builder.WriteString(results.backtraceResult)
		if !strings.HasSuffix(results.backtraceResult, "\n") {
			builder.WriteByte('\n')
		}
	}
	if language == "zh" {
		builder.WriteString(Yellow("准确线路自行查看详细路由，本测试结果仅作参考") + "\n")
		builder.WriteString(Yellow("同一目标地址多个线路时，检测可能已越过汇聚层，除第一个线路外，后续信息可能无效") + "\n")
	} else {
		builder.WriteString(Yellow("For accurate routing, check the detailed routes yourself. This result is for reference only.") + "\n")
		builder.WriteString(Yellow("When multiple routes share the same destination, detection may have passed the aggregation layer; only the first route is reliable.") + "\n")
	}
	return builder.String()
}

func IPv6BacktraceTargets() []backtrace.RouteTarget {
	targets := make([]backtrace.RouteTarget, 0, len(backtracemodel.Ipv6s))
	for index, address := range backtracemodel.Ipv6s {
		name := backtracemodel.Ipv6Names[index]
		var carrier string
		switch {
		case strings.Contains(name, "电信"):
			carrier = "CT"
		case strings.Contains(name, "联通"):
			carrier = "CU"
		case strings.Contains(name, "移动"):
			carrier = "CM"
		}
		targets = append(targets, backtrace.RouteTarget{Name: name, Address: address, IPVersion: "v6", Carrier: carrier})
	}
	return targets
}

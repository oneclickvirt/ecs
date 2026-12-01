package tests

import (
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/oneclickvirt/ecs/utils"
	ntraceutil "github.com/nxtrace/NTrace-core/util"
	"github.com/oneclickvirt/nt3/nt"
)

func NextTrace3Check(language, nt3Location, nt3CheckType string) {
	fmt.Print(NextTrace3CheckText(language, nt3Location, nt3CheckType))
}

// NextTrace3CheckText returns the complete route section without writing to
// stdout/stderr. This allows the caller to execute routes concurrently while
// preserving deterministic section output.
func NextTrace3CheckText(language, nt3Location, nt3CheckType string) (output string) {
	return NextTrace3CheckTextContext(context.Background(), language, nt3Location, nt3CheckType, utils.StackType == "IPv6")
}

func NextTrace3CheckTextContext(ctx context.Context, language, nt3Location, nt3CheckType string, ipv6Only bool) (output string) {
	var builder strings.Builder
	// NTrace starts an internal websocket helper which can call GetFastIP with
	// output enabled. Its package-level output otherwise bypasses our buffered
	// TraceResult channel and can land in the preceding concurrently rendered
	// chapter. The route section already receives the structured API selection
	// line from TraceRoute, so suppress the helper's direct terminal write for
	// the lifetime of this process.
	ntraceutil.SuppressFastIPOutput = true
	// 先检查 ICMP 权限
	network, address := "ip4:icmp", "0.0.0.0"
	if nt3CheckType == "ipv6" || ipv6Only {
		network, address = "ip6:ipv6-icmp", "::"
	}
	conn, err := net.ListenPacket(network, address)
	if err != nil {
		// 没有权限，显示友好提示并跳过
		if language == "zh" {
			return "路由追踪测试需要 root 权限或 CAP_NET_RAW 能力，已跳过\n"
		} else {
			return "Route tracing test requires root privileges or CAP_NET_RAW capability, skipped\n"
		}
	}
	conn.Close()
	if ipv6Only {
		timeout := 30 * time.Second
		if nt3Location == "ALL" {
			timeout = 60 * time.Second
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	defer func() {
		if r := recover(); r != nil {
			if language == "zh" {
				builder.WriteString("路由追踪测试出现错误，已跳过\n")
			} else {
				builder.WriteString("Route tracing test failed, skipped\n")
			}
			output = builder.String()
		}
	}()
	resultChan := make(chan nt.TraceResult, 100)
	errorOccurred := false
	go nt.TraceRouteContext(ctx, language, nt3Location, nt3CheckType, ipv6Only, resultChan)
	for result := range resultChan {
		if result.Index == -1 {
			for index, res := range result.Output {
				res = strings.TrimSpace(res)
				if res != "" && index == 0 {
					builder.WriteString(res + "\n")
				}
			}
			continue
		}
		if result.ISPName == "Error" {
			if language == "zh" {
				builder.WriteString("路由追踪测试失败（可能因为权限不足），已跳过\n")
			} else {
				builder.WriteString("Route tracing test failed (possibly due to insufficient permissions), skipped\n")
			}
			errorOccurred = true
			continue
		}
		builder.WriteString(formatNextTraceOutput(result.Output))
	}
	if errorOccurred {
		if language == "zh" {
			builder.WriteString("提示: 路由追踪需要 root 权限或 CAP_NET_RAW 能力\n")
		} else {
			builder.WriteString("Hint: Route tracing requires root privileges or CAP_NET_RAW capability\n")
		}
	}
	return builder.String()
}

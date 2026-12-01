package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	unlockexecutor "github.com/oneclickvirt/UnlockTests/executor"
	unlockmodel "github.com/oneclickvirt/UnlockTests/model"
	bgptools "github.com/oneclickvirt/backtrace/bgptools"
	backtraceroute "github.com/oneclickvirt/backtrace/bk"
	backtracemodel "github.com/oneclickvirt/backtrace/model"
	basicmodel "github.com/oneclickvirt/basics/model"
	basicssystem "github.com/oneclickvirt/basics/system"
	"github.com/oneclickvirt/cputest/cpu"
	cputestmodel "github.com/oneclickvirt/cputest/model"
	"github.com/oneclickvirt/disktest/disk"
	"github.com/oneclickvirt/ecs/internal/tests"
	gostunmodel "github.com/oneclickvirt/gostun/model"
	"github.com/oneclickvirt/gostun/stuncheck"
	"github.com/oneclickvirt/memorytest/memory"
	nt3model "github.com/oneclickvirt/nt3/model"
	nt3 "github.com/oneclickvirt/nt3/nt"
	pingmodel "github.com/oneclickvirt/pingtest/model"
	pingprobe "github.com/oneclickvirt/pingtest/pt"
	portemail "github.com/oneclickvirt/portchecker/email"
	speedmodel "github.com/oneclickvirt/speedtest/model"
)

// collectPublishedComponentReports calls the structured APIs from the
// published component modules. It deliberately does not call shell scripts;
// the standard CPU, memory, and disk probes share one hardware-stage context.
func collectPublishedComponentReports(ctx context.Context, config *Config, inputs componentInputs) []ComponentReport {
	reports, _ := collectPublishedComponentReportsWithTCP(ctx, config, inputs)
	return reports
}

type structuredTaskResult struct {
	components []ComponentReport
	tcp        []TCPReport
	status     ReportStatus
	reason     string
}

type structuredComponentTask struct {
	section string
	run     func(context.Context) structuredTaskResult
}

type structuredCollectionPlan struct {
	basics     func(context.Context) []ComponentReport
	hardware   func(context.Context) []ComponentReport
	preload    func(context.Context)
	concurrent []structuredComponentTask
	speed      *structuredComponentTask
	// fullConcurrent is menu option 2. It starts every enabled stage before
	// waiting for a result, while retaining option one's component order.
	fullConcurrent bool
}

func sortStructuredNetworkTasks(tasks []structuredComponentTask) {
	canonicalOrder := map[string]int{
		"media": 0, "security": 1, "email": 2, "backtrace": 3, "routes": 4,
		"ping": 5, "tgdc": 6, "web": 7, "nat": 8, "tcp": 9,
	}
	sort.SliceStable(tasks, func(i, j int) bool {
		left, leftKnown := canonicalOrder[tasks[i].section]
		right, rightKnown := canonicalOrder[tasks[j].section]
		if leftKnown != rightKnown {
			return leftKnown
		}
		if !leftKnown {
			return false
		}
		return left < right
	})
}

func runStructuredCollectionPlan(ctx context.Context, plan structuredCollectionPlan) ([]ComponentReport, []TCPReport) {
	if plan.fullConcurrent {
		return runFullyConcurrentStructuredCollectionPlan(ctx, plan)
	}
	components := make([]ComponentReport, 0, 12)
	if plan.basics != nil {
		components = append(components, plan.basics(ctx)...)
	}
	if plan.hardware != nil {
		components = append(components, plan.hardware(ctx)...)
	}
	// Candidate reachability probes are deliberately started only after the
	// serialized hardware benchmarks. They can overlap other network
	// diagnostics, but the speed stage waits for them before any throughput
	// transfer begins.
	if plan.preload != nil && ctx.Err() == nil {
		plan.preload(ctx)
	}
	var tcp []TCPReport
	for _, result := range runStructuredConcurrentTasks(ctx, plan.concurrent) {
		components = append(components, result.components...)
		if result.tcp != nil {
			tcp = result.tcp
		}
	}
	if plan.speed != nil && ctx.Err() == nil {
		progressStarted(ctx, plan.speed.section)
		result := runStructuredTask(ctx, *plan.speed)
		status, reason := structuredTaskResultStatus(result)
		if contextStatus, done := contextProgressStatus(ctx); done {
			status, reason = contextStatus, ctx.Err().Error()
		}
		progressCompleted(ctx, plan.speed.section, status, reason)
		components = append(components, result.components...)
	}
	return components, tcp
}

// runFullyConcurrentStructuredCollectionPlan starts all enabled stages before
// collecting anything. This is intentionally limited to option 2: concurrent
// hardware and network throughput can distort benchmark values. Results are
// still joined in the same component order as the accurate full-suite path.
func runFullyConcurrentStructuredCollectionPlan(ctx context.Context, plan structuredCollectionPlan) ([]ComponentReport, []TCPReport) {
	if plan.preload != nil && ctx.Err() == nil {
		plan.preload(ctx)
	}
	basicsDone := startStructuredComponentStage(ctx, "basics", plan.basics)
	hardwareDone := startStructuredComponentStage(ctx, "hardware", plan.hardware)
	networkDone := startStructuredConcurrentTaskBatch(ctx, plan.concurrent)
	speedDone := startStructuredTaskStage(ctx, plan.speed)

	components := make([]ComponentReport, 0, 12)
	if reports, complete := waitStructuredComponentStage(ctx, basicsDone); complete {
		components = append(components, reports...)
	} else {
		return components, nil
	}
	if reports, complete := waitStructuredComponentStage(ctx, hardwareDone); complete {
		components = append(components, reports...)
	} else {
		return components, nil
	}

	var tcp []TCPReport
	if results, complete := waitStructuredTaskBatch(ctx, networkDone); complete {
		for _, result := range results {
			components = append(components, result.components...)
			if result.tcp != nil {
				tcp = result.tcp
			}
		}
	} else {
		return components, tcp
	}
	if result, complete := waitStructuredTaskStage(ctx, speedDone); complete {
		components = append(components, result.components...)
	}
	return components, tcp
}

func startStructuredComponentStage(ctx context.Context, section string, run func(context.Context) []ComponentReport) <-chan []ComponentReport {
	if run == nil {
		return nil
	}
	result := make(chan []ComponentReport, 1)
	go func() {
		reports := []ComponentReport(nil)
		defer func() {
			if recover() != nil {
				reports = []ComponentReport{{Name: section, Status: ReportStatusError, Reason: section + " component panic"}}
			}
			result <- reports
			close(result)
		}()
		reports = run(ctx)
	}()
	return result
}

func startStructuredConcurrentTaskBatch(ctx context.Context, tasks []structuredComponentTask) <-chan []structuredTaskResult {
	if len(tasks) == 0 {
		return nil
	}
	result := make(chan []structuredTaskResult, 1)
	go func() {
		result <- runStructuredConcurrentTasks(ctx, tasks)
		close(result)
	}()
	return result
}

func startStructuredTaskStage(ctx context.Context, task *structuredComponentTask) <-chan structuredTaskResult {
	if task == nil {
		return nil
	}
	result := make(chan structuredTaskResult, 1)
	progressStarted(ctx, task.section)
	go func() {
		value := runStructuredTask(ctx, *task)
		status, reason := structuredTaskResultStatus(value)
		if contextStatus, done := contextProgressStatus(ctx); done {
			status, reason = contextStatus, ctx.Err().Error()
		}
		progressCompleted(ctx, task.section, status, reason)
		result <- value
		close(result)
	}()
	return result
}

func waitStructuredComponentStage(ctx context.Context, result <-chan []ComponentReport) ([]ComponentReport, bool) {
	if result == nil {
		return nil, true
	}
	select {
	case reports := <-result:
		return reports, true
	case <-ctx.Done():
		return nil, false
	}
}

func waitStructuredTaskBatch(ctx context.Context, result <-chan []structuredTaskResult) ([]structuredTaskResult, bool) {
	if result == nil {
		return nil, true
	}
	select {
	case reports := <-result:
		return reports, true
	case <-ctx.Done():
		return nil, false
	}
}

func waitStructuredTaskStage(ctx context.Context, result <-chan structuredTaskResult) (structuredTaskResult, bool) {
	if result == nil {
		return structuredTaskResult{}, true
	}
	select {
	case report := <-result:
		return report, true
	case <-ctx.Done():
		return structuredTaskResult{}, false
	}
}

func runStructuredConcurrentTasks(ctx context.Context, tasks []structuredComponentTask) []structuredTaskResult {
	if ctx.Err() != nil {
		results := make([]structuredTaskResult, 0, len(tasks))
		for _, task := range tasks {
			progressStarted(ctx, task.section)
			result := runStructuredTask(ctx, task)
			status, _ := contextProgressStatus(ctx)
			progressCompleted(ctx, task.section, status, ctx.Err().Error())
			results = append(results, result)
		}
		return results
	}
	channels := make([]<-chan structuredTaskResult, len(tasks))
	for index := range tasks {
		result := make(chan structuredTaskResult, 1)
		channels[index] = result
		task := tasks[index]
		go func() {
			value := structuredTaskResult{}
			defer func() {
				if recovered := recover(); recovered != nil {
					value = structuredTaskResult{status: ReportStatusError, reason: fmt.Sprintf("%s component panic", task.section)}
				}
				result <- value
				close(result)
			}()
			value = runStructuredTask(ctx, task)
		}()
	}
	results := make([]structuredTaskResult, 0, len(tasks))
	for index, channel := range channels {
		progressStarted(ctx, tasks[index].section)
		select {
		case result := <-channel:
			status, reason := structuredTaskResultStatus(result)
			if contextStatus, done := contextProgressStatus(ctx); done {
				status, reason = contextStatus, ctx.Err().Error()
			}
			progressCompleted(ctx, tasks[index].section, status, reason)
			results = append(results, result)
		case <-ctx.Done():
			status, _ := contextProgressStatus(ctx)
			progressCompleted(ctx, tasks[index].section, status, ctx.Err().Error())
			return results
		}
	}
	return results
}

func runStructuredTask(ctx context.Context, task structuredComponentTask) (result structuredTaskResult) {
	defer func() {
		if recover() != nil {
			result = structuredTaskResult{status: ReportStatusError, reason: fmt.Sprintf("%s component panic", task.section)}
		}
	}()
	if task.run == nil {
		return structuredTaskResult{status: ReportStatusUnavailable, reason: fmt.Sprintf("%s component runner unavailable", task.section)}
	}
	return task.run(ctx)
}

func structuredTaskResultStatus(result structuredTaskResult) (ReportStatus, string) {
	if result.status != "" {
		return result.status, result.reason
	}
	if len(result.components) > 0 {
		return aggregateComponentSectionStatus(result.components)
	}
	if result.tcp != nil {
		return tcpSectionStatus(result.tcp)
	}
	return ReportStatusOK, ""
}

func collectPublishedComponentReportsWithTCP(ctx context.Context, config *Config, inputs componentInputs) ([]ComponentReport, []TCPReport) {
	if ctx == nil {
		ctx = context.Background()
	}
	if config == nil {
		config = NewDefaultConfig()
	}
	plan := structuredCollectionPlan{
		fullConcurrent: config.Choice == "2",
		basics: func(stageCtx context.Context) []ComponentReport {
			if !config.BasicStatus {
				return nil
			}
			return []ComponentReport{collectComponentStep(stageCtx, "basics", func() ComponentReport {
				started := time.Now()
				report := basicssystem.CollectSystemReport(stageCtx)
				return componentPayload("basics", report.SchemaVersion, componentStatus(string(report.Availability)), started, report, nil)
			})}
		},
		hardware: func(stageCtx context.Context) []ComponentReport {
			return collectHardwareComponentReports(stageCtx, config, defaultHardwareComponentRunners())
		},
	}
	if config.Nt3Status && inputs.Network && len(inputs.ProvinceRoutes) > 0 {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "routes", run: func(taskCtx context.Context) structuredTaskResult {
			result := make([]ComponentReport, 0, 2)
			started := time.Now()
			routes := inputs.ProvinceRoutes
			targets := nt3model.BuildProvinceLatencyTargets(routes, config.Nt3CheckType)
			probeConfig := nt3.StandardProvinceLatencyConfig()
			if config.DeepMode {
				probeConfig = nt3.DeepProvinceLatencyConfig()
			}
			probes := nt3.RunProvinceLatency(taskCtx, targets, probeConfig)
			probeErr := taskCtx.Err()
			status := ReportStatusOK
			if probeErr != nil {
				if probeErr == context.DeadlineExceeded {
					status = ReportStatusTimeout
				} else {
					status = ReportStatusCanceled
				}
			}
			result = append(result, componentPayload("nt3.province_latency", "goecs.nt3/province-latency-v1", status, started, probes, nil))
			if config.DeepMode && taskCtx.Err() == nil {
				routeStarted := time.Now()
				routeConfig := nt3.DeepDetailedProvinceRouteConfig(nt3.NTraceProvinceTracer)
				routeConfig.IPVersion = config.Nt3CheckType
				routeConfig.Concurrency = 3
				routesReport, routeErr := nt3.RunDetailedProvinceRoutes(taskCtx, routes, routeConfig)
				routeStatus := detailedRouteComponentStatus(taskCtx, routesReport, routeErr)
				result = append(result, componentPayload("nt3.province_routes", "goecs.nt3/province-routes-v1", routeStatus, routeStarted, routesReport, routeErr))
			}
			return structuredTaskResult{components: result}
		}})
	}
	if config.PingTestStatus && inputs.Network && (len(inputs.ProvinceRoutes) > 0 || config.Language == "en" || config.PingScope == "international") {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "ping", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			targets := structuredPingTargets(config, inputs.ProvinceRoutes, inputs.SpeedNetwork == speedmodel.NetworkIPv6)
			probes := pingprobe.RunICMPProbes(taskCtx, targets, pingprobe.ICMPProbeConfig{Count: 3, Timeout: 5 * time.Second, Concurrency: 8})
			sortICMPResults(probes, config.PingSortOrder)
			report := componentPayload("ping.icmp", "goecs.ping/icmp-v1", pingComponentStatus(taskCtx, probes), started, probes, nil)
			report.Reason = pingComponentReason(probes, report.Status)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if config.TgdcTestStatus && inputs.Network {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "tgdc", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			targets := pingprobe.TelegramICMPTargets()
			if inputs.SpeedNetwork == speedmodel.NetworkIPv6 {
				targets = pingprobe.IPv6TelegramICMPTargets()
			}
			probes := pingprobe.RunICMPProbes(taskCtx, targets, pingprobe.ICMPProbeConfig{Count: 3, Timeout: 5 * time.Second, Concurrency: 5})
			report := componentPayload("ping.telegram", "goecs.ping/telegram-v1", pingComponentStatus(taskCtx, probes), started, probes, nil)
			report.Reason = pingComponentReason(probes, report.Status)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if config.WebTestStatus && inputs.Network {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "web", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			probes := pingprobe.RunWebsiteTCPProbes(taskCtx, pingprobe.TCPProbeConfig{Attempts: 3, Timeout: 5 * time.Second, Concurrency: 16})
			report := componentPayload("ping.web_tcp", "goecs.ping/web-tcp-v1", pingTCPComponentStatus(taskCtx, probes), started, probes, nil)
			report.Reason = pingTCPComponentReason(probes, report.Status)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if config.UtTestStatus && inputs.Network {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "media", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			report := withComponentDuration(collectMediaComponentWithMetadata(taskCtx, config, inputs.MediaProviders), started)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if config.SecurityTestStatus && inputs.Network {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "security", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			report := withComponentDuration(collectSecurityComponent(taskCtx, inputs.PublicIPv4, inputs.PublicIPv6, inputs.DNSBLZones), started)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if config.BacktraceStatus && inputs.Network {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "backtrace", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			report := withComponentDuration(collectBacktraceComponentWithRegistry(taskCtx, inputs.PublicIPv4, inputs.PublicIPv6, inputs.BGPASNMap, inputs.SpeedNetwork == speedmodel.NetworkIPv6), started)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if config.EmailTestStatus && inputs.Network {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "email", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			report := withComponentDuration(collectMailComponent(taskCtx, portemail.DefaultPlatformSpecs(), nil, nil, nil), started)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if inputs.Network {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "nat", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			version := gostunmodel.IPVersion
			if inputs.SpeedNetwork == speedmodel.NetworkIPv6 {
				version = "ipv6"
			}
			servers := gostunmodel.GetDefaultServers(version)
			if !config.DeepMode && len(servers) > 1 {
				servers = servers[:1]
			}
			report := collectSTUNComponent(taskCtx, stuncheck.ProbeConfig{
				Servers: servers, IPVersion: version,
				Timeout: 3 * time.Second, MaxConcurrent: 1,
			}, stuncheck.ProbeNAT)
			report = withComponentDuration(report, started)
			return structuredTaskResult{components: []ComponentReport{report}}
		}})
	}
	if config.TCPProbeStatus && inputs.Network && len(inputs.TCPTargets) > 0 {
		plan.concurrent = append(plan.concurrent, structuredComponentTask{section: "tcp", run: func(taskCtx context.Context) structuredTaskResult {
			reports := runTCPReports(taskCtx, inputs.TCPTargets, tcpProbeConfig{
				attempts: 3, timeout: 3 * time.Second, concurrency: 16,
				dial: (&net.Dialer{}).DialContext,
			})
			sortTCPReports(reports, config.TCPSortOrder)
			return structuredTaskResult{tcp: reports}
		}})
	}
	if config.SpeedTestStatus && inputs.Network {
		speedPreload := newStructuredSpeedPreload(config, inputs)
		plan.preload = func(taskCtx context.Context) {
			speedPreload.Start(taskCtx)
		}
		plan.speed = &structuredComponentTask{section: "speed", run: func(taskCtx context.Context) structuredTaskResult {
			started := time.Now()
			probedServers, privateRunner := speedPreload.Wait(taskCtx)
			if privateRunner == nil {
				privateRunner = privateSpeedRunnerForStructuredConfig(config)
			}
			report := withComponentDuration(collectSpeedComponentForConfigWithNetwork(taskCtx, config, inputs.SpeedtestServers, inputs.TransferTargets, inputs.SpeedNetwork, privateRunner, probedServers), started)
			return structuredTaskResult{components: []ComponentReport{report}}
		}}
	}
	sortStructuredNetworkTasks(plan.concurrent)
	return runStructuredCollectionPlan(ctx, plan)
}

func structuredPingTargets(config *Config, routes []nt3model.ProvinceRoute, ipv6Only bool) []pingprobe.ICMPTarget {
	if config == nil {
		config = NewDefaultConfig()
	}
	if config.Language == "en" || config.PingScope == "international" {
		if ipv6Only {
			return pingprobe.IPv6InternationalICMPTargets()
		}
		return pingprobe.InternationalICMPTargets()
	}
	return representativeICMPTargets(nt3model.BuildProvinceLatencyTargets(routes, config.Nt3CheckType), config.DeepMode)
}

func sortICMPResults(results []pingprobe.ICMPResult, order string) {
	sort.SliceStable(results, func(i, j int) bool {
		leftName := strings.ToLower(strings.TrimSpace(results[i].Target.Name))
		rightName := strings.ToLower(strings.TrimSpace(results[j].Target.Name))
		if order == "name" {
			return leftName < rightName
		}
		leftAvailable := results[i].Received > 0
		rightAvailable := results[j].Received > 0
		if leftAvailable != rightAvailable {
			return leftAvailable
		}
		if results[i].Mean != results[j].Mean {
			return results[i].Mean < results[j].Mean
		}
		return leftName < rightName
	})
}

// structuredOwnsHardware reports whether this build has the structured
// component APIs needed to execute hardware tests exactly once.
func structuredOwnsHardware() bool { return true }

func structuredOwnsNetwork() bool { return true }

func configureStructuredLogging(enabled bool) {
	unlockmodel.EnableLoger = enabled
	backtracemodel.EnableLoger = enabled
	basicmodel.EnableLoger = enabled
	cputestmodel.EnableLoger = enabled
	disk.EnableLoger = enabled
	gostunmodel.EnableLoger = enabled
	memory.EnableLoger = enabled
	nt3model.EnableLoger = enabled
	pingmodel.EnableLoger = enabled
	speedmodel.EnableLoger = enabled
}

func structuredIdentity(ctx context.Context) (string, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	type identityResult struct {
		version string
		address string
	}
	results := make(chan identityResult, 2)
	for _, probe := range []struct {
		version string
		network string
		url     string
	}{
		{version: "ipv4", network: "tcp4", url: "https://api4.ipify.org"},
		{version: "ipv6", network: "tcp6", url: "https://api6.ipify.org"},
	} {
		go func(probe struct{ version, network, url string }) {
			probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			transport := &http.Transport{DialContext: (&net.Dialer{}).DialContext}
			transport.DialContext = func(dialCtx context.Context, _, address string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(dialCtx, probe.network, address)
			}
			defer transport.CloseIdleConnections()
			request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probe.url, nil)
			if err != nil {
				results <- identityResult{version: probe.version}
				return
			}
			response, err := (&http.Client{Transport: transport}).Do(request)
			if err != nil {
				results <- identityResult{version: probe.version}
				return
			}
			defer response.Body.Close()
			address := ""
			if response.StatusCode == http.StatusOK {
				address = readPublicIP(response.Body, probe.version)
			}
			results <- identityResult{version: probe.version, address: address}
		}(probe)
	}
	var ipv4, ipv6 string
	for range 2 {
		select {
		case result := <-results:
			if result.version == "ipv4" {
				ipv4 = result.address
			} else {
				ipv6 = result.address
			}
		case <-ctx.Done():
			return ipv4, ipv6
		}
	}
	return ipv4, ipv6
}

func readPublicIP(body io.Reader, version string) string {
	const limit = 128
	buffer, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(buffer) > limit {
		return ""
	}
	address := strings.TrimSpace(string(buffer))
	parsed := net.ParseIP(address)
	if parsed == nil || (version == "ipv4") != (parsed.To4() != nil) {
		return ""
	}
	return address
}

func mergeComponentTCPTargets(targets []TCPTarget) []TCPTarget {
	merged := append([]TCPTarget(nil), targets...)
	seen := make(map[string]struct{}, len(merged))
	for _, target := range merged {
		key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target.Host), ".")) + fmt.Sprintf(":%d", target.Port)
		seen[key] = struct{}{}
	}
	for _, target := range pingmodel.AllTCPTargets() {
		key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target.Host), ".")) + fmt.Sprintf(":%d", target.Port)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, TCPTarget{
			ID: targetID(target.Name, target.Host, target.Port), Name: target.Name,
			Host: target.Host, Port: target.Port, Category: target.Category,
		})
	}
	return merged
}

func targetID(name, host string, port int) string {
	value := strings.ToLower(strings.TrimSpace(name))
	value = strings.NewReplacer(" ", "-", "/", "-", "_", "-").Replace(value)
	value = strings.Trim(value, "-")
	if value != "" {
		return value
	}
	return strings.ToLower(strings.TrimSpace(host)) + fmt.Sprintf("-%d", port)
}

func representativeICMPTargets(targets []nt3model.ProvinceLatencyTarget, deep bool) []pingprobe.ICMPTarget {
	result := make([]pingprobe.ICMPTarget, 0, len(targets))
	seen := make(map[string]struct{})
	for _, target := range targets {
		key := target.Carrier + ":" + target.IPVersion
		if !deep {
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
		}
		result = append(result, pingprobe.ICMPTarget{
			ID:   target.ProvinceCode + "-" + target.Carrier + "-" + target.IPVersion,
			Name: target.ProvinceName + " " + target.Carrier,
			Host: target.Host, IPVersion: target.IPVersion,
		})
	}
	return result
}

func pingComponentStatus(ctx context.Context, results []pingprobe.ICMPResult) ReportStatus {
	if status, done := contextComponentStatus(ctx); done {
		return status
	}
	if len(results) == 0 {
		return ReportStatusUnavailable
	}
	ok, partial := 0, 0
	for _, result := range results {
		if result.Status == "ok" {
			ok++
		} else if result.Status == "partial" {
			partial++
		}
	}
	if ok == len(results) {
		return ReportStatusOK
	}
	if ok+partial > 0 {
		return ReportStatusPartial
	}
	return ReportStatusUnavailable
}

func pingTCPComponentStatus(ctx context.Context, results []pingprobe.TCPResult) ReportStatus {
	if status, done := contextComponentStatus(ctx); done {
		return status
	}
	if len(results) == 0 {
		return ReportStatusUnavailable
	}
	successful, attempts := 0, 0
	for _, result := range results {
		successful += result.Successful
		attempts += result.Attempts
	}
	if attempts == 0 || successful == 0 {
		return ReportStatusUnavailable
	}
	if successful < attempts {
		return ReportStatusPartial
	}
	return ReportStatusOK
}

func pingComponentReason(results []pingprobe.ICMPResult, status ReportStatus) string {
	if status == ReportStatusOK {
		return ""
	}
	received, sent := 0, 0
	for _, result := range results {
		received += result.Received
		sent += result.Sent
	}
	if sent == 0 {
		return string(status)
	}
	return fmt.Sprintf("%d/%d ICMP replies received", received, sent)
}

func pingTCPComponentReason(results []pingprobe.TCPResult, status ReportStatus) string {
	if status == ReportStatusOK {
		return ""
	}
	successful, attempts := 0, 0
	for _, result := range results {
		successful += result.Successful
		attempts += result.Attempts
	}
	if attempts == 0 {
		return string(status)
	}
	return fmt.Sprintf("%d/%d TCP handshakes succeeded", successful, attempts)
}

type hardwareComponentRunners struct {
	CPU               func(context.Context, cpu.StructuredConfig) cpu.StructuredResult
	Memory            func(context.Context, memory.BenchmarkConfig) (memory.BenchmarkResult, error)
	Disk              func(context.Context, disk.MatrixConfig) disk.MatrixResult
	DiskDD            func(context.Context, string, bool, string) string
	DeepDisk          func(context.Context, disk.MatrixConfig) disk.MatrixResult
	DiscoverDiskPaths func() (disk.TestPathInfo, error)
	DeepMultiDisk     func(context.Context, []string, disk.MatrixConfig) disk.MultiPathResult
	Burn              func(context.Context, cpu.BurnConfig) cpu.BurnResult
}

type diskComponentPayload struct {
	disk.MatrixResult
	Method       string                `json:"method"`
	LegacyOutput string                `json:"legacy_output,omitempty"`
	Attempts     []diskAttemptEvidence `json:"attempts,omitempty"`
}

type diskAttemptEvidence struct {
	Method string       `json:"method"`
	Status ReportStatus `json:"status"`
	Reason string       `json:"reason,omitempty"`
}

func defaultHardwareComponentRunners() hardwareComponentRunners {
	return hardwareComponentRunners{
		CPU: cpu.RunStructured, Memory: memory.RunBenchmark,
		Disk: disk.RunStandardFioMatrix, DiskDD: disk.DDTestContext, DeepDisk: disk.RunDeepFioMatrix,
		DiscoverDiskPaths: disk.DiscoverTestPaths, DeepMultiDisk: disk.RunDeepMultiPathMatrix,
		Burn: cpu.RunBurn,
	}
}

func withDeepHardwareRunnerDefaults(runners hardwareComponentRunners) hardwareComponentRunners {
	if runners.DiscoverDiskPaths == nil {
		runners.DiscoverDiskPaths = disk.DiscoverTestPaths
	}
	if runners.DeepMultiDisk == nil {
		runners.DeepMultiDisk = disk.RunDeepMultiPathMatrix
	}
	if runners.Burn == nil {
		runners.Burn = cpu.RunBurn
	}
	return runners
}

func collectHardwareComponentReports(parent context.Context, config *Config, runners hardwareComponentRunners) []ComponentReport {
	if config == nil || shouldSkipStructuredHardware(parent) || (!config.CpuTestStatus && !config.MemoryTestStatus && !config.DiskTestStatus && !hasExplicitDeepHardware(config)) {
		return nil
	}
	hardwareCtx, cancel := hardwareStageContext(parent, config.HardwareBudget)
	defer cancel()
	runners = withDeepHardwareRunnerDefaults(runners)
	reports := make([]ComponentReport, 0, 3)
	if config.CpuTestStatus {
		progressStarted(parent, "cpu")
		started := time.Now()
		if report, complete := canceledHardwareComponent(hardwareCtx, "cputest", "goecs.cpu/v1", started); complete {
			reports = append(reports, report)
		} else if runners.CPU == nil {
			reports = append(reports, componentPayload("cputest", "goecs.cpu/v1", ReportStatusUnavailable, started, nil, errors.New("CPU structured runner unavailable")))
		} else {
			cpuConfig := cpu.StructuredConfig{Threads: runtime.NumCPU(), Duration: 5 * time.Second, MaxPrime: 10000}
			if config.DeepMode {
				cpuConfig.Duration = 20 * time.Second
				cpuConfig.MaxPrime = 50000
				if config.DeepBurnDuration > 0 {
					cpuConfig.Duration = config.DeepBurnDuration
				}
			}
			benchmark := runners.CPU(hardwareCtx, cpuConfig)
			reports = append(reports, hardwareComponentPayload(hardwareCtx, "cputest", benchmark.SchemaVersion, benchmark.Status, started, benchmark, nil))
		}
		last := reports[len(reports)-1]
		progressCompleted(parent, "cpu", last.Status, last.Reason)
	}
	if config.MemoryTestStatus {
		progressStarted(parent, "memory")
		started := time.Now()
		if report, complete := canceledHardwareComponent(hardwareCtx, "memorytest", "goecs.memory/v1", started); complete {
			reports = append(reports, report)
		} else if runners.Memory == nil {
			reports = append(reports, componentPayload("memorytest", "goecs.memory/v1", ReportStatusUnavailable, started, nil, errors.New("memory structured runner unavailable")))
		} else {
			memoryConfig := memory.DefaultBenchmarkConfig()
			if config.DeepMode {
				memoryConfig.WorkingSetBytes = 256 << 20
				memoryConfig.Iterations = 8
			}
			benchmark, err := runners.Memory(hardwareCtx, memoryConfig)
			reports = append(reports, hardwareComponentPayload(hardwareCtx, "memorytest", benchmark.SchemaVersion, string(benchmark.Status), started, benchmark, err))
		}
		last := reports[len(reports)-1]
		progressCompleted(parent, "memory", last.Status, last.Reason)
	}
	if config.DiskTestStatus {
		progressStarted(parent, "disk")
		started := time.Now()
		if report, complete := canceledHardwareComponent(hardwareCtx, "disktest", "goecs.disk/v1", started); complete {
			reports = append(reports, report)
		} else {
			path := config.DiskTestPath
			if path == "" {
				path = os.TempDir()
			}
			if absolute, err := filepath.Abs(path); err == nil {
				path = absolute
			}
			sizeBytes := int64(16 << 20)
			diskRunner := runners.Disk
			if config.DeepMode {
				sizeBytes = 256 << 20
				if runners.DeepDisk != nil {
					diskRunner = runners.DeepDisk
				}
			}
			matrixConfig := disk.MatrixConfig{Path: path, SizeBytes: sizeBytes, MaxDuration: config.HardwareBudget}
			fioReport := func() ComponentReport {
				if diskRunner == nil {
					return componentPayload("disktest", "goecs.disk/v1", ReportStatusUnavailable, started, nil, errors.New("fio structured runner unavailable"))
				}
				matrix := diskRunner(hardwareCtx, matrixConfig)
				if strings.EqualFold(strings.TrimSpace(matrix.Status), "ok") && len(matrix.Metrics) == 0 {
					matrix.Status = "unavailable"
					matrix.Error = "fio_output_empty"
				}
				payload := diskComponentPayload{MatrixResult: matrix, Method: "fio"}
				report := hardwareComponentPayload(hardwareCtx, "disktest", matrix.SchemaVersion, matrix.Status, started, payload, nil)
				if report.Reason == "" && matrix.Status != "ok" {
					report.Reason = sanitizePublicText(matrix.Error)
				}
				return report
			}
			ddReport := func() ComponentReport {
				if runners.DiskDD == nil {
					return componentPayload("disktest", "goecs.disk/v1", ReportStatusUnavailable, started, nil, errors.New("dd structured runner unavailable"))
				}
				if hardwareCtx.Err() != nil {
					status, _ := contextComponentStatus(hardwareCtx)
					return componentPayload("disktest", "goecs.disk/v1", status, started, nil, hardwareCtx.Err())
				}
				output := runners.DiskDD(hardwareCtx, config.Language, config.DiskMultiCheck, config.DiskTestPath)
				status, reason := legacyDiskOutputStatus(output)
				payload := diskComponentPayload{
					MatrixResult: disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: status, DurationMS: time.Since(started).Milliseconds(), Error: reason},
					Method:       "dd", LegacyOutput: output,
				}
				report := hardwareComponentPayload(hardwareCtx, "disktest", "goecs.disk/v1", status, started, payload, nil)
				if report.Reason == "" && reason != "" {
					report.Reason = reason
				}
				return report
			}
			method := strings.ToLower(strings.TrimSpace(config.DiskTestMethod))
			var report ComponentReport
			if method == "dd" {
				report = ddReport()
				if diskReportAllowsFallback(report) && config.AutoChangeDiskMethod {
					first := report
					report = fioReport()
					if diskReportAllowsFallback(report) {
						report = withDiskAttemptEvidence(report, first, report)
					}
				}
			} else {
				report = fioReport()
				if diskReportAllowsFallback(report) && config.AutoChangeDiskMethod {
					first := report
					report = ddReport()
					if diskReportAllowsFallback(report) {
						report = withDiskAttemptEvidence(report, first, report)
					}
				}
			}
			reports = append(reports, report)
		}
		last := reports[len(reports)-1]
		progressCompleted(parent, "disk", last.Status, last.Reason)
	}
	if config.DeepMode {
		progressStarted(parent, "deep_hardware")
		deepReports := collectExplicitDeepHardwareReportsWithRunners(hardwareCtx, config, runners)
		reports = append(reports, deepReports...)
		deepStatus, deepReason := aggregateComponentSectionStatus(deepReports)
		progressCompleted(parent, "deep_hardware", deepStatus, deepReason)
	}
	return reports
}

func hasExplicitDeepHardware(config *Config) bool {
	return config != nil && config.DeepMode && (config.DiskMultiCheck || strings.TrimSpace(config.DeepDiskPaths) != "" ||
		strings.TrimSpace(config.DeepSMARTDevices) != "" || config.DeepBurnDuration > 0 || strings.TrimSpace(config.DeepGPUDevice) != "")
}

func hardwareComponentStatus(ctx context.Context, raw string) ReportStatus {
	if status, done := contextComponentStatus(ctx); done {
		return status
	}
	return componentStatus(raw)
}

type smartSelfTestPayload struct {
	SchemaVersion string                        `json:"schema_version"`
	Results       []basicssystem.DeepToolResult `json:"results"`
}

func collectExplicitDeepHardwareReports(ctx context.Context, config *Config) []ComponentReport {
	return collectExplicitDeepHardwareReportsWithRunners(ctx, config, defaultHardwareComponentRunners())
}

func collectExplicitDeepHardwareReportsWithRunners(ctx context.Context, config *Config, runners hardwareComponentRunners) []ComponentReport {
	if config == nil || !config.DeepMode {
		return nil
	}
	runners = withDeepHardwareRunnerDefaults(runners)
	result := make([]ComponentReport, 0, 4)

	started := time.Now()
	paths := splitExplicitTargets(config.DeepDiskPaths)
	if strings.ToLower(strings.TrimSpace(config.DiskTestMethod)) == "dd" {
		report := skippedDeepComponent("disktest.deep_multi", "goecs.disk/deep-multi-v1", started)
		report.Reason = "deep_fio_required"
		result = append(result, report)
		paths = nil
	} else if len(paths) == 0 && config.DiskMultiCheck {
		if discovered, err := runners.DiscoverDiskPaths(); err == nil {
			paths = discovered.MountPoints
		}
	}
	if len(result) == 0 {
		if len(paths) == 0 {
			result = append(result, skippedDeepComponent("disktest.deep_multi", "goecs.disk/deep-multi-v1", started))
		} else {
			matrix := runners.DeepMultiDisk(ctx, paths, disk.MatrixConfig{SizeBytes: 256 << 20, MaxDuration: config.HardwareBudget})
			report := hardwareComponentPayload(ctx, "disktest.deep_multi", matrix.SchemaVersion, matrix.Status, started, matrix, nil)
			if report.Reason == "" && matrix.Status != "ok" {
				report.Reason = sanitizePublicText(matrix.Error)
			}
			result = append(result, report)
		}
	}

	started = time.Now()
	devices := splitExplicitTargets(config.DeepSMARTDevices)
	if len(devices) == 0 {
		result = append(result, skippedDeepComponent("basics.smart_selftest", "goecs.smart/selftest-v1", started))
	} else {
		payload := smartSelfTestPayload{SchemaVersion: "goecs.smart/selftest-v1", Results: make([]basicssystem.DeepToolResult, 0, len(devices))}
		for _, device := range devices {
			if ctx.Err() != nil {
				break
			}
			payload.Results = append(payload.Results, basicssystem.RunSMARTSelfTest(ctx, device))
		}
		status := aggregateDeepToolStatus(ctx, payload.Results)
		result = append(result, hardwareComponentPayload(ctx, "basics.smart_selftest", payload.SchemaVersion, string(status), started, payload, nil))
	}

	started = time.Now()
	if !config.CpuTestStatus && config.DeepBurnDuration > 0 {
		burn := runners.Burn(ctx, cpu.BurnConfig{Threads: runtime.NumCPU(), Duration: config.DeepBurnDuration, MaxPrime: 50000})
		result = append(result, hardwareComponentPayload(ctx, "cputest.burn", burn.SchemaVersion, burn.Status, started, burn, nil))
	}

	started = time.Now()
	if strings.TrimSpace(config.DeepGPUDevice) == "" {
		result = append(result, skippedDeepComponent("basics.gpu_compute", "goecs.gpu/compute-v1", started))
	} else {
		compute := basicssystem.RunGPUCompute(ctx, config.DeepGPUDevice)
		result = append(result, hardwareComponentPayload(ctx, "basics.gpu_compute", compute.SchemaVersion, compute.Status, started, compute, nil))
	}
	return result
}

func skippedDeepComponent(name, schema string, started time.Time) ComponentReport {
	report := componentPayload(name, schema, ReportStatusSkipped, started, map[string]any{"requested": false}, nil)
	report.Reason = "explicit deep target not configured"
	return report
}

func splitExplicitTargets(value string) []string {
	seen := make(map[string]struct{})
	result := make([]string, 0)
	for _, item := range strings.Split(value, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, exists := seen[item]; exists {
			continue
		}
		seen[item] = struct{}{}
		result = append(result, item)
	}
	return result
}

func aggregateDeepToolStatus(ctx context.Context, results []basicssystem.DeepToolResult) ReportStatus {
	if status, done := contextComponentStatus(ctx); done {
		return status
	}
	if len(results) == 0 {
		return ReportStatusSkipped
	}
	ok, skipped := 0, 0
	for _, result := range results {
		if result.Status == "ok" {
			ok++
		} else if result.Status == "skipped" {
			skipped++
		}
	}
	if ok == len(results) {
		return ReportStatusOK
	}
	if skipped == len(results) {
		return ReportStatusSkipped
	}
	if ok > 0 {
		return ReportStatusPartial
	}
	return ReportStatusUnavailable
}

func hardwareComponentPayload(ctx context.Context, name, schema, raw string, started time.Time, payload any, err error) ComponentReport {
	report := componentPayload(name, schema, hardwareComponentStatus(ctx, raw), started, payload, err)
	if report.Reason == "" && report.Status != ReportStatusOK && ctx != nil && ctx.Err() != nil {
		report.Reason = ctx.Err().Error()
	}
	return report
}

func legacyDiskOutputStatus(output string) (string, string) {
	normalized := strings.ToLower(strings.TrimSpace(output))
	if normalized == "" || normalized == "disk test unavailable" || normalized == "硬盘测试不可用" || !legacyDiskResultUsable(output) {
		return "unavailable", "dd_output_unavailable"
	}
	for _, marker := range []string{"write failed", "read failed", "unable to parse", "写入失败", "读取失败", "无法解析"} {
		if strings.Contains(normalized, marker) {
			return "partial", "dd_partial_failure"
		}
	}
	return "ok", ""
}

func legacyDiskResultUsable(output string) bool {
	normalized := strings.ToLower(output)
	for _, unit := range []string{"kb/s", "mb/s", "gb/s", "tb/s", "kib/s", "mib/s", "gib/s", "tib/s"} {
		if strings.Contains(normalized, unit) {
			return true
		}
	}
	return false
}

func diskReportAllowsFallback(report ComponentReport) bool {
	return report.Status == ReportStatusUnavailable || report.Status == ReportStatusError || report.Status == ReportStatusTimeout
}

func withDiskAttemptEvidence(report ComponentReport, attempts ...ComponentReport) ComponentReport {
	payload := diskComponentPayload{}
	_ = json.Unmarshal(report.Payload, &payload)
	if payload.SchemaVersion == "" {
		payload.SchemaVersion = "goecs.disk/v1"
	}
	if payload.Status == "" {
		payload.Status = string(report.Status)
	}
	if payload.Error == "" {
		payload.Error = sanitizePublicText(report.Reason)
	}
	payload.Attempts = make([]diskAttemptEvidence, 0, len(attempts))
	for _, attempt := range attempts {
		attemptPayload := diskComponentPayload{}
		_ = json.Unmarshal(attempt.Payload, &attemptPayload)
		method := strings.ToLower(strings.TrimSpace(attemptPayload.Method))
		if method == "" {
			continue
		}
		reason := sanitizePublicText(attempt.Reason)
		if reason == "" {
			reason = sanitizePublicText(attemptPayload.Error)
		}
		payload.Attempts = append(payload.Attempts, diskAttemptEvidence{Method: method, Status: attempt.Status, Reason: reason})
	}
	if encoded, err := json.Marshal(payload); err == nil {
		report.Payload = encoded
	}
	return report
}

// hardwareStageContext is separate from the network task contexts. CPU,
// memory, and disk are one standard stage and consume only the caller's
// optional hardware budget; zero inherits the global run context unchanged.
func hardwareStageContext(parent context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if budget <= 0 {
		return parent, func() {}
	}
	return context.WithTimeout(parent, budget)
}

// canceledHardwareComponent records components that were enabled but could
// not start because the shared stage budget or parent context had expired.
// The second return value tells the caller to skip the underlying benchmark.
func canceledHardwareComponent(ctx context.Context, name, schema string, started time.Time) (ComponentReport, bool) {
	if ctx == nil || ctx.Err() == nil {
		return ComponentReport{}, false
	}
	status, _ := contextComponentStatus(ctx)
	if status == ReportStatusOK {
		status = ReportStatusCanceled
	}
	report := componentPayload(name, schema, status, started, nil, nil)
	report.Reason = ctx.Err().Error()
	return report, true
}

func detailedRouteComponentStatus(ctx context.Context, results []nt3.DetailedProvinceRouteResult, err error) ReportStatus {
	if err != nil {
		return ReportStatusError
	}
	if ctx != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ReportStatusTimeout
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return ReportStatusCanceled
		}
	}
	if len(results) == 0 {
		return ReportStatusUnavailable
	}
	ok, degraded := 0, 0
	for _, result := range results {
		if result.Status == nt3.ProvinceRouteStatusOK {
			ok++
		} else {
			degraded++
		}
	}
	if ok == len(results) {
		return ReportStatusOK
	}
	if ok > 0 || degraded > 0 {
		return ReportStatusPartial
	}
	return ReportStatusUnavailable
}

type backtraceRunner func(context.Context, string, bgptools.IPBGPReportConfig) (*bgptools.IPBGPReport, error)

type backtraceConfigFactory func() bgptools.IPBGPReportConfig
type backtraceRouteRunner func(context.Context, backtraceroute.RouteReportConfig) backtraceroute.RouteReport

func defaultBacktraceConfig() bgptools.IPBGPReportConfig {
	return bgptools.IPBGPReportConfig{
		Timeout: 20 * time.Second, FetchGeofeed: true,
		EnableWHOISFallback: true, WHOISTimeout: 3 * time.Second,
		ResolveASN: bgptools.ResolveOriginASN,
	}
}

func collectBacktraceComponent(ctx context.Context, ipv4, ipv6 string) ComponentReport {
	return collectBacktraceComponentWithData(ctx, ipv4, ipv6, nil)
}

func collectBacktraceComponentWithRunner(ctx context.Context, ipv4, ipv6 string, runner backtraceRunner) ComponentReport {
	return collectBacktraceComponentWithRunnerAndData(ctx, ipv4, ipv6, nil, runner)
}

func collectBacktraceComponentWithData(ctx context.Context, ipv4, ipv6 string, asnData []byte) ComponentReport {
	return collectBacktraceComponentWithRunnerAndData(ctx, ipv4, ipv6, asnData, bgptools.QueryIPBGPReport)
}

func collectBacktraceComponentWithRegistry(ctx context.Context, ipv4, ipv6 string, entries []bgptools.ASNMetadata, ipv6Only bool) ComponentReport {
	registry := make(map[string]string, len(entries))
	for _, entry := range entries {
		if entry.ASN != 0 && strings.TrimSpace(entry.Name) != "" {
			registry[strconv.FormatUint(uint64(entry.ASN), 10)] = strings.TrimSpace(entry.Name)
		}
	}
	runRoutes := backtraceroute.RunRouteReport
	if ipv6Only {
		runRoutes = func(ctx context.Context, config backtraceroute.RouteReportConfig) backtraceroute.RouteReport {
			config.Targets = tests.IPv6BacktraceTargets()
			return backtraceroute.RunRouteReport(ctx, config)
		}
	}
	return collectBacktraceComponentWithRegistryAndRoute(ctx, ipv4, ipv6, registry, bgptools.QueryIPBGPReport, nil, runRoutes)
}

type asnMetadata struct {
	ASN  string `json:"asn"`
	Name string `json:"name"`
}

type asnRegistryUsage struct {
	SourceCount int           `json:"source_count"`
	Matched     []asnMetadata `json:"matched,omitempty"`
}

func collectBacktraceComponentWithRunnerAndData(ctx context.Context, ipv4, ipv6 string, asnData []byte, runner backtraceRunner) ComponentReport {
	return collectBacktraceComponentWithDependencies(ctx, ipv4, ipv6, asnData, runner, nil)
}

func collectBacktraceComponentWithDependencies(ctx context.Context, ipv4, ipv6 string, asnData []byte, runner backtraceRunner, configFactory backtraceConfigFactory) ComponentReport {
	asnRegistry, registryErr := parseASNRegistry(asnData)
	if registryErr != nil {
		return componentPayload("backtrace.ip_bgp", "goecs.backtrace/v1", ReportStatusError, time.Now(), nil, registryErr)
	}
	return collectBacktraceComponentWithRegistryAndDependencies(ctx, ipv4, ipv6, asnRegistry, runner, configFactory)
}

func collectBacktraceComponentWithRegistryAndDependencies(ctx context.Context, ipv4, ipv6 string, asnRegistry map[string]string, runner backtraceRunner, configFactory backtraceConfigFactory) ComponentReport {
	return collectBacktraceComponentWithRegistryAndRoute(ctx, ipv4, ipv6, asnRegistry, runner, configFactory, nil)
}

func collectBacktraceComponentWithRegistryAndRoute(ctx context.Context, ipv4, ipv6 string, asnRegistry map[string]string, runner backtraceRunner, configFactory backtraceConfigFactory, routeRunner backtraceRouteRunner) ComponentReport {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if runner == nil {
		runner = bgptools.QueryIPBGPReport
	}
	if configFactory == nil {
		configFactory = defaultBacktraceConfig
	}
	addresses := make([]string, 0, 2)
	for _, ip := range []string{strings.TrimSpace(ipv4), strings.TrimSpace(ipv6)} {
		if net.ParseIP(ip) != nil {
			addresses = append(addresses, ip)
		}
	}
	if len(addresses) == 0 {
		payload := map[string]any{"schema_version": "goecs.backtrace/v2", "reports": []any{}}
		report := componentPayload("backtrace.ip_bgp", "goecs.backtrace/v2", ReportStatusUnavailable, started, payload, nil)
		report.Reason = "no valid public IP address"
		return report
	}
	reports := make([]*bgptools.IPBGPReport, len(addresses))
	errorsByIndex := make([]error, len(addresses))
	var returnRoutes *backtraceroute.RouteReport
	var wg sync.WaitGroup
	for index, ip := range addresses {
		wg.Add(1)
		go func(index int, ip string) {
			defer wg.Done()
			reports[index], errorsByIndex[index] = runner(ctx, ip, configFactory())
		}(index, ip)
	}
	if routeRunner != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			routes := routeRunner(ctx, backtraceroute.RouteReportConfig{
				EnableIPv6: net.ParseIP(strings.TrimSpace(ipv6)) != nil,
				Attempts:   3,
				Timeout:    15 * time.Second,
			})
			returnRoutes = &routes
		}()
	}
	wg.Wait()
	payload := struct {
		SchemaVersion string                      `json:"schema_version"`
		Reports       []*bgptools.IPBGPReport     `json:"reports"`
		ASNRegistry   asnRegistryUsage            `json:"asn_registry"`
		ReturnRoutes  *backtraceroute.RouteReport `json:"return_routes,omitempty"`
	}{SchemaVersion: "goecs.backtrace/v2", Reports: reports, ASNRegistry: buildASNRegistryUsage(asnRegistry, reports), ReturnRoutes: returnRoutes}
	valid, degraded := 0, 0
	for index, report := range reports {
		if report == nil {
			degraded++
			if errorsByIndex[index] != nil {
				if errors.Is(errorsByIndex[index], context.DeadlineExceeded) {
					degraded++
				}
			}
			continue
		}
		switch report.Status {
		case bgptools.ReportAvailable:
			valid++
		default:
			degraded++
		}
	}
	routeAvailable, routeTotal := routeAvailability(returnRoutes)
	if routeTotal > 0 && routeAvailable < routeTotal {
		degraded += routeTotal - routeAvailable
	}
	status := ReportStatusUnavailable
	if valid > 0 && degraded == 0 {
		status = ReportStatusOK
	} else if valid > 0 {
		status = ReportStatusPartial
	} else if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = ReportStatusTimeout
		} else {
			status = ReportStatusCanceled
		}
	} else if degraded > 0 {
		status = ReportStatusPartial
	}
	result := componentPayload("backtrace.ip_bgp", payload.SchemaVersion, status, started, payload, nil)
	if result.Status != ReportStatusOK {
		if routeTotal > 0 {
			result.Reason = fmt.Sprintf("%d/%d IP/BGP reports and %d/%d return routes available", valid, len(reports), routeAvailable, routeTotal)
		} else {
			result.Reason = fmt.Sprintf("%d/%d IP/BGP reports available", valid, len(reports))
		}
	}
	return result
}

func routeAvailability(report *backtraceroute.RouteReport) (int, int) {
	if report == nil {
		return 0, 0
	}
	available := 0
	for _, target := range report.Targets {
		if target.Status == backtraceroute.RouteProbeAvailable {
			available++
		}
	}
	return available, len(report.Targets)
}

func parseASNRegistry(data []byte) (map[string]string, error) {
	registry := make(map[string]string)
	if len(data) == 0 {
		return registry, nil
	}
	var entries []struct {
		ASN  json.Number `json:"asn"`
		Name string      `json:"name"`
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("decode BGP ASN metadata: %w", err)
	}
	for _, entry := range entries {
		asn := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(entry.ASN.String())), "AS")
		if asn == "" || strings.TrimSpace(entry.Name) == "" {
			continue
		}
		if number, err := strconv.ParseUint(asn, 10, 32); err == nil && number > 0 {
			registry[strconv.FormatUint(number, 10)] = strings.TrimSpace(entry.Name)
		}
	}
	return registry, nil
}

func buildASNRegistryUsage(registry map[string]string, reports []*bgptools.IPBGPReport) asnRegistryUsage {
	usage := asnRegistryUsage{SourceCount: len(registry)}
	seen := make(map[string]struct{})
	add := func(asn string) {
		asn = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(asn)), "AS")
		name, exists := registry[asn]
		if !exists {
			return
		}
		if _, exists := seen[asn]; exists {
			return
		}
		seen[asn] = struct{}{}
		usage.Matched = append(usage.Matched, asnMetadata{ASN: asn, Name: name})
	}
	for _, report := range reports {
		if report == nil {
			continue
		}
		add(report.ASN)
		if report.Relationships == nil {
			continue
		}
		for _, entries := range [][]bgptools.ASNRelationship{report.Relationships.Upstreams, report.Relationships.Peers, report.Relationships.IXPs} {
			for _, entry := range entries {
				add(entry.ASN)
			}
		}
	}
	sort.Slice(usage.Matched, func(i, j int) bool { return usage.Matched[i].ASN < usage.Matched[j].ASN })
	return usage
}

type mediaComponentPayload struct {
	SchemaVersion string                            `json:"schema_version"`
	Selection     string                            `json:"selection"`
	IPVersion     string                            `json:"ip_version"`
	Results       []unlockexecutor.StructuredResult `json:"results"`
	Registry      mediaRegistryUsage                `json:"registry"`
	Error         string                            `json:"error,omitempty"`
}

type mediaProviderMetadata struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Groups       []string `json:"groups"`
	SupportsIPv6 bool     `json:"supports_ipv6"`
	Category     string   `json:"category,omitempty"`
	Aliases      []string `json:"aliases,omitempty"`
}

type mediaRegistryUsage struct {
	SourceCount int                     `json:"source_count"`
	Matched     []mediaProviderMetadata `json:"matched,omitempty"`
	Missing     []string                `json:"missing,omitempty"`
}

func collectMediaComponent(ctx context.Context, config *Config) ComponentReport {
	return collectMediaComponentWithRegistry(ctx, config, nil)
}

func collectMediaComponentWithRegistry(ctx context.Context, config *Config, metadata []byte) ComponentReport {
	if config == nil {
		config = NewDefaultConfig()
	}
	return collectMediaComponentWithRegistryRunner(ctx, unlockexecutor.RunOptions{
		Selection: config.UnlockTestRegion, IPVersion: config.UnlockTestIPVersion,
		Interface: config.UnlockTestInterface, DNSServers: config.UnlockTestDNSServers,
		HTTPProxy: config.UnlockTestHTTPProxy, SOCKSProxy: config.UnlockTestSOCKSProxy,
		Concurrency: config.UnlockTestConcurrency, IncludeHeads: false,
	}, metadata, unlockexecutor.RunStructured)
}

func collectMediaComponentWithMetadata(ctx context.Context, config *Config, metadata []unlockexecutor.ProviderMetadata) ComponentReport {
	if config == nil {
		config = NewDefaultConfig()
	}
	registry := make(map[string]mediaProviderMetadata, len(metadata))
	for _, entry := range metadata {
		converted := mediaProviderMetadata{Name: strings.TrimSpace(entry.Name), Category: strings.TrimSpace(entry.Category), Aliases: append([]string(nil), entry.Aliases...)}
		if converted.Name == "" {
			continue
		}
		registry[strings.ToLower(converted.Name)] = converted
		for _, alias := range converted.Aliases {
			alias = strings.ToLower(strings.TrimSpace(alias))
			if alias != "" {
				registry[alias] = converted
			}
		}
	}
	return collectMediaComponentWithParsedRegistryRunner(ctx, unlockexecutor.RunOptions{
		Selection: config.UnlockTestRegion, IPVersion: config.UnlockTestIPVersion,
		Interface: config.UnlockTestInterface, DNSServers: config.UnlockTestDNSServers,
		HTTPProxy: config.UnlockTestHTTPProxy, SOCKSProxy: config.UnlockTestSOCKSProxy,
		Concurrency: config.UnlockTestConcurrency, IncludeHeads: false,
	}, registry, unlockexecutor.RunStructured)
}

type mediaRunner func(context.Context, unlockexecutor.RunOptions) ([]unlockexecutor.StructuredResult, error)

func collectMediaComponentWithRunner(ctx context.Context, options unlockexecutor.RunOptions, runner mediaRunner) ComponentReport {
	return collectMediaComponentWithRegistryRunner(ctx, options, nil, runner)
}

func collectMediaComponentWithRegistryRunner(ctx context.Context, options unlockexecutor.RunOptions, metadata []byte, runner mediaRunner) ComponentReport {
	registry, registryErr := parseMediaRegistry(metadata)
	if registryErr != nil {
		return componentPayload("unlocktests.media", "goecs.unlocktests/media-v1", ReportStatusError, time.Now(), nil, registryErr)
	}
	return collectMediaComponentWithParsedRegistryRunner(ctx, options, registry, runner)
}

func collectMediaComponentWithParsedRegistryRunner(ctx context.Context, options unlockexecutor.RunOptions, registry map[string]mediaProviderMetadata, runner mediaRunner) ComponentReport {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if status, canceled := contextComponentStatus(ctx); canceled {
		return componentPayload("unlocktests.media", "goecs.unlocktests/media-v1", status, started, mediaComponentPayload{
			SchemaVersion: "goecs.unlocktests/media-v1", Selection: options.Selection, IPVersion: options.IPVersion,
			Registry: mediaRegistryUsage{SourceCount: len(registry)},
		}, nil)
	}
	if runner == nil {
		runner = unlockexecutor.RunStructured
	}
	results, err := runner(ctx, options)
	payload := mediaComponentPayload{
		SchemaVersion: "goecs.unlocktests/media-v1", Selection: options.Selection,
		IPVersion: options.IPVersion, Results: results,
		Registry: buildMediaRegistryUsage(registry, results),
	}
	if err != nil {
		payload.Error = err.Error()
	}
	status := mediaComponentStatus(ctx, results, err)
	report := componentPayload("unlocktests.media", payload.SchemaVersion, status, started, payload, nil)
	if report.Status != ReportStatusOK {
		report.Reason = mediaComponentReason(results, err)
	}
	return report
}

func parseMediaRegistry(data []byte) (map[string]mediaProviderMetadata, error) {
	registry := make(map[string]mediaProviderMetadata)
	if len(data) == 0 {
		return registry, nil
	}
	var entries []mediaProviderMetadata
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, fmt.Errorf("decode media provider metadata: %w", err)
	}
	for _, entry := range entries {
		entry.ID = strings.TrimSpace(entry.ID)
		entry.Name = strings.TrimSpace(entry.Name)
		if entry.ID == "" || entry.Name == "" {
			continue
		}
		registry[strings.ToLower(entry.Name)] = entry
	}
	return registry, nil
}

func buildMediaRegistryUsage(registry map[string]mediaProviderMetadata, results []unlockexecutor.StructuredResult) mediaRegistryUsage {
	usage := mediaRegistryUsage{SourceCount: len(registry)}
	matched := make(map[string]mediaProviderMetadata)
	missing := make(map[string]struct{})
	for _, result := range results {
		name := strings.TrimSpace(result.Name)
		if name == "" {
			continue
		}
		if entry, exists := registry[strings.ToLower(name)]; exists {
			key := strings.TrimSpace(entry.ID)
			if key == "" {
				key = strings.ToLower(strings.TrimSpace(entry.Name))
			}
			matched[key] = entry
		} else {
			missing[name] = struct{}{}
		}
	}
	for _, entry := range matched {
		usage.Matched = append(usage.Matched, entry)
	}
	for name := range missing {
		usage.Missing = append(usage.Missing, name)
	}
	sort.Slice(usage.Matched, func(i, j int) bool {
		if usage.Matched[i].ID != usage.Matched[j].ID {
			return usage.Matched[i].ID < usage.Matched[j].ID
		}
		return usage.Matched[i].Name < usage.Matched[j].Name
	})
	sort.Strings(usage.Missing)
	return usage
}

func mediaComponentStatus(ctx context.Context, results []unlockexecutor.StructuredResult, err error) ReportStatus {
	if ctx != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ReportStatusTimeout
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return ReportStatusCanceled
		}
	}
	if len(results) == 0 {
		if err != nil {
			return ReportStatusError
		}
		return ReportStatusUnavailable
	}
	failed, limited, available := 0, 0, 0
	for _, result := range results {
		switch result.Status {
		case unlockmodel.StatusRateLimited:
			limited++
		case unlockmodel.StatusYes, unlockmodel.StatusNo, unlockmodel.StatusRestricted, unlockmodel.StatusBanned, unlockmodel.StatusCDNRelay:
			available++
		default:
			failed++
		}
	}
	if failed == 0 && limited == 0 {
		return ReportStatusOK
	}
	if available == 0 && limited == len(results) {
		return ReportStatusPartial
	}
	if available > 0 {
		return ReportStatusPartial
	}
	return ReportStatusError
}

func mediaComponentReason(results []unlockexecutor.StructuredResult, err error) string {
	if err != nil {
		return sanitizePublicText(err.Error())
	}
	failed, limited := 0, 0
	for _, result := range results {
		if result.Status == unlockmodel.StatusRateLimited {
			limited++
		} else if result.Status != unlockmodel.StatusYes && result.Status != unlockmodel.StatusNo && result.Status != unlockmodel.StatusRestricted && result.Status != unlockmodel.StatusBanned && result.Status != unlockmodel.StatusCDNRelay {
			failed++
		}
	}
	return fmt.Sprintf("%d media results failed, %d rate limited", failed, limited)
}

type speedNodeInput struct {
	ID       string `json:"id"`
	Host     string `json:"host"`
	URL      string `json:"url"`
	PortFrom int    `json:"port_from"`
	Provider string `json:"provider"`
	Country  string `json:"country"`
	City     string `json:"city"`
	Status   string `json:"status"`
}

type speedNodeResult struct {
	ID           string `json:"id"`
	Host         string `json:"host"`
	Port         int    `json:"port"`
	Provider     string `json:"provider,omitempty"`
	Country      string `json:"country,omitempty"`
	City         string `json:"city,omitempty"`
	Source       string `json:"source"`
	Availability string `json:"availability"`
	LatencyMS    int64  `json:"latency_ms,omitempty"`
	Error        string `json:"error,omitempty"`
	Network      string `json:"network,omitempty"`
	URL          string `json:"-"`
}

type speedComponentPayload struct {
	SchemaVersion     string                        `json:"schema_version"`
	Selected          []speedNodeResult             `json:"selected,omitempty"`
	Nodes             []speedNodeResult             `json:"nodes"`
	Benchmarks        []speedmodel.ThroughputResult `json:"benchmarks,omitempty"`
	PrivateRegistry   any                           `json:"private_registry,omitempty"`
	PrivateBenchmarks []privateSpeedBenchmark       `json:"private_benchmarks,omitempty"`
}

func collectSpeedComponent(ctx context.Context, speedtestData, openData []byte, limit int) ComponentReport {
	return collectSpeedComponentWithAllDependencies(ctx, speedtestData, openData, limit, nil, nil, runPrivateSpeedBenchmarks)
}

func collectSpeedComponentWithOffline(ctx context.Context, speedtestData, openData []byte, limit int, offline bool) ComponentReport {
	privateRunner := runPrivateSpeedBenchmarks
	if offline {
		privateRunner = runEmbeddedPrivateSpeedBenchmarks
	}
	return collectSpeedComponentWithAllDependencies(ctx, speedtestData, openData, limit, nil, nil, privateRunner)
}

type speedDialFunc func(context.Context, string, string) (net.Conn, error)

func collectSpeedComponentWithDial(ctx context.Context, speedtestData, openData []byte, limit int, dial speedDialFunc) ComponentReport {
	return collectSpeedComponentWithDependencies(ctx, speedtestData, openData, limit, dial, nil)
}

func collectSpeedComponentWithDependencies(ctx context.Context, speedtestData, openData []byte, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe) ComponentReport {
	return collectSpeedComponentWithAllDependencies(ctx, speedtestData, openData, limit, dial, throughput, nil)
}

type privateSpeedBenchmark struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Source       string  `json:"source"`
	Status       string  `json:"status"`
	LatencyMS    float64 `json:"latency_ms,omitempty"`
	DownloadMbps float64 `json:"download_mbps,omitempty"`
	UploadMbps   float64 `json:"upload_mbps,omitempty"`
	DurationMS   int64   `json:"duration_ms"`
	Error        string  `json:"error,omitempty"`
}

type privateSpeedRunner func(context.Context, int) (any, int, []privateSpeedBenchmark)

type privateSpeedRunnerWithNetwork func(context.Context, int, speedmodel.Network) (any, int, []privateSpeedBenchmark)

// structuredPrivateSpeedPreload is implemented by the private-component
// build and becomes a no-op in ecs_public. It exposes only a runner closure,
// keeping private registry types out of the common API surface.
type structuredPrivateSpeedPreload struct {
	start func(context.Context)
	wait  func(context.Context) privateSpeedRunnerWithNetwork
}

func (preload *structuredPrivateSpeedPreload) Start(ctx context.Context) {
	if preload != nil && preload.start != nil {
		preload.start(ctx)
	}
}

func (preload *structuredPrivateSpeedPreload) Wait(ctx context.Context) privateSpeedRunnerWithNetwork {
	if preload == nil || preload.wait == nil {
		return nil
	}
	return preload.wait(ctx)
}

// structuredSpeedPreload owns the non-throughput candidate checks started
// between the hardware stage and the final speed stage. A channel provides a
// happens-before boundary so a speed transfer never overlaps those probes.
type structuredSpeedPreload struct {
	candidates []speedmodel.ServerMetadata
	network    speedmodel.Network
	done       chan struct{}
	once       sync.Once
	private    *structuredPrivateSpeedPreload
}

func newStructuredSpeedPreload(config *Config, inputs componentInputs) *structuredSpeedPreload {
	return &structuredSpeedPreload{
		candidates: structuredSpeedCandidatesForConfig(config, inputs.SpeedtestServers),
		network:    inputs.SpeedNetwork,
		done:       make(chan struct{}),
		private:    newPrivateStructuredSpeedPreload(config, inputs),
	}
}

func structuredSpeedCandidatesForConfig(config *Config, servers []speedmodel.ServerMetadata) []speedmodel.ServerMetadata {
	candidates := append([]speedmodel.ServerMetadata(nil), servers...)
	if config != nil && strings.EqualFold(strings.TrimSpace(config.Language), "en") {
		return internationalSpeedServers(candidates)
	}
	return candidates
}

func (preload *structuredSpeedPreload) Start(ctx context.Context) {
	if preload == nil {
		return
	}
	preload.once.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		preload.private.Start(ctx)
		go func() {
			defer close(preload.done)
			preload.candidates = speedmodel.ProbeServersWithNetwork(ctx, preload.candidates, 2*time.Second, 8, nil, preload.network)
		}()
	})
}

func (preload *structuredSpeedPreload) Wait(ctx context.Context) ([]speedmodel.ServerMetadata, privateSpeedRunnerWithNetwork) {
	if preload == nil {
		return nil, nil
	}
	preload.Start(ctx)
	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case <-preload.done:
		return append([]speedmodel.ServerMetadata(nil), preload.candidates...), preload.private.Wait(ctx)
	case <-ctx.Done():
		return nil, nil
	}
}

func privateSpeedRunnerForConfig(language string, offline bool) privateSpeedRunner {
	if language == "en" {
		if offline {
			return runEmbeddedInternationalPrivateSpeedBenchmarks
		}
		return runInternationalPrivateSpeedBenchmarks
	}
	if offline {
		return runEmbeddedPrivateSpeedBenchmarks
	}
	return runPrivateSpeedBenchmarks
}

func privateSpeedRunnerForConfigWithNetwork(language string, offline bool) privateSpeedRunnerWithNetwork {
	if language == "en" {
		if offline {
			return runEmbeddedInternationalPrivateSpeedBenchmarksWithNetwork
		}
		return runInternationalPrivateSpeedBenchmarksWithNetwork
	}
	if offline {
		return runEmbeddedPrivateSpeedBenchmarksWithNetwork
	}
	return runPrivateSpeedBenchmarksWithNetwork
}

func privateSpeedRunnerForStructuredConfig(config *Config) privateSpeedRunnerWithNetwork {
	if config != nil && !strings.EqualFold(strings.TrimSpace(config.Language), "en") && usesChineseFullStructuredSpeedProfile(config) {
		return chineseFullPrivateSpeedRunnerForConfigWithNetwork(config.DataOffline)
	}
	if config == nil {
		return privateSpeedRunnerForConfigWithNetwork("zh", false)
	}
	return privateSpeedRunnerForConfigWithNetwork(config.Language, config.DataOffline)
}

func isMainlandChinaCountry(country string) bool {
	normalized := strings.ToLower(strings.TrimSpace(country))
	normalized = strings.Join(strings.Fields(strings.NewReplacer(".", "", "_", " ", "-", " ").Replace(normalized)), " ")
	switch normalized {
	case "cn", "china", "mainland china", "china mainland", "prc", "people's republic of china", "peoples republic of china", "people s republic of china", "中国", "中国大陆", "中华人民共和国":
		return true
	default:
		return strings.Contains(normalized, "mainland china")
	}
}

func internationalSpeedServers(servers []speedmodel.ServerMetadata) []speedmodel.ServerMetadata {
	return speedmodel.FilterServersForLanguage(servers, "en")
}

func internationalTransferTargets(targets []transferTargetInput) []transferTargetInput {
	result := make([]transferTargetInput, 0, len(targets))
	for _, target := range targets {
		if strings.TrimSpace(target.Country) != "" && !isMainlandChinaCountry(target.Country) {
			result = append(result, target)
		}
	}
	return result
}

func collectSpeedComponentFromRegistry(ctx context.Context, servers []speedmodel.ServerMetadata, transfers []transferTargetInput, limit int, offline bool) ComponentReport {
	privateRunner := runPrivateSpeedBenchmarks
	if offline {
		privateRunner = runEmbeddedPrivateSpeedBenchmarks
	}
	return collectSpeedComponentFromRegistryWithDependencies(ctx, servers, transfers, limit, nil, nil, privateRunner)
}

func collectSpeedComponentFromRegistryWithDependencies(ctx context.Context, servers []speedmodel.ServerMetadata, transfers []transferTargetInput, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunner) ComponentReport {
	return collectSpeedComponentFromRegistryWithSelection(ctx, servers, transfers, limit, dial, throughput, privateRunner, false)
}

func collectSpeedComponentFromRegistryForLanguageWithDependencies(ctx context.Context, servers []speedmodel.ServerMetadata, transfers []transferTargetInput, language string, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunner) ComponentReport {
	international := strings.EqualFold(strings.TrimSpace(language), "en")
	if international {
		servers = internationalSpeedServers(servers)
		transfers = internationalTransferTargets(transfers)
	}
	return collectSpeedComponentFromRegistryWithSelection(ctx, servers, transfers, limit, dial, throughput, privateRunner, international)
}

// collectSpeedComponentFromRegistryForLanguageWithNetwork is the production
// structured-speed path. It pins registry candidates, probes, and throughput
// to the same family selected from the host stack.
func collectSpeedComponentFromRegistryForLanguageWithNetwork(ctx context.Context, servers []speedmodel.ServerMetadata, transfers []transferTargetInput, language string, limit int, network speedmodel.Network, privateRunner privateSpeedRunnerWithNetwork) ComponentReport {
	international := strings.EqualFold(strings.TrimSpace(language), "en")
	if international {
		servers = internationalSpeedServers(servers)
		transfers = internationalTransferTargets(transfers)
	}
	return collectSpeedComponentFromRegistryWithSelectionAndNetwork(ctx, servers, transfers, limit, nil, nil, nil, privateRunner, international, network)
}

// collectSpeedComponentForConfigWithNetwork applies the same speed geography
// contract as the terminal runner without changing the public API helpers:
// English stays international; Chinese full suites keep global plus carrier
// coverage; Chinese presets 3-7 use nearby/carrier representatives.
func collectSpeedComponentForConfigWithNetwork(ctx context.Context, config *Config, servers []speedmodel.ServerMetadata, transfers []transferTargetInput, network speedmodel.Network, privateRunner privateSpeedRunnerWithNetwork, probedServers []speedmodel.ServerMetadata) ComponentReport {
	if config == nil {
		config = NewDefaultConfig()
	}
	if probedServers == nil {
		probedServers = speedmodel.ProbeServersWithNetwork(ctx, structuredSpeedCandidatesForConfig(config, servers), 2*time.Second, 8, nil, network)
	}
	if privateRunner == nil {
		privateRunner = privateSpeedRunnerForStructuredConfig(config)
	}
	if strings.EqualFold(strings.TrimSpace(config.Language), "en") {
		return collectSpeedComponentFromProbedServersWithSelectionAndNetwork(ctx, probedServers, internationalTransferTargets(transfers), config.SpNum, nil, nil, privateRunner, true, network)
	}
	if usesChineseFullStructuredSpeedProfile(config) {
		// The historical complete suite tests each mainland carrier separately.
		// Keep that quota in the structured private registry path as well, rather
		// than treating SpNum as one combined cross-carrier limit.
		return collectChineseFullSpeedComponentWithNetwork(ctx, probedServers, transfers, normalizedStructuredSpeedCount(config.SpNum), network, privateRunner)
	}
	if usesChineseNearbyCarrierStructuredSpeedProfile(config) {
		return collectChineseNearbyCarrierSpeedComponentWithNetwork(ctx, probedServers, transfers, network, privateRunner)
	}
	return collectSpeedComponentFromProbedServersWithSelectionAndNetwork(ctx, probedServers, transfers, config.SpNum, nil, nil, privateRunner, false, network)
}

func usesChineseFullStructuredSpeedProfile(config *Config) bool {
	if config == nil {
		return false
	}
	switch strings.TrimSpace(config.Choice) {
	case "1", "2":
		return true
	case "":
		return !config.MenuMode
	default:
		return false
	}
}

func usesChineseNearbyCarrierStructuredSpeedProfile(config *Config) bool {
	if config == nil {
		return false
	}
	switch strings.TrimSpace(config.Choice) {
	case "3", "4", "5", "6", "7":
		return true
	default:
		return false
	}
}

func normalizedStructuredSpeedCount(value int) int {
	if value <= 0 {
		return 2
	}
	return value
}

func collectChineseFullSpeedComponentWithNetwork(ctx context.Context, probedServers []speedmodel.ServerMetadata, transfers []transferTargetInput, perCarrier int, network speedmodel.Network, privateRunner privateSpeedRunnerWithNetwork) ComponentReport {
	started := time.Now()
	payload := speedComponentPayload{SchemaVersion: "goecs.speed/v1", Nodes: make([]speedNodeResult, 0, len(probedServers))}
	payload.Nodes = appendProbedSpeedRegistryNodes(payload.Nodes, probedServers)
	payload.Nodes = appendTransferSpeedNodes(payload.Nodes, transfers)
	// Prechecks only rank each location pool. Real transfers keep the historical
	// nearby/global/per-carrier quotas and may try up to twice each quota.
	available := availableSpeedNodes(payload.Nodes)
	groups := []speedNodeBenchmarkGroup{
		{candidates: matchingSpeedNodes(available, func(node speedNodeResult) bool { return isNearbySpeedNode(node) }), successTarget: 1},
		{candidates: matchingSpeedNodes(available, isGlobalSpeedNode), successTarget: 2},
	}
	for _, carrier := range []string{"cu", "ct", "cm"} {
		carrier := carrier
		groups = append(groups, speedNodeBenchmarkGroup{
			candidates: matchingSpeedNodes(available, func(node speedNodeResult) bool {
				return !isGlobalSpeedNode(node) && matchesSpeedCarrier(node, carrier)
			}),
			successTarget: perCarrier,
		})
	}
	return finishGroupedSpeedComponentWithNetwork(ctx, payload, groups, perCarrier, privateRunner, network, started)
}

func collectChineseNearbyCarrierSpeedComponentWithNetwork(ctx context.Context, probedServers []speedmodel.ServerMetadata, transfers []transferTargetInput, network speedmodel.Network, privateRunner privateSpeedRunnerWithNetwork) ComponentReport {
	started := time.Now()
	payload := speedComponentPayload{SchemaVersion: "goecs.speed/v1", Nodes: make([]speedNodeResult, 0, len(probedServers))}
	payload.Nodes = appendProbedSpeedRegistryNodes(payload.Nodes, probedServers)
	payload.Nodes = appendTransferSpeedNodes(payload.Nodes, transfers)
	available := availableSpeedNodes(payload.Nodes)
	groups := []speedNodeBenchmarkGroup{{
		candidates: matchingSpeedNodes(available, func(node speedNodeResult) bool { return isNearbySpeedNode(node) }), successTarget: 1,
	}}
	for _, carrier := range []string{"ct", "cu", "cm"} {
		carrier := carrier
		groups = append(groups, speedNodeBenchmarkGroup{
			candidates: matchingSpeedNodes(available, func(node speedNodeResult) bool {
				return !isGlobalSpeedNode(node) && matchesSpeedCarrier(node, carrier)
			}),
			successTarget: 1,
		})
	}
	return finishGroupedSpeedComponentWithNetwork(ctx, payload, groups, 1, privateRunner, network, started)
}

type speedNodeBenchmarkGroup struct {
	candidates    []speedNodeResult
	successTarget int
}

func matchingSpeedNodes(nodes []speedNodeResult, match func(speedNodeResult) bool) []speedNodeResult {
	matched := make([]speedNodeResult, 0, len(nodes))
	for _, node := range nodes {
		if match == nil || match(node) {
			matched = append(matched, node)
		}
	}
	return matched
}

func appendSpeedRegistryNodes(ctx context.Context, nodes []speedNodeResult, servers []speedmodel.ServerMetadata, network speedmodel.Network) []speedNodeResult {
	probedServers := speedmodel.ProbeServersWithNetwork(ctx, servers, 2*time.Second, 8, nil, network)
	return appendProbedSpeedRegistryNodes(nodes, probedServers)
}

func appendProbedSpeedRegistryNodes(nodes []speedNodeResult, probedServers []speedmodel.ServerMetadata) []speedNodeResult {
	for _, server := range probedServers {
		host := strings.TrimSpace(server.Host)
		port := 0
		if _, parsedPort, err := net.SplitHostPort(host); err == nil {
			fmt.Sscanf(parsedPort, "%d", &port)
		}
		availability := string(server.Availability)
		if availability == "" {
			availability = "candidate"
		}
		nodes = append(nodes, speedNodeResult{
			ID: server.ID, Host: host, Port: port, Provider: server.Provider,
			Country: server.Country, City: server.City, Source: "speedtest",
			Availability: availability, LatencyMS: server.LatencyMS,
			Error: server.Error, Network: server.Network, URL: server.URL,
		})
	}
	return nodes
}

func appendTransferSpeedNodes(nodes []speedNodeResult, transfers []transferTargetInput) []speedNodeResult {
	for _, target := range transfers {
		availability := strings.ToLower(strings.TrimSpace(target.Status))
		if availability == "" || availability == "available" {
			availability = "candidate"
		}
		host := net.JoinHostPort(strings.Trim(target.Host, "[]"), strconv.Itoa(target.PortFrom))
		nodes = append(nodes, speedNodeResult{
			ID: target.ID, Host: host, Port: target.PortFrom, Provider: target.Provider,
			Country: target.Country, City: target.City, Source: "openspeedtest", Availability: availability,
		})
	}
	return nodes
}

func availableSpeedNodes(nodes []speedNodeResult) []speedNodeResult {
	available := make([]speedNodeResult, 0, len(nodes))
	for _, node := range nodes {
		if node.Source != "speedtest" || !validSpeedNodeURL(node.URL) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(node.Availability)) {
		case "available", "candidate", "":
			available = append(available, node)
		}
	}
	sort.SliceStable(available, func(i, j int) bool {
		leftRank := speedNodeAvailabilityRank(available[i].Availability)
		rightRank := speedNodeAvailabilityRank(available[j].Availability)
		if leftRank != rightRank {
			return leftRank < rightRank
		}
		if available[i].LatencyMS == available[j].LatencyMS {
			return available[i].ID < available[j].ID
		}
		return available[i].LatencyMS < available[j].LatencyMS
	})
	return available
}

func validSpeedNodeURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Hostname() != ""
}

func speedNodeAvailabilityRank(value string) int {
	if strings.EqualFold(strings.TrimSpace(value), "available") {
		return 0
	}
	return 1
}

func selectChineseFullSpeedNodes(nodes []speedNodeResult, perCarrier int) []speedNodeResult {
	selected := make([]speedNodeResult, 0, 3*perCarrier+3)
	used := make(map[string]struct{})
	add := func(node speedNodeResult) {
		key := node.ID + "\x00" + node.Host + "\x00" + node.URL
		if _, exists := used[key]; exists {
			return
		}
		used[key] = struct{}{}
		selected = append(selected, node)
	}
	if nearby, ok := firstMatchingSpeedNode(nodes, func(node speedNodeResult) bool {
		return isNearbySpeedNode(node)
	}, used); ok {
		add(nearby)
	}
	globalCount := 0
	for _, node := range nodes {
		if globalCount >= 2 {
			break
		}
		if isGlobalSpeedNode(node) {
			before := len(selected)
			add(node)
			if len(selected) > before {
				globalCount++
			}
		}
	}
	// Keep the established complete-suite order: nearby, global, Unicom,
	// Telecom, then Mobile. The compact Chinese profiles intentionally retain
	// their separate Telecom/Unicom/Mobile ordering below.
	for _, carrier := range []string{"cu", "ct", "cm"} {
		count := 0
		for _, node := range nodes {
			if count >= perCarrier {
				break
			}
			if isGlobalSpeedNode(node) || !matchesSpeedCarrier(node, carrier) {
				continue
			}
			before := len(selected)
			add(node)
			if len(selected) > before {
				count++
			}
		}
	}
	return selected
}

func selectChineseNearbyCarrierSpeedNodes(nodes []speedNodeResult) []speedNodeResult {
	selected := make([]speedNodeResult, 0, 4)
	used := make(map[string]struct{})
	add := func(node speedNodeResult) {
		key := node.ID + "\x00" + node.Host + "\x00" + node.URL
		if _, exists := used[key]; exists {
			return
		}
		used[key] = struct{}{}
		selected = append(selected, node)
	}
	if nearby, ok := firstMatchingSpeedNode(nodes, func(node speedNodeResult) bool {
		return isNearbySpeedNode(node)
	}, used); ok {
		add(nearby)
	}
	for _, carrier := range []string{"ct", "cu", "cm"} {
		if node, ok := firstMatchingSpeedNode(nodes, func(node speedNodeResult) bool {
			return !isGlobalSpeedNode(node) && matchesSpeedCarrier(node, carrier)
		}, used); ok {
			add(node)
		}
	}
	return selected
}

func firstMatchingSpeedNode(nodes []speedNodeResult, match func(speedNodeResult) bool, used map[string]struct{}) (speedNodeResult, bool) {
	for _, node := range nodes {
		key := node.ID + "\x00" + node.Host + "\x00" + node.URL
		if _, exists := used[key]; exists || !match(node) {
			continue
		}
		return node, true
	}
	return speedNodeResult{}, false
}

func isGlobalSpeedNode(node speedNodeResult) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(node.ID)), "global-") || !isMainlandChinaCountry(node.Country)
}

// isNearbySpeedNode identifies the mainland candidate used for the
// Speedtest.net-nearby slot.  A global/non-mainland entry must never consume
// that slot merely because it has a lower measured latency.
func isNearbySpeedNode(node speedNodeResult) bool {
	return !isGlobalSpeedNode(node)
}

func matchesSpeedCarrier(node speedNodeResult, carrier string) bool {
	provider := strings.ToLower(strings.TrimSpace(node.Provider))
	switch carrier {
	case "ct":
		return provider == "ct" || strings.Contains(provider, "telecom")
	case "cu":
		return provider == "cu" || strings.Contains(provider, "unicom")
	case "cm":
		return provider == "cm" || provider == "cmcc" || strings.Contains(provider, "mobile")
	default:
		return false
	}
}

func finishGroupedSpeedComponentWithNetwork(ctx context.Context, payload speedComponentPayload, groups []speedNodeBenchmarkGroup, privateLimit int, privateRunner privateSpeedRunnerWithNetwork, network speedmodel.Network, started time.Time) ComponentReport {
	attempted := make(map[string]struct{})
	completed := 0
	for index, group := range groups {
		candidates := make([]speedNodeResult, 0, len(group.candidates))
		for _, candidate := range group.candidates {
			if _, exists := attempted[speedNodeKey(candidate)]; !exists {
				candidates = append(candidates, candidate)
			}
		}
		candidates = boundedSpeedCandidates(candidates, group.successTarget)
		if len(candidates) == 0 {
			continue
		}
		remainingGroups := len(groups) - index
		if privateRunner != nil {
			remainingGroups++
		}
		groupCtx, cancel := fairStructuredSpeedGroupContext(ctx, remainingGroups)
		benchmarks := speedmodel.BenchmarkServersWithNetwork(groupCtx, speedMetadataForNodes(candidates), group.successTarget, nil, network)
		cancel()
		attemptCount := min(len(benchmarks), len(candidates))
		for _, candidate := range candidates[:attemptCount] {
			attempted[speedNodeKey(candidate)] = struct{}{}
			payload.Selected = append(payload.Selected, candidate)
		}
		payload.Benchmarks = append(payload.Benchmarks, benchmarks...)
		for _, benchmark := range benchmarks {
			if benchmark.Status == speedmodel.ThroughputAvailable {
				completed++
			}
		}
	}
	privateSelected := 0
	if privateRunner != nil && (ctx == nil || ctx.Err() == nil) {
		registry, selected, benchmarks := privateRunner(ctx, privateLimit, network)
		payload.PrivateRegistry = registry
		payload.PrivateBenchmarks = benchmarks
		privateSelected = selected
		for _, benchmark := range benchmarks {
			if benchmark.Status == "available" {
				completed++
			}
		}
	}
	totalSelected := len(payload.Benchmarks) + privateSelected
	status := ReportStatusOK
	if totalSelected == 0 || completed == 0 {
		status = ReportStatusUnavailable
	} else if completed != len(payload.Benchmarks)+len(payload.PrivateBenchmarks) {
		status = ReportStatusPartial
	}
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		status = ReportStatusTimeout
	}
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		status = ReportStatusCanceled
	}
	report := componentPayload("speed.registry", payload.SchemaVersion, status, started, payload, nil)
	if report.Status != ReportStatusOK {
		report.Reason = fmt.Sprintf("%d/%d selected nodes completed throughput", completed, totalSelected)
	}
	return report
}

func collectSpeedComponentFromRegistryWithSelection(ctx context.Context, servers []speedmodel.ServerMetadata, transfers []transferTargetInput, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunner, representative bool) ComponentReport {
	return collectSpeedComponentFromRegistryWithSelectionAndNetwork(ctx, servers, transfers, limit, dial, throughput, privateRunner, nil, representative, speedmodel.NetworkAuto)
}

func collectSpeedComponentFromRegistryWithSelectionAndNetwork(ctx context.Context, servers []speedmodel.ServerMetadata, transfers []transferTargetInput, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunner, privateRunnerWithNetwork privateSpeedRunnerWithNetwork, representative bool, network speedmodel.Network) ComponentReport {
	probedServers := speedmodel.ProbeServersWithNetwork(ctx, servers, 2*time.Second, 8, speedmodel.ServerDialFunc(dial), network)
	if privateRunnerWithNetwork == nil && privateRunner != nil {
		privateRunnerWithNetwork = func(runnerCtx context.Context, runnerLimit int, _ speedmodel.Network) (any, int, []privateSpeedBenchmark) {
			return privateRunner(runnerCtx, runnerLimit)
		}
	}
	return collectSpeedComponentFromProbedServersWithSelectionAndNetwork(ctx, probedServers, transfers, limit, dial, throughput, privateRunnerWithNetwork, representative, network)
}

func collectSpeedComponentFromProbedServersWithSelectionAndNetwork(ctx context.Context, probedServers []speedmodel.ServerMetadata, transfers []transferTargetInput, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunnerWithNetwork, representative bool, network speedmodel.Network) ComponentReport {
	started := time.Now()
	payload := speedComponentPayload{SchemaVersion: "goecs.speed/v1", Nodes: make([]speedNodeResult, 0, len(probedServers))}
	payload.Nodes = appendProbedSpeedRegistryNodes(payload.Nodes, probedServers)
	payload.Nodes = appendTransferSpeedNodes(payload.Nodes, transfers)
	return collectSpeedComponentFromNodesWithNetwork(ctx, payload, limit, dial, throughput, nil, privateRunner, representative, started, network)
}

func collectSpeedComponentWithAllDependencies(ctx context.Context, speedtestData, openData []byte, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunner) ComponentReport {
	started := time.Now()
	payload := speedComponentPayload{SchemaVersion: "goecs.speed/v1"}
	for _, sourceData := range []struct {
		source string
		data   []byte
	}{
		{source: "speedtest", data: speedtestData},
		{source: "openspeedtest", data: openData},
	} {
		data, source := sourceData.data, sourceData.source
		if len(data) == 0 {
			continue
		}
		var inputs []speedNodeInput
		if err := json.Unmarshal(data, &inputs); err != nil {
			return componentPayload("speed.registry", payload.SchemaVersion, ReportStatusError, started, payload, fmt.Errorf("decode %s nodes: %w", source, err))
		}
		for _, input := range inputs {
			if strings.TrimSpace(input.Host) == "" {
				payload.Nodes = append(payload.Nodes, speedNodeResult{ID: input.ID, Host: input.Host, Port: input.PortFrom, Provider: input.Provider, Country: input.Country, City: input.City, Source: source, Availability: "unavailable", Error: "missing host", URL: input.URL})
				continue
			}
			port := input.PortFrom
			host := strings.TrimSpace(input.Host)
			if _, _, err := net.SplitHostPort(host); err != nil {
				if port <= 0 {
					port = 80
				}
				host = net.JoinHostPort(strings.Trim(host, "[]"), fmt.Sprintf("%d", port))
			} else if port <= 0 {
				if _, parsedPort, err := net.SplitHostPort(host); err == nil {
					fmt.Sscanf(parsedPort, "%d", &port)
				}
			}
			errorMessage := ""
			if strings.EqualFold(strings.TrimSpace(input.Status), "unavailable") {
				errorMessage = "static node marked unavailable; rechecking"
			}
			payload.Nodes = append(payload.Nodes, speedNodeResult{ID: input.ID, Host: host, Port: port, Provider: input.Provider, Country: input.Country, City: input.City, Source: source, Availability: "candidate", Error: errorMessage, URL: input.URL})
		}
	}
	return collectSpeedComponentFromNodes(ctx, payload, limit, dial, throughput, privateRunner, false, started)
}

func collectSpeedComponentFromNodes(ctx context.Context, payload speedComponentPayload, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunner, representative bool, started time.Time) ComponentReport {
	return collectSpeedComponentFromNodesWithNetwork(ctx, payload, limit, dial, throughput, privateRunner, nil, representative, started, speedmodel.NetworkAuto)
}

func collectSpeedComponentFromNodesWithNetwork(ctx context.Context, payload speedComponentPayload, limit int, dial speedDialFunc, throughput speedmodel.ThroughputProbe, privateRunner privateSpeedRunner, privateRunnerWithNetwork privateSpeedRunnerWithNetwork, representative bool, started time.Time, network speedmodel.Network) ComponentReport {
	probeSpeedNodesWithNetwork(ctx, payload.Nodes, dial, network)
	available := availableSpeedNodes(payload.Nodes)
	if limit <= 0 {
		limit = 2
	}
	if representative {
		available = prioritizeRepresentativeSpeedNodes(available, limit)
	}
	available = boundedSpeedCandidates(available, limit)
	payload.Selected = append(payload.Selected, available...)
	publicCtx := ctx
	publicCancel := func() {}
	if privateRunner != nil || privateRunnerWithNetwork != nil {
		publicCtx, publicCancel = fairStructuredSpeedGroupContext(ctx, 2)
	}
	payload.Benchmarks = speedmodel.BenchmarkServersWithNetwork(publicCtx, speedMetadataForNodes(payload.Selected), limit, throughput, network)
	publicCancel()
	if len(payload.Benchmarks) < len(payload.Selected) {
		payload.Selected = payload.Selected[:len(payload.Benchmarks)]
	}
	completed := 0
	for _, benchmark := range payload.Benchmarks {
		if benchmark.Status == speedmodel.ThroughputAvailable {
			completed++
		}
	}
	privateSelected := 0
	if (privateRunner != nil || privateRunnerWithNetwork != nil) && (ctx == nil || ctx.Err() == nil) {
		var registry any
		var selected int
		var benchmarks []privateSpeedBenchmark
		if privateRunnerWithNetwork != nil {
			registry, selected, benchmarks = privateRunnerWithNetwork(ctx, limit, network)
		} else {
			registry, selected, benchmarks = privateRunner(ctx, limit)
		}
		payload.PrivateRegistry = registry
		payload.PrivateBenchmarks = benchmarks
		privateSelected = selected
		for _, benchmark := range benchmarks {
			if benchmark.Status == "available" {
				completed++
			}
		}
	}
	totalSelected := len(payload.Benchmarks) + privateSelected
	status := ReportStatusOK
	if totalSelected == 0 || completed == 0 {
		status = ReportStatusUnavailable
	} else if completed != len(payload.Benchmarks)+len(payload.PrivateBenchmarks) {
		status = ReportStatusPartial
	}
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		status = ReportStatusTimeout
	}
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		status = ReportStatusCanceled
	}
	report := componentPayload("speed.registry", payload.SchemaVersion, status, started, payload, nil)
	if report.Status != ReportStatusOK {
		report.Reason = fmt.Sprintf("%d/%d selected nodes completed throughput", completed, totalSelected)
	}
	return report
}

func speedMetadataForNodes(nodes []speedNodeResult) []speedmodel.ServerMetadata {
	servers := make([]speedmodel.ServerMetadata, 0, len(nodes))
	for _, node := range nodes {
		servers = append(servers, speedmodel.ServerMetadata{
			ID: node.ID, Name: node.City, Host: node.Host, URL: node.URL,
			Provider: node.Provider, Country: node.Country, City: node.City,
			Network: node.Network,
		})
	}
	return servers
}

func boundedSpeedCandidates(nodes []speedNodeResult, successTarget int) []speedNodeResult {
	if successTarget <= 0 || len(nodes) == 0 {
		return nil
	}
	attemptLimit := successTarget * 2
	if attemptLimit > len(nodes) {
		attemptLimit = len(nodes)
	}
	return append([]speedNodeResult(nil), nodes[:attemptLimit]...)
}

func fairStructuredSpeedGroupContext(ctx context.Context, remainingGroups int) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	if remainingGroups <= 1 {
		return context.WithCancel(ctx)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return context.WithCancel(ctx)
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, remaining/time.Duration(remainingGroups))
}

func selectRepresentativeSpeedNodes(nodes []speedNodeResult, limit int) []speedNodeResult {
	servers := make([]speedmodel.ServerMetadata, 0, len(nodes))
	for _, node := range nodes {
		servers = append(servers, speedmodel.ServerMetadata{
			ID: node.ID, Name: node.City, Host: node.Host, URL: node.URL,
			Provider: node.Provider, Country: node.Country, City: node.City,
			Availability: speedmodel.ServerAvailable, LatencyMS: node.LatencyMS,
		})
	}
	selected, err := speedmodel.SelectRepresentativeServers(servers, limit)
	if err != nil {
		return nil
	}
	result := make([]speedNodeResult, 0, len(selected))
	for _, server := range selected {
		for _, node := range nodes {
			if node.ID == server.ID && node.Host == server.Host && node.URL == server.URL {
				result = append(result, node)
				break
			}
		}
	}
	return result
}

// prioritizeRepresentativeSpeedNodes keeps the established international
// geographic spread at the front, then retains latency-ranked fallbacks. The
// caller applies the shared 2*limit attempt cap after this ordering step.
func prioritizeRepresentativeSpeedNodes(nodes []speedNodeResult, limit int) []speedNodeResult {
	primary := selectRepresentativeSpeedNodes(nodes, limit)
	ordered := make([]speedNodeResult, 0, len(nodes))
	seen := make(map[string]struct{}, len(nodes))
	for _, node := range primary {
		key := speedNodeKey(node)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		ordered = append(ordered, node)
	}
	for _, node := range nodes {
		key := speedNodeKey(node)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		ordered = append(ordered, node)
	}
	return ordered
}

func speedNodeKey(node speedNodeResult) string {
	return node.ID + "\x00" + node.Host + "\x00" + node.URL
}

func speedContextStatus(err error) string {
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "unavailable"
}

func probeSpeedNodes(ctx context.Context, nodes []speedNodeResult, dial speedDialFunc) {
	probeSpeedNodesWithNetwork(ctx, nodes, dial, speedmodel.NetworkAuto)
}

func probeSpeedNodesWithNetwork(ctx context.Context, nodes []speedNodeResult, dial speedDialFunc, network speedmodel.Network) {
	if ctx == nil {
		ctx = context.Background()
	}
	if dial == nil {
		dial = speedDialFunc(speedmodel.DialContext(network))
	}
	if len(nodes) == 0 {
		return
	}
	workers := min(8, len(nodes))
	jobs := make(chan int)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for index := range jobs {
				node := &nodes[index]
				if node.Availability != "candidate" {
					continue
				}
				started := time.Now()
				probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				dialNetwork := string(network)
				if dialNetwork == "" {
					dialNetwork = "tcp"
				}
				conn, err := dial(probeCtx, dialNetwork, node.Host)
				node.LatencyMS = time.Since(started).Milliseconds()
				cancel()
				if err != nil {
					// TCP reachability is only a ranking hint. Preserve a valid URL as
					// a candidate so the real HTTP transfer can make the decision.
					node.Availability, node.Error = "candidate", classifySpeedProbeError(err)
					continue
				}
				node.Availability = "available"
				if conn != nil {
					_ = conn.Close()
				}
			}
		}()
	}
	for index := range nodes {
		select {
		case jobs <- index:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return
		}
	}
	close(jobs)
	wg.Wait()
}

func classifySpeedProbeError(err error) string {
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	return "connection_error"
}

// withComponentDuration preserves the component adapter's status and payload
// while adding the elapsed time measured by the ecs orchestration layer.
func withComponentDuration(report ComponentReport, started time.Time) ComponentReport {
	report.DurationMS = time.Since(started).Milliseconds()
	return report
}

type stunProbeFunc func(context.Context, stuncheck.ProbeConfig) stuncheck.NATSummary

// collectMailComponent adapts portchecker's dependency-injectable structured
// API. Keeping the dependencies as arguments makes cancellation and offline
// fixture tests deterministic without changing the production path.
func collectMailComponent(ctx context.Context, specs []portemail.PlatformSpec, resolver portemail.MXResolver, dialer portemail.Dialer, listener portemail.LocalListener) ComponentReport {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if status, canceled := contextComponentStatus(ctx); canceled {
		empty := portemail.MailReport{GeneratedAt: time.Now().UTC()}
		report := componentPayload("portchecker.email", "goecs.portchecker/mail-v1", status, started, empty, nil)
		report.Reason = ctx.Err().Error()
		return report
	}
	report := portemail.CheckMail(ctx, specs, resolver, dialer, listener)
	status := mailComponentStatus(ctx, report)
	result := componentPayload("portchecker.email", "goecs.portchecker/mail-v1", status, started, report, nil)
	if result.Status != ReportStatusOK {
		result.Reason = mailComponentReason(report)
	}
	return result
}

func contextComponentStatus(ctx context.Context) (ReportStatus, bool) {
	if ctx == nil {
		return ReportStatusOK, false
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return ReportStatusTimeout, true
	case errors.Is(ctx.Err(), context.Canceled):
		return ReportStatusCanceled, true
	default:
		return ReportStatusOK, false
	}
}

func mailComponentReason(report portemail.MailReport) string {
	total, available := 0, 0
	for _, group := range [][]portemail.EndpointResult{report.Local, report.OutboundSMTP25, report.MX, report.Fixed} {
		for _, endpoint := range group {
			total++
			if endpoint.Status == portemail.MailAvailable {
				available++
			}
		}
	}
	if total == 0 {
		return "no mail endpoints were tested"
	}
	return fmt.Sprintf("%d/%d mail capabilities available", available, total)
}

func mailComponentStatus(ctx context.Context, report portemail.MailReport) ReportStatus {
	if ctx != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return ReportStatusTimeout
		case errors.Is(ctx.Err(), context.Canceled):
			return ReportStatusCanceled
		}
	}
	total, available, timedOut := 0, 0, 0
	for _, group := range [][]portemail.EndpointResult{report.Local, report.OutboundSMTP25, report.MX, report.Fixed} {
		for _, endpoint := range group {
			total++
			switch endpoint.Status {
			case portemail.MailAvailable:
				available++
			case portemail.MailTimeout:
				timedOut++
			}
		}
	}
	if total == 0 {
		return ReportStatusUnavailable
	}
	if available == total {
		return ReportStatusOK
	}
	if timedOut == total {
		return ReportStatusTimeout
	}
	return ReportStatusPartial
}

// collectSTUNComponent adapts gostun's context-aware binding/hairpin probe to
// the common ecs component envelope. A probe function is accepted so local
// tests can use a deterministic fixture instead of a public STUN server.
func collectSTUNComponent(ctx context.Context, config stuncheck.ProbeConfig, probe stunProbeFunc) ComponentReport {
	started := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}
	if status, canceled := contextComponentStatus(ctx); canceled {
		report := stuncheck.NATSummary{SchemaVersion: "goecs.stun/v1", IPVersion: config.IPVersion, Error: ctx.Err().Error()}
		result := componentPayload("gostun.nat", report.SchemaVersion, status, started, report, nil)
		result.Reason = ctx.Err().Error()
		return result
	}
	if probe == nil {
		probe = stuncheck.ProbeNAT
	}
	if len(config.Servers) == 0 {
		return componentPayload("gostun.nat", "goecs.stun/v1", ReportStatusUnavailable, started, nil, fmt.Errorf("no STUN server configured"))
	}
	report := probe(ctx, config)
	status := stunComponentStatus(ctx, report)
	result := componentPayload("gostun.nat", report.SchemaVersion, status, started, report, nil)
	if result.Status != ReportStatusOK && result.Reason == "" {
		if report.Error != "" {
			result.Reason = report.Error
		} else {
			result.Reason = fmt.Sprintf("%d/%d STUN probes succeeded", report.Successful, len(report.Results))
		}
	}
	return result
}

func stunComponentStatus(ctx context.Context, report stuncheck.NATSummary) ReportStatus {
	if ctx != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return ReportStatusTimeout
		case errors.Is(ctx.Err(), context.Canceled):
			return ReportStatusCanceled
		}
	}
	if report.Partial {
		return ReportStatusPartial
	}
	switch report.Status {
	case stuncheck.CapabilityAvailable:
		return ReportStatusOK
	case stuncheck.CapabilityTimeout:
		return ReportStatusTimeout
	case stuncheck.CapabilityUnavailable, stuncheck.CapabilityUnsupported:
		return ReportStatusUnavailable
	default:
		return ReportStatusError
	}
}

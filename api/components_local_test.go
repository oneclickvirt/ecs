//go:build !ecs_public

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	unlockexecutor "github.com/oneclickvirt/UnlockTests/executor"
	unlockmodel "github.com/oneclickvirt/UnlockTests/model"
	bgptools "github.com/oneclickvirt/backtrace/bgptools"
	backtraceroute "github.com/oneclickvirt/backtrace/bk"
	basicsmodel "github.com/oneclickvirt/basics/model"
	"github.com/oneclickvirt/cputest/cpu"
	"github.com/oneclickvirt/disktest/disk"
	"github.com/oneclickvirt/gostun/stuncheck"
	"github.com/oneclickvirt/memorytest/memory"
	nt3model "github.com/oneclickvirt/nt3/model"
	pingprobe "github.com/oneclickvirt/pingtest/pt"
	portemail "github.com/oneclickvirt/portchecker/email"
	privatepst "github.com/oneclickvirt/privatespeedtest/pst"
	securitynetwork "github.com/oneclickvirt/security/network/security"
	speedmodel "github.com/oneclickvirt/speedtest/model"
)

type componentMXResolver struct {
	records map[string][]*net.MX
}

func (resolver componentMXResolver) LookupMX(ctx context.Context, domain string) ([]*net.MX, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return resolver.records[domain], nil
}

type componentMailDialer struct{}

func (componentMailDialer) DialContext(ctx context.Context, _, address string) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.HasSuffix(address, ":465") {
		return nil, errors.New("connection refused")
	}
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		_, _ = server.Write([]byte("220 fixture.example ESMTP ready\r\n"))
	}()
	return client, nil
}

type componentMailListener struct{}

func (componentMailListener) Listen(_, _ string) (net.Listener, error) {
	return componentClosedListener{}, nil
}

type componentClosedListener struct{}

func (componentClosedListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (componentClosedListener) Close() error              { return nil }
func (componentClosedListener) Addr() net.Addr            { return componentFixtureAddr("fixture") }

type componentFixtureAddr string

func (addr componentFixtureAddr) Network() string { return string(addr) }
func (addr componentFixtureAddr) String() string  { return string(addr) }

type componentDNSBLResolver struct{}

func (componentDNSBLResolver) LookupIP(context.Context, string, string) ([]net.IP, error) {
	return nil, &net.DNSError{Err: "fixture not found", IsNotFound: true}
}

func TestLocalComponentAdapterCallsStructuredBasics(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = false
	cfg.TCPProbeStatus = false
	cfg.Nt3Status = false
	components := collectComponentReports(context.Background(), cfg, componentInputs{})
	if len(components) != 1 {
		t.Fatalf("expected one component, got %#v", components)
	}
	if components[0].Name != "basics" || components[0].SchemaVersion != "goecs.system/v1" || len(components[0].Payload) == 0 {
		t.Fatalf("unexpected basics component: %#v", components[0])
	}
}

func TestLocalBuildUsesStructuredComponents(t *testing.T) {
	if !UsesStructuredComponents() {
		t.Fatal("local component build must select bounded structured orchestration")
	}
}

func TestLocalComponentAdapterBuildsProvinceLatencyPayload(t *testing.T) {
	type carrier struct {
		Carrier string `json:"carrier"`
		IPv4    string `json:"ipv4"`
		IPv6    string `json:"ipv6"`
	}
	type province struct {
		Code     string    `json:"code"`
		Name     string    `json:"name"`
		Province int       `json:"province"`
		Short    string    `json:"short"`
		Targets  []carrier `json:"targets"`
	}
	routes := make([]province, 31)
	for index := range routes {
		code := fmt.Sprintf("%c%c", 'A'+rune(index/26), 'A'+rune(index%26))
		prefix := strings.ToLower(code)
		routes[index] = province{Code: code, Name: "Province-" + code, Province: index + 1, Short: code, Targets: []carrier{
			{Carrier: "ct", IPv4: prefix + "-ct.example", IPv6: prefix + "-ct-v6.example"},
			{Carrier: "cu", IPv4: prefix + "-cu.example", IPv6: prefix + "-cu-v6.example"},
			{Carrier: "cm", IPv4: prefix + "-cm.example", IPv6: prefix + "-cm-v6.example"},
		}}
	}
	typedRoutes := make([]nt3model.ProvinceRoute, 0, len(routes))
	for _, route := range routes {
		targets := make([]nt3model.ProvinceCarrierTarget, 0, len(route.Targets))
		for _, target := range route.Targets {
			targets = append(targets, nt3model.ProvinceCarrierTarget{Carrier: target.Carrier, IPv4: target.IPv4, IPv6: target.IPv6})
		}
		typedRoutes = append(typedRoutes, nt3model.ProvinceRoute{Code: route.Code, Name: route.Name, Province: route.Province, Short: route.Short, Targets: targets})
	}
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = false
	cfg.TCPProbeStatus = false
	cfg.Nt3Status = true
	cfg.EmailTestStatus = false
	cfg.Nt3CheckType = "ipv4"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	components := collectComponentReports(ctx, cfg, componentInputs{ProvinceRoutes: typedRoutes, Network: true})
	var provinceComponent *ComponentReport
	for index := range components {
		if components[index].Name == "nt3.province_latency" {
			provinceComponent = &components[index]
			break
		}
	}
	if provinceComponent == nil || provinceComponent.Status != ReportStatusCanceled {
		t.Fatalf("province component missing or not canceled: component=%#v count=%d", provinceComponent, len(components))
	}
	var payload []json.RawMessage
	if err := json.Unmarshal(provinceComponent.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload) != 31*3 {
		t.Fatalf("got %d province targets, want %d", len(payload), 31*3)
	}
}

func TestLocalMailComponentUsesStructuredFixture(t *testing.T) {
	report := collectMailComponent(context.Background(), []portemail.PlatformSpec{{
		Name: "Example", Domain: "example.test", SMTPHost: "smtp.example.test",
	}}, componentMXResolver{records: map[string][]*net.MX{
		"example.test": {{Host: "mx20.example.test.", Pref: 20}, {Host: "mx10.example.test.", Pref: 10}},
	}}, componentMailDialer{}, componentMailListener{})

	if report.Name != "portchecker.email" || report.SchemaVersion != "goecs.portchecker/mail-v1" || report.Status != ReportStatusPartial {
		t.Fatalf("unexpected mail component envelope: %#v", report)
	}
	var payload portemail.MailReport
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Local) != 6 || len(payload.MX) != 2 || payload.MX[0].Preference != 10 || payload.MX[0].Kind != portemail.KindMXSMTP25 {
		t.Fatalf("unexpected structured mail payload: %+v", payload)
	}
}

func TestLocalMailAndSTUNComponentsRespectCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mail := collectMailComponent(ctx, []portemail.PlatformSpec{{
		Name: "Example", Domain: "example.test", SMTPHost: "smtp.example.test",
	}}, componentMXResolver{}, componentMailDialer{}, componentMailListener{})
	if mail.Status != ReportStatusCanceled {
		t.Fatalf("mail status = %q, want canceled", mail.Status)
	}

	probeCalled := false
	stunConfig := stuncheck.ProbeConfig{Servers: []string{"stun.fixture.test:3478"}, IPVersion: "ipv4"}
	stun := collectSTUNComponent(ctx, stunConfig, func(ctx context.Context, _ stuncheck.ProbeConfig) stuncheck.NATSummary {
		probeCalled = true
		return stuncheck.NATSummary{Status: stuncheck.CapabilityError, Error: ctx.Err().Error()}
	})
	if stun.Status != ReportStatusCanceled || probeCalled {
		t.Fatalf("STUN status = %q, probeCalled = %t; want canceled without probing", stun.Status, probeCalled)
	}
}

func TestLocalSTUNComponentBuildsStructuredFixture(t *testing.T) {
	config := stuncheck.ProbeConfig{Servers: []string{"stun.fixture.test:3478"}, IPVersion: "ipv4"}
	report := collectSTUNComponent(context.Background(), config, func(context.Context, stuncheck.ProbeConfig) stuncheck.NATSummary {
		return stuncheck.NATSummary{
			SchemaVersion: "goecs.stun/v1", IPVersion: "ipv4", Status: stuncheck.CapabilityAvailable,
			Successful: 1, MappingConsistency: stuncheck.CapabilityAvailable,
			PortPreservationConsistency: stuncheck.CapabilityAvailable, HairpinConsistency: stuncheck.CapabilityAvailable,
			Results: []stuncheck.NATReport{{
				SchemaVersion: "goecs.stun/v1", IPVersion: "ipv4", Server: "stun.fixture.test:3478",
				Status: stuncheck.CapabilityAvailable, LocalAddress: "192.0.2.10:32000", MappedAddress: "198.51.100.20:32000",
				PortPreservation: stuncheck.CapabilityAvailable, Hairpin: stuncheck.CapabilityAvailable,
			}},
		}
	})
	if report.Name != "gostun.nat" || report.SchemaVersion != "goecs.stun/v1" || report.Status != ReportStatusOK {
		t.Fatalf("unexpected STUN component envelope: %#v", report)
	}
	var payload stuncheck.NATSummary
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Results) != 1 || payload.Results[0].Server != "stun.fixture.test:3478" || payload.PortPreservationConsistency != stuncheck.CapabilityAvailable || payload.HairpinConsistency != stuncheck.CapabilityAvailable {
		t.Fatalf("unexpected structured STUN payload: %+v", payload)
	}
}

func TestLocalMediaComponentPreservesRateLimited(t *testing.T) {
	report := collectMediaComponentWithRunner(context.Background(), unlockexecutor.RunOptions{Selection: "21", IPVersion: "ipv4", Concurrency: 20},
		func(_ context.Context, options unlockexecutor.RunOptions) ([]unlockexecutor.StructuredResult, error) {
			if options.Selection != "21" || options.IPVersion != "ipv4" || options.Concurrency != 20 {
				t.Fatalf("unexpected media options: %+v", options)
			}
			return []unlockexecutor.StructuredResult{
				{Name: "Dola AI", Status: unlockmodel.StatusYes},
				{Name: "Fixture AI", Status: unlockmodel.StatusRateLimited},
			}, nil
		})
	if report.Name != "unlocktests.media" || report.Status != ReportStatusPartial {
		t.Fatalf("unexpected media report: %#v", report)
	}
	var payload mediaComponentPayload
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Selection != "21" || len(payload.Results) != 2 || payload.Results[1].Status != unlockmodel.StatusRateLimited {
		t.Fatalf("unexpected media payload: %+v", payload)
	}
}

func TestLocalMediaComponentPreservesRegistryGroupsAndIPv6Capability(t *testing.T) {
	metadata := []byte(`[{"id":"dola-ai","name":"Dola AI","groups":["ai"],"supports_ipv6":true}]`)
	report := collectMediaComponentWithRegistryRunner(context.Background(), unlockexecutor.RunOptions{Selection: "21", IPVersion: "ipv6"}, metadata,
		func(context.Context, unlockexecutor.RunOptions) ([]unlockexecutor.StructuredResult, error) {
			return []unlockexecutor.StructuredResult{{Name: "Dola AI", Status: unlockmodel.StatusYes}}, nil
		})
	if report.Status != ReportStatusOK {
		t.Fatalf("unexpected media status: %#v", report)
	}
	var payload mediaComponentPayload
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Registry.Matched) != 1 || !payload.Registry.Matched[0].SupportsIPv6 || len(payload.Registry.Matched[0].Groups) != 1 || payload.Registry.Matched[0].Groups[0] != "ai" {
		t.Fatalf("registry metadata was not retained: %+v", payload.Registry)
	}
}

func TestMergeComponentTCPTargetsAddsLocalRegistryWithoutDuplicates(t *testing.T) {
	existing := []TCPTarget{{ID: "existing", Name: "Existing", Host: "existing.test", Port: 443}}
	merged := mergeComponentTCPTargets(existing)
	if len(merged) <= len(existing) {
		t.Fatalf("local TCP registry was not merged: %#v", merged)
	}
	seen := make(map[string]struct{}, len(merged))
	for _, target := range merged {
		key := strings.ToLower(strings.TrimSuffix(target.Host, ".")) + fmt.Sprintf(":%d", target.Port)
		if _, exists := seen[key]; exists {
			t.Fatalf("duplicate merged TCP endpoint %q", key)
		}
		seen[key] = struct{}{}
	}
}

func TestRepresentativeICMPTargetsBoundsStandardAndKeepsDeep(t *testing.T) {
	targets := []nt3model.ProvinceLatencyTarget{
		{ProvinceCode: "AA", ProvinceName: "A", Carrier: "ct", IPVersion: "ipv4", Host: "a.test"},
		{ProvinceCode: "BB", ProvinceName: "B", Carrier: "ct", IPVersion: "ipv4", Host: "b.test"},
		{ProvinceCode: "CC", ProvinceName: "C", Carrier: "cu", IPVersion: "ipv4", Host: "c.test"},
	}
	standard := representativeICMPTargets(targets, false)
	deep := representativeICMPTargets(targets, true)
	if len(standard) != 2 || len(deep) != 3 {
		t.Fatalf("unexpected representative target counts: standard=%d deep=%d", len(standard), len(deep))
	}
	if got := pingComponentStatus(context.Background(), []pingprobe.ICMPResult{{Status: "ok"}, {Status: "partial"}}); got != ReportStatusPartial {
		t.Fatalf("ping status = %q", got)
	}
	if got := pingComponentReason([]pingprobe.ICMPResult{{Sent: 3, Received: 2}, {Sent: 3, Received: 1}}, ReportStatusPartial); got != "3/6 ICMP replies received" {
		t.Fatalf("ping reason = %q", got)
	}
	if got := pingTCPComponentReason([]pingprobe.TCPResult{{Attempts: 3, Successful: 2}, {Attempts: 3, Successful: 1}}, ReportStatusPartial); got != "3/6 TCP handshakes succeeded" {
		t.Fatalf("website reason = %q", got)
	}
}

func TestLegacyConfigDisablesStructuredOwnedStagesOnly(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.PingTestStatus = true
	cfg.SpeedTestStatus = true
	legacy := legacyConfigForStructured(cfg)
	if legacy == cfg {
		t.Fatal("local structured build did not create a legacy config copy")
	}
	if legacy.CpuTestStatus || legacy.MemoryTestStatus || legacy.DiskTestStatus || legacy.UtTestStatus || legacy.SecurityTestStatus || legacy.EmailTestStatus || legacy.BacktraceStatus || legacy.Nt3Status {
		t.Fatalf("structured-owned stage remained enabled in legacy copy: %+v", legacy)
	}
	if legacy.PingTestStatus || legacy.SpeedTestStatus || !legacy.OnlyIpInfoCheck {
		t.Fatalf("structured-owned network stages or identity probe are incorrect: %+v", legacy)
	}
	if !cfg.CpuTestStatus || !cfg.SecurityTestStatus || !cfg.Nt3Status {
		t.Fatalf("original config was mutated: %+v", cfg)
	}
}

func TestLocalSpeedComponentProbesAndSelectsAvailableNodes(t *testing.T) {
	speedtestData := []byte(`[
		{"id":"good","host":"good.test:8080","url":"https://good.test/speedtest/upload.php","provider":"fixture","status":"available"},
		{"id":"static-bad","host":"bad.test:8080","status":"unavailable"}
	]`)
	openData := []byte(`[{"id":"dial-bad","host":"open.test","port_from":5201,"status":"available"}]`)
	report := collectSpeedComponentWithDependencies(context.Background(), speedtestData, openData, 2,
		func(_ context.Context, _, address string) (net.Conn, error) {
			if address != "good.test:8080" {
				return nil, errors.New("fixture unavailable")
			}
			client, server := net.Pipe()
			go server.Close()
			return client, nil
		}, func(_ context.Context, server speedmodel.ServerMetadata) speedmodel.ThroughputResult {
			return speedmodel.ThroughputResult{ID: server.ID, Name: server.Name, Status: speedmodel.ThroughputAvailable, DownloadMbps: 100, UploadMbps: 50}
		})
	if report.Name != "speed.registry" || report.Status != ReportStatusOK {
		t.Fatalf("unexpected speed report: %#v", report)
	}
	var payload speedComponentPayload
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Nodes) != 3 || len(payload.Selected) != 1 || payload.Selected[0].ID != "good" || len(payload.Benchmarks) != 1 || payload.Benchmarks[0].DownloadMbps != 100 {
		t.Fatalf("unexpected speed payload: %+v", payload)
	}
	if payload.Nodes[1].Availability != "candidate" || payload.Nodes[2].Availability != "candidate" || payload.Nodes[2].Host != "open.test:5201" {
		t.Fatalf("static/dial failures were not retained as ranked candidates: %+v", payload.Nodes)
	}
}

func TestSpeedCandidatesKeepPrecheckFailuresAndCapFormalAttempts(t *testing.T) {
	nodes := []speedNodeResult{
		{ID: "confirmed", Host: "confirmed.test:80", URL: "https://confirmed.test/upload", Source: "speedtest", Availability: "available", LatencyMS: 30},
		{ID: "precheck-failed", Host: "candidate.test:80", URL: "https://candidate.test/upload", Source: "speedtest", Availability: "candidate", LatencyMS: 1},
		{ID: "third", Host: "third.test:80", URL: "https://third.test/upload", Source: "speedtest", Availability: "candidate", LatencyMS: 2},
	}
	ordered := availableSpeedNodes(nodes)
	if len(ordered) != 3 || ordered[0].ID != "confirmed" || ordered[1].ID != "precheck-failed" {
		t.Fatalf("precheck ordering = %+v, want confirmed then retained candidates", ordered)
	}
	bounded := boundedSpeedCandidates(ordered, 1)
	if len(bounded) != 2 || bounded[1].ID != "precheck-failed" {
		t.Fatalf("bounded candidates = %+v, want at most 2*limit", bounded)
	}
	var attempted []string
	benchmarks := speedmodel.BenchmarkServers(context.Background(), speedMetadataForNodes(bounded), 1, func(_ context.Context, server speedmodel.ServerMetadata) speedmodel.ThroughputResult {
		attempted = append(attempted, server.ID)
		if server.ID == "confirmed" {
			return speedmodel.ThroughputResult{ID: server.ID, Status: speedmodel.ThroughputUnavailable}
		}
		return speedmodel.ThroughputResult{ID: server.ID, Status: speedmodel.ThroughputAvailable, DownloadMbps: 100, UploadMbps: 50}
	})
	if len(benchmarks) != 2 || strings.Join(attempted, ",") != "confirmed,precheck-failed" {
		t.Fatalf("formal attempts = %v benchmarks=%+v", attempted, benchmarks)
	}
}

func TestLocalSpeedComponentDoesNotTreatTCPAsThroughputSuccess(t *testing.T) {
	data := []byte(`[{"id":"tcp-only","host":"good.test:8080","url":"https://good.test/speedtest/upload.php","status":"available"}]`)
	report := collectSpeedComponentWithDependencies(context.Background(), data, nil, 1,
		func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go server.Close()
			return client, nil
		}, func(_ context.Context, server speedmodel.ServerMetadata) speedmodel.ThroughputResult {
			return speedmodel.ThroughputResult{ID: server.ID, Status: speedmodel.ThroughputUnavailable, Error: "fixture transfer failed"}
		})
	if report.Status != ReportStatusUnavailable || !strings.Contains(report.Reason, "0/1") {
		t.Fatalf("TCP-only node incorrectly marked speed available: %#v", report)
	}
}

func TestTypedSpeedRegistryKeepsLogicalSourceSelectable(t *testing.T) {
	report := collectSpeedComponentFromRegistryWithDependencies(context.Background(), []speedmodel.ServerMetadata{{
		ID: "typed", Name: "Typed", Host: "typed.test:8080", URL: "https://typed.test/upload",
		Source: "embedded", Availability: speedmodel.ServerCandidate,
	}}, []transferTargetInput{{ID: "transfer", Host: "transfer.test", PortFrom: 5201, PortTo: 5210, Status: "available"}}, 1, func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go server.Close()
		return client, nil
	}, func(_ context.Context, server speedmodel.ServerMetadata) speedmodel.ThroughputResult {
		return speedmodel.ThroughputResult{ID: server.ID, Status: speedmodel.ThroughputAvailable, DownloadMbps: 100}
	}, nil)
	if report.Status != ReportStatusOK {
		t.Fatalf("typed registry was not selectable: %#v", report)
	}
	var payload speedComponentPayload
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Selected) != 1 || payload.Selected[0].Source != "speedtest" || len(payload.Nodes) != 2 || payload.Nodes[1].Source != "openspeedtest" {
		t.Fatalf("typed source was not normalized: %+v", payload.Selected)
	}
}

func TestChineseStructuredSpeedProfilesKeepFullAndNearbySelectionScopes(t *testing.T) {
	nodes := []speedNodeResult{
		// Keep a global node faster than the mainland node to prove that latency
		// ordering cannot make a global entry occupy the nearby slot.
		{ID: "nearby", Host: "nearby.test:8080", URL: "https://nearby.test/upload", Provider: "CT", Country: "China", Availability: "available", LatencyMS: 10},
		{ID: "global-1", Host: "global-one.test:8080", URL: "https://global-one.test/upload", Country: "Japan", Availability: "available", LatencyMS: 1},
		{ID: "global-2", Host: "global-two.test:8080", URL: "https://global-two.test/upload", Country: "Singapore", Availability: "available", LatencyMS: 3},
		{ID: "ct-2", Host: "ct-two.test:8080", URL: "https://ct-two.test/upload", Provider: "CT", Country: "China", Availability: "available", LatencyMS: 4},
		{ID: "ct-3", Host: "ct-three.test:8080", URL: "https://ct-three.test/upload", Provider: "CT", Country: "China", Availability: "available", LatencyMS: 5},
		{ID: "cu-1", Host: "cu-one.test:8080", URL: "https://cu-one.test/upload", Provider: "CU", Country: "China", Availability: "available", LatencyMS: 6},
		{ID: "cu-2", Host: "cu-two.test:8080", URL: "https://cu-two.test/upload", Provider: "CU", Country: "China", Availability: "available", LatencyMS: 7},
		{ID: "cm-1", Host: "cm-one.test:8080", URL: "https://cm-one.test/upload", Provider: "CM", Country: "China", Availability: "available", LatencyMS: 8},
		{ID: "cm-2", Host: "cm-two.test:8080", URL: "https://cm-two.test/upload", Provider: "CM", Country: "China", Availability: "available", LatencyMS: 9},
	}
	full := selectChineseFullSpeedNodes(nodes, 2)
	if len(full) != 9 {
		t.Fatalf("full profile selected %d nodes, want nearby + 2 global + 2 per carrier = 9: %#v", len(full), full)
	}
	nearby := selectChineseNearbyCarrierSpeedNodes(nodes)
	if len(nearby) != 4 {
		t.Fatalf("nearby profile selected %d nodes, want nearby + one per carrier = 4: %#v", len(nearby), nearby)
	}
	for _, node := range nearby {
		if strings.HasPrefix(node.ID, "global-") {
			t.Fatalf("nearby profile included global node: %#v", nearby)
		}
	}
	if len(nearby) == 0 {
		t.Fatalf("nearby slot was empty, want mainland nearby node")
	}
	if nearby[0].ID != "nearby" {
		t.Fatalf("nearby slot selected %q, want mainland nearby node", nearby[0].ID)
	}
	for _, node := range full {
		if strings.HasPrefix(node.ID, "global-") {
			continue
		}
		if !isMainlandChinaCountry(node.Country) {
			t.Fatalf("full profile selected non-mainland non-global node: %#v", node)
		}
	}

	if !usesChineseFullStructuredSpeedProfile(&Config{Choice: "1", Language: "zh"}) || !usesChineseFullStructuredSpeedProfile(&Config{Choice: "2", Language: "zh"}) {
		t.Fatal("full structured profile does not include choices 1 and 2")
	}
	if usesChineseFullStructuredSpeedProfile(&Config{Choice: "3", Language: "zh"}) || !usesChineseNearbyCarrierStructuredSpeedProfile(&Config{Choice: "3", Language: "zh"}) {
		t.Fatal("choice 3 structured speed profile classification is wrong")
	}
	if usesChineseNearbyCarrierStructuredSpeedProfile(&Config{Choice: "8", Language: "zh"}) {
		t.Fatal("a preset without a speed test should not receive a fixed speed profile")
	}
}

func TestLocalSpeedComponentRunsPrivateHTTPThroughput(t *testing.T) {
	report := collectSpeedComponentWithAllDependencies(context.Background(), nil, nil, 1, nil, nil,
		func(context.Context, int) (any, int, []privateSpeedBenchmark) {
			return privatepst.RegistryReport{
				SchemaVersion: "privatespeedtest.registry/v1", Availability: privatepst.ServerAvailable,
				Selected: []privatepst.RegistryNode{{ID: "private", Name: "Private", Availability: privatepst.ServerAvailable}},
			}, 1, []privateSpeedBenchmark{{ID: "private", Name: "Private", Source: "privatespeedtest", Status: "available", DownloadMbps: 200, UploadMbps: 100}}
		})
	if report.Status != ReportStatusOK {
		t.Fatalf("private throughput did not satisfy speed component: %#v", report)
	}
	var payload speedComponentPayload
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.PrivateRegistry == nil || len(payload.PrivateBenchmarks) != 1 || payload.PrivateBenchmarks[0].DownloadMbps != 200 {
		t.Fatalf("private throughput evidence missing: %+v", payload)
	}
}

func TestPrivateSpeedBenchmarksTryStandbyAfterPrimaryFailure(t *testing.T) {
	registry := privatepst.RegistryReport{
		SchemaVersion: "privatespeedtest.registry/v1",
		Availability:  privatepst.ServerAvailable,
		Selected: []privatepst.RegistryNode{{
			ID: "primary", Name: "Primary", Availability: privatepst.ServerAvailable,
			Server: privatepst.ServerConfig{ID: "primary", Name: "Primary"},
		}},
		Standby: []privatepst.RegistryNode{{
			ID: "standby", Name: "Standby", Availability: privatepst.ServerCandidate,
			Server: privatepst.ServerConfig{ID: "standby", Name: "Standby"},
		}},
	}
	var attempted []string
	selected, benchmarks := runPrivateSpeedBenchmarksFromRegistry(context.Background(), 1, registry,
		func(_ context.Context, node privatepst.RegistryNode, _ *privatepst.ServerWithLatencyInfo) privatepst.SpeedTestResult {
			attempted = append(attempted, node.ID)
			if node.ID == "standby" {
				return privatepst.SpeedTestResult{DownloadMbps: 100, UploadMbps: 50, Success: true}
			}
			return privatepst.SpeedTestResult{Error: "throughput transfer returned no data"}
		})
	if selected != 2 || len(benchmarks) != 2 || strings.Join(attempted, ",") != "primary,standby" {
		t.Fatalf("standby fallback was not attempted: selected=%d benchmarks=%+v attempted=%v", selected, benchmarks, attempted)
	}
	if benchmarks[0].Status != "unavailable" || benchmarks[1].Status != "available" {
		t.Fatalf("unexpected fallback benchmark status: %+v", benchmarks)
	}
}

func TestPrivateSpeedBenchmarksCapAttemptsAtTwiceLimit(t *testing.T) {
	registry := privatepst.RegistryReport{Selected: []privatepst.RegistryNode{{ID: "one"}}, Standby: []privatepst.RegistryNode{{ID: "two"}, {ID: "three"}}}
	var attempted []string
	selected, benchmarks := runPrivateSpeedBenchmarksFromRegistry(context.Background(), 1, registry,
		func(_ context.Context, node privatepst.RegistryNode, _ *privatepst.ServerWithLatencyInfo) privatepst.SpeedTestResult {
			attempted = append(attempted, node.ID)
			return privatepst.SpeedTestResult{Error: "fixture failure"}
		})
	if selected != 2 || len(benchmarks) != 2 || strings.Join(attempted, ",") != "one,two" {
		t.Fatalf("selected=%d benchmarks=%+v attempted=%v, want two attempts", selected, benchmarks, attempted)
	}
}

func TestChineseFullPrivateSpeedKeepsPerCarrierQuotasWithOneLoadedRegistry(t *testing.T) {
	loaded := privatepst.RegistryLoadResult{
		Source: "fixture",
		List: &privatepst.ServerList{Servers: []privatepst.ServerConfig{
			{ID: "cu", Name: "Unicom", CarrierType: "Unicom"},
			{ID: "ct", Name: "Telecom", CarrierType: "Telecom"},
			{ID: "cm", Name: "Mobile", CarrierType: "Mobile"},
		}},
	}
	var resolved []string
	resolver := func(_ context.Context, carrierLoaded privatepst.RegistryLoadResult, limit int, _ speedmodel.Network) privatepst.RegistryReport {
		if limit != 2 {
			t.Fatalf("carrier limit = %d, want 2", limit)
		}
		if carrierLoaded.List == nil || len(carrierLoaded.List.Servers) != 1 {
			t.Fatalf("carrier registry was not filtered: %#v", carrierLoaded.List)
		}
		server := carrierLoaded.List.Servers[0]
		resolved = append(resolved, server.CarrierType)
		return privatepst.RegistryReport{Selected: []privatepst.RegistryNode{{
			ID: server.ID, Name: server.Name, Availability: privatepst.ServerAvailable, Server: server,
		}}}
	}
	speedTest := func(_ context.Context, node privatepst.RegistryNode, _ *privatepst.ServerWithLatencyInfo) privatepst.SpeedTestResult {
		return privatepst.SpeedTestResult{Success: true, DownloadMbps: 100, UploadMbps: 50, ServerName: node.Name}
	}
	registry, selected, benchmarks := runChineseFullPrivateSpeedBenchmarksFromLoaded(context.Background(), 2, loaded, speedmodel.NetworkIPv4, resolver, speedTest)
	if selected != 3 || len(benchmarks) != 3 {
		t.Fatalf("full private speed result = selected %d, benchmarks %#v", selected, benchmarks)
	}
	if got, want := strings.Join(resolved, ","), "Unicom,Telecom,Mobile"; got != want {
		t.Fatalf("carrier resolution order = %q, want %q", got, want)
	}
	report, ok := registry.(chineseFullPrivateSpeedRegistryReport)
	if !ok || len(report.Carriers) != 3 {
		t.Fatalf("full private registry report = %#v", registry)
	}
	if report.Carriers[0].Carrier != "unicom" || report.Carriers[1].Carrier != "telecom" || report.Carriers[2].Carrier != "mobile" {
		t.Fatalf("carrier registry order = %#v", report.Carriers)
	}
}

func TestLocalSecurityComponentUsesProviderAndDNSBLFixtures(t *testing.T) {
	zones := []byte(`[{"zone":"clean.fixture.test","ipv4":true,"ipv6":false}]`)
	report := collectSecurityComponentWithDeps(context.Background(), "198.51.100.10", "", zones,
		func(ipVersion string) []securitynetwork.ProviderProbe {
			return []securitynetwork.ProviderProbe{{
				Name: "fixture", IPVersions: []string{ipVersion},
				FetchDetailed: func(context.Context, string) securitynetwork.ProviderFetchResult {
					return securitynetwork.ProviderFetchResult{Score: &basicsmodel.SecurityScore{}}
				},
			}}
		}, componentDNSBLResolver{})
	if report.Name != "security.evidence" || report.Status != ReportStatusOK {
		t.Fatalf("unexpected security report: %#v", report)
	}
	var payload securityComponentPayload
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Addresses) != 1 || len(payload.Addresses[0].Providers) != 1 || payload.Addresses[0].Providers[0].Status != securitynetwork.ProviderAvailable {
		t.Fatalf("unexpected provider payload: %+v", payload)
	}
	if payload.Addresses[0].DNSBL == nil || payload.Addresses[0].DNSBL.Counts[securitynetwork.DNSBLClean] != 1 {
		t.Fatalf("unexpected DNSBL payload: %+v", payload.Addresses[0].DNSBL)
	}
}

func TestLocalBacktraceComponentUsesStructuredRunner(t *testing.T) {
	report := collectBacktraceComponentWithRunner(context.Background(), "192.0.2.1", "2001:db8::1",
		func(_ context.Context, ip string, config bgptools.IPBGPReportConfig) (*bgptools.IPBGPReport, error) {
			if !config.EnableWHOISFallback || !config.FetchGeofeed || config.WHOISTimeout <= 0 || config.ResolveASN == nil {
				t.Fatalf("unexpected backtrace config: %+v", config)
			}
			return &bgptools.IPBGPReport{IP: ip, Status: bgptools.ReportAvailable}, nil
		})
	if report.Name != "backtrace.ip_bgp" || report.Status != ReportStatusOK {
		t.Fatalf("unexpected backtrace report: %#v", report)
	}
	var payload struct {
		Reports []*bgptools.IPBGPReport `json:"reports"`
	}
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Reports) != 2 || payload.Reports[0].IP != "192.0.2.1" || payload.Reports[1].IP != "2001:db8::1" {
		t.Fatalf("unexpected backtrace payload: %+v", payload)
	}
}

func TestLocalBacktraceComponentIncludesStructuredReturnRoutes(t *testing.T) {
	report := collectBacktraceComponentWithRegistryAndRoute(
		context.Background(), "192.0.2.1", "", map[string]string{},
		func(_ context.Context, ip string, _ bgptools.IPBGPReportConfig) (*bgptools.IPBGPReport, error) {
			return &bgptools.IPBGPReport{IP: ip, Status: bgptools.ReportAvailable}, nil
		}, nil,
		func(_ context.Context, config backtraceroute.RouteReportConfig) backtraceroute.RouteReport {
			if config.Attempts != 3 || config.EnableIPv6 || config.Timeout != 15*time.Second {
				t.Fatalf("unexpected route config: %+v", config)
			}
			return backtraceroute.RouteReport{
				SchemaVersion: backtraceroute.RouteReportSchema,
				Targets: []backtraceroute.RouteTargetReport{{
					Target: backtraceroute.RouteTarget{Name: "测试电信v4", Carrier: "CT", IPVersion: "v4"},
					Status: backtraceroute.RouteProbeAvailable, Attempts: 3, SuccessfulAttempts: 3,
					Classification: backtraceroute.RouteClassification{Code: "ct_cn2_gia", Label: "电信CN2GIA [精品线路]"},
				}},
			}
		},
	)
	if report.Status != ReportStatusOK || report.SchemaVersion != "goecs.backtrace/v2" {
		t.Fatalf("unexpected backtrace result: %#v", report)
	}
	var payload struct {
		SchemaVersion string                      `json:"schema_version"`
		ReturnRoutes  *backtraceroute.RouteReport `json:"return_routes"`
	}
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SchemaVersion != "goecs.backtrace/v2" || payload.ReturnRoutes == nil || len(payload.ReturnRoutes.Targets) != 1 {
		t.Fatalf("structured routes missing: %+v", payload)
	}
}

func TestLocalBacktraceComponentResolvesASNAndRelationshipsOffline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rdap/192.0.2.1":
			_, _ = io.WriteString(w, `{"handle":"NET-ARIN-TEST","cidr0_cidrs":[{"v4prefix":"192.0.2.0","length":24}],"events":[{"eventAction":"registration","eventDate":"2020-01-02T03:04:05Z"}]}`)
		case "/origin":
			if got := r.URL.Query().Get("resource"); got != "192.0.2.1" {
				t.Errorf("origin resource = %q", got)
			}
			_, _ = io.WriteString(w, `{"status":"ok","data":{"asns":[64500]}}`)
		case "/relationships":
			if got := r.URL.Query().Get("resource"); got != "64500" {
				t.Errorf("relationship resource = %q", got)
			}
			_, _ = io.WriteString(w, `{"data":{"neighbours":[{"asn":64501,"relationship":"upstream"},{"asn":64502,"relationship":"peer"}]}}`)
		case "/peering":
			if got := r.URL.Query().Get("asn"); got != "64500" {
				t.Errorf("peering ASN = %q", got)
			}
			_, _ = io.WriteString(w, `{"data":[{"ix_id":7,"name":"Fixture IX"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	report := collectBacktraceComponentWithDependencies(context.Background(), "192.0.2.1", "", nil, bgptools.QueryIPBGPReport,
		func() bgptools.IPBGPReportConfig {
			return bgptools.IPBGPReportConfig{
				Timeout: time.Second, RDAPClient: server.Client(), RDAPBaseURL: server.URL + "/rdap",
				ResolveASN: func(ctx context.Context, ip string) (string, error) {
					return bgptools.ResolveOriginASNWithConfig(ctx, ip, bgptools.OriginASNConfig{
						Client: server.Client(), BaseURL: server.URL + "/origin", Timeout: time.Second,
					})
				},
				Relationships: bgptools.RelationshipConfig{
					Client: server.Client(), RIPEstatURL: server.URL + "/relationships",
					PeeringDBURL: server.URL + "/peering", Timeout: time.Second,
				},
			}
		})
	if report.Status != ReportStatusOK {
		t.Fatalf("backtrace component status = %q, reason = %q", report.Status, report.Reason)
	}
	var payload struct {
		Reports []*bgptools.IPBGPReport `json:"reports"`
	}
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Reports) != 1 || payload.Reports[0].ASN != "64500" || payload.Reports[0].Relationships == nil {
		t.Fatalf("unexpected resolved report: %+v", payload.Reports)
	}
	relationships := payload.Reports[0].Relationships
	if len(relationships.Upstreams) != 1 || len(relationships.Peers) != 1 || len(relationships.IXPs) != 1 {
		t.Fatalf("relationships were not executed: %+v", relationships)
	}
}

func TestHardwareStageRunsEachBenchmarkOnceWithOneDeadline(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = true
	cfg.MemoryTestStatus = true
	cfg.DiskTestStatus = true
	cfg.HardwareBudget = time.Second
	cfg.DiskTestPath = t.TempDir()

	type observed struct {
		name     string
		deadline time.Time
	}
	observedRuns := make([]observed, 0, 3)
	runners := hardwareComponentRunners{
		CPU: func(ctx context.Context, _ cpu.StructuredConfig) cpu.StructuredResult {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("CPU context has no shared deadline")
			}
			observedRuns = append(observedRuns, observed{"cpu", deadline})
			return cpu.StructuredResult{SchemaVersion: "goecs.cpu/v1", Status: "ok"}
		},
		Memory: func(ctx context.Context, _ memory.BenchmarkConfig) (memory.BenchmarkResult, error) {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("memory context has no shared deadline")
			}
			observedRuns = append(observedRuns, observed{"memory", deadline})
			return memory.BenchmarkResult{SchemaVersion: "goecs.memory/v1", Status: memory.BenchmarkOK}, nil
		},
		Disk: func(ctx context.Context, _ disk.MatrixConfig) disk.MatrixResult {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("disk context has no shared deadline")
			}
			observedRuns = append(observedRuns, observed{"disk", deadline})
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
		},
	}

	reports := collectHardwareComponentReports(context.Background(), cfg, runners)
	if len(reports) != 3 || len(observedRuns) != 3 {
		t.Fatalf("reports=%d runs=%d, want three each: %#v", len(reports), len(observedRuns), reports)
	}
	for index := range observedRuns {
		if observedRuns[index].name != []string{"cpu", "memory", "disk"}[index] {
			t.Fatalf("unexpected execution order: %#v", observedRuns)
		}
		if !observedRuns[index].deadline.Equal(observedRuns[0].deadline) {
			t.Fatalf("benchmark %q received a separate budget: %#v", observedRuns[index].name, observedRuns)
		}
	}
}

func TestStructuredPlanHonorsBarriersConcurrencyOrderAndSpeedIsolation(t *testing.T) {
	started := make(chan string, 3)
	releases := map[string]chan struct{}{
		"media": make(chan struct{}),
		"ping":  make(chan struct{}),
		"tcp":   make(chan struct{}),
	}
	var (
		stateMutex   sync.Mutex
		basicsDone   bool
		hardwareDone bool
		preloadDone  bool
		progress     []string
	)
	ctx := WithProgressObserver(context.Background(), func(event ProgressEvent) {
		stateMutex.Lock()
		progress = append(progress, event.Section+":"+string(event.Phase))
		stateMutex.Unlock()
	})
	task := func(name string, result structuredTaskResult) structuredComponentTask {
		return structuredComponentTask{section: name, run: func(context.Context) structuredTaskResult {
			stateMutex.Lock()
			if !basicsDone || !hardwareDone || !preloadDone {
				t.Errorf("%s started before basics/hardware/preload barrier", name)
			}
			stateMutex.Unlock()
			started <- name
			<-releases[name]
			return result
		}}
	}
	speedStarted := make(chan struct{}, 1)
	plan := structuredCollectionPlan{
		basics: func(context.Context) []ComponentReport {
			stateMutex.Lock()
			basicsDone = true
			stateMutex.Unlock()
			return []ComponentReport{{Name: "basics", Status: ReportStatusOK}}
		},
		hardware: func(context.Context) []ComponentReport {
			stateMutex.Lock()
			defer stateMutex.Unlock()
			if !basicsDone {
				t.Error("hardware started before basics completed")
			}
			hardwareDone = true
			return []ComponentReport{{Name: "cputest", Status: ReportStatusOK}}
		},
		preload: func(context.Context) {
			stateMutex.Lock()
			defer stateMutex.Unlock()
			if !hardwareDone {
				t.Error("candidate preload started before hardware completed")
			}
			preloadDone = true
		},
		concurrent: []structuredComponentTask{
			task("media", structuredTaskResult{components: []ComponentReport{{Name: "unlocktests.media", Status: ReportStatusOK}}}),
			task("ping", structuredTaskResult{components: []ComponentReport{{Name: "ping.icmp", Status: ReportStatusOK}}}),
			task("tcp", structuredTaskResult{tcp: []TCPReport{{Attempts: 1, Successful: 1}}}),
		},
		speed: &structuredComponentTask{section: "speed", run: func(context.Context) structuredTaskResult {
			speedStarted <- struct{}{}
			return structuredTaskResult{components: []ComponentReport{{Name: "speed.registry", Status: ReportStatusOK}}}
		}},
	}
	type collectionResult struct {
		components []ComponentReport
		tcp        []TCPReport
	}
	done := make(chan collectionResult, 1)
	go func() {
		components, tcp := runStructuredCollectionPlan(ctx, plan)
		done <- collectionResult{components: components, tcp: tcp}
	}()

	seen := make(map[string]bool)
	for range 3 {
		select {
		case name := <-started:
			seen[name] = true
		case <-time.After(time.Second):
			t.Fatal("structured non-speed tasks did not start concurrently")
		}
	}
	for _, name := range []string{"media", "ping", "tcp"} {
		if !seen[name] {
			t.Fatalf("structured task %q did not start: %v", name, seen)
		}
	}
	close(releases["ping"])
	close(releases["tcp"])
	select {
	case <-speedStarted:
		t.Fatal("speed started while an earlier non-speed task was still running")
	default:
	}
	close(releases["media"])
	select {
	case <-speedStarted:
	case <-time.After(time.Second):
		t.Fatal("speed did not start after the non-speed barrier")
	}
	var result collectionResult
	select {
	case result = <-done:
	case <-time.After(time.Second):
		t.Fatal("structured plan did not complete")
	}
	gotNames := make([]string, 0, len(result.components))
	for _, component := range result.components {
		gotNames = append(gotNames, component.Name)
	}
	if got, want := strings.Join(gotNames, ","), "basics,cputest,unlocktests.media,ping.icmp,speed.registry"; got != want {
		t.Fatalf("structured component order = %q, want %q", got, want)
	}
	if len(result.tcp) != 1 {
		t.Fatalf("structured TCP result lost: %+v", result.tcp)
	}
	stateMutex.Lock()
	gotProgress := append([]string(nil), progress...)
	stateMutex.Unlock()
	wantProgress := []string{
		"media:started", "media:completed", "ping:started", "ping:completed",
		"tcp:started", "tcp:completed", "speed:started", "speed:completed",
	}
	if strings.Join(gotProgress, ",") != strings.Join(wantProgress, ",") {
		t.Fatalf("progress order = %v, want %v", gotProgress, wantProgress)
	}
}

func TestStructuredFullConcurrentPlanStartsAllStagesAndPreservesOrder(t *testing.T) {
	started := make(chan string, 5)
	releases := map[string]chan struct{}{
		"basics":   make(chan struct{}),
		"hardware": make(chan struct{}),
		"network":  make(chan struct{}),
		"speed":    make(chan struct{}),
	}
	stage := func(name string, reports []ComponentReport) func(context.Context) []ComponentReport {
		return func(context.Context) []ComponentReport {
			started <- name
			<-releases[name]
			return reports
		}
	}
	task := func(name string, reports []ComponentReport) structuredComponentTask {
		return structuredComponentTask{section: name, run: func(context.Context) structuredTaskResult {
			started <- name
			<-releases[name]
			return structuredTaskResult{components: reports}
		}}
	}
	plan := structuredCollectionPlan{
		fullConcurrent: true,
		preload: func(context.Context) {
			started <- "preload"
		},
		basics:   stage("basics", []ComponentReport{{Name: "basics", Status: ReportStatusOK}}),
		hardware: stage("hardware", []ComponentReport{{Name: "cputest", Status: ReportStatusOK}}),
		concurrent: []structuredComponentTask{
			task("network", []ComponentReport{{Name: "ping.icmp", Status: ReportStatusOK}}),
		},
		speed: func() *structuredComponentTask {
			task := task("speed", []ComponentReport{{Name: "speed.registry", Status: ReportStatusOK}})
			return &task
		}(),
	}
	type collectionResult struct {
		components []ComponentReport
		tcp        []TCPReport
	}
	done := make(chan collectionResult, 1)
	go func() {
		components, tcp := runStructuredCollectionPlan(context.Background(), plan)
		done <- collectionResult{components: components, tcp: tcp}
	}()

	seen := make(map[string]bool, 5)
	for range 5 {
		select {
		case name := <-started:
			seen[name] = true
		case <-time.After(time.Second):
			t.Fatalf("full-concurrent plan did not start every stage: %v", seen)
		}
	}
	for _, name := range []string{"preload", "basics", "hardware", "network", "speed"} {
		if !seen[name] {
			t.Fatalf("full-concurrent stage %q did not start: %v", name, seen)
		}
	}
	for _, name := range []string{"speed", "network", "hardware", "basics"} {
		close(releases[name])
	}
	var result collectionResult
	select {
	case result = <-done:
	case <-time.After(time.Second):
		t.Fatal("full-concurrent plan did not complete")
	}
	gotNames := make([]string, 0, len(result.components))
	for _, component := range result.components {
		gotNames = append(gotNames, component.Name)
	}
	if got, want := strings.Join(gotNames, ","), "basics,cputest,ping.icmp,speed.registry"; got != want {
		t.Fatalf("full-concurrent component order = %q, want %q", got, want)
	}
}

func TestStructuredSpeedPreloadFiltersEnglishCandidatesBeforeSpeedStage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()

	cfg := NewDefaultConfig()
	cfg.Language = "en"
	cfg.Choice = "3"
	cfg.DataOffline = true
	preload := newStructuredSpeedPreload(cfg, componentInputs{
		SpeedNetwork: speedmodel.NetworkIPv4,
		SpeedtestServers: []speedmodel.ServerMetadata{
			{ID: "cn", Host: "203.0.113.1:80", URL: "https://cn.example/upload", Country: "China", Availability: speedmodel.ServerCandidate},
			{ID: "jp", Host: strings.TrimPrefix(server.URL, "http://"), URL: server.URL + "/upload", Country: "Japan", Availability: speedmodel.ServerCandidate},
		},
		PrivateSpeedData: privatepst.RegistryLoadResult{List: &privatepst.ServerList{}},
	})
	preload.Start(context.Background())
	servers, privateRunner := preload.Wait(context.Background())
	if privateRunner == nil {
		t.Fatal("private candidate preload did not provide a cached runner")
	}
	if len(servers) != 1 || servers[0].ID != "jp" || servers[0].Availability != speedmodel.ServerAvailable {
		t.Fatalf("English candidate preload = %+v, want only the available international server", servers)
	}
	nodes := appendProbedSpeedRegistryNodes(nil, servers)
	if len(nodes) != 1 || nodes[0].Network != string(speedmodel.NetworkIPv4) {
		t.Fatalf("preloaded candidate lost the IPv4 network evidence: %+v", nodes)
	}
}

func TestStructuredNetworkTaskOrderMatchesDisplayedSections(t *testing.T) {
	tasks := []structuredComponentTask{
		{section: "routes"}, {section: "ping"}, {section: "media"}, {section: "tcp"},
		{section: "security"}, {section: "email"}, {section: "future"}, {section: "backtrace"},
		{section: "tgdc"}, {section: "web"}, {section: "nat"},
	}
	sortStructuredNetworkTasks(tasks)
	sections := make([]string, 0, len(tasks))
	for _, task := range tasks {
		sections = append(sections, task.section)
	}
	want := "media,security,email,backtrace,routes,ping,tgdc,web,nat,tcp,future"
	if got := strings.Join(sections, ","); got != want {
		t.Fatalf("structured task order = %q, want %q", got, want)
	}
}

func TestHardwareStageKeepsStandardProfiles(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = true
	cfg.MemoryTestStatus = true
	cfg.DiskTestStatus = true
	cfg.HardwareBudget = 2 * time.Minute
	cfg.DiskTestPath = t.TempDir()

	var cpuConfig cpu.StructuredConfig
	var memoryConfig memory.BenchmarkConfig
	var diskConfig disk.MatrixConfig
	deepDiskCalls := 0
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		CPU: func(_ context.Context, config cpu.StructuredConfig) cpu.StructuredResult {
			cpuConfig = config
			return cpu.StructuredResult{SchemaVersion: "goecs.cpu/v1", Status: "ok"}
		},
		Memory: func(_ context.Context, config memory.BenchmarkConfig) (memory.BenchmarkResult, error) {
			memoryConfig = config
			return memory.BenchmarkResult{SchemaVersion: "goecs.memory/v1", Status: memory.BenchmarkOK}, nil
		},
		Disk: func(_ context.Context, config disk.MatrixConfig) disk.MatrixResult {
			diskConfig = config
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
		},
		DeepDisk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			deepDiskCalls++
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
		},
	})

	defaultMemory := memory.DefaultBenchmarkConfig()
	if len(reports) != 3 || deepDiskCalls != 0 {
		t.Fatalf("reports=%d deep disk calls=%d, want 3 and 0", len(reports), deepDiskCalls)
	}
	if cpuConfig.Duration != 5*time.Second || cpuConfig.MaxPrime != 10000 {
		t.Fatalf("unexpected standard CPU config: %+v", cpuConfig)
	}
	if memoryConfig.WorkingSetBytes != defaultMemory.WorkingSetBytes || memoryConfig.Iterations != defaultMemory.Iterations {
		t.Fatalf("unexpected standard memory config: %+v", memoryConfig)
	}
	if diskConfig.SizeBytes != 16<<20 || diskConfig.Runtime != 0 || diskConfig.MaxDuration != 2*time.Minute {
		t.Fatalf("unexpected standard disk config: %+v", diskConfig)
	}
}

func TestHardwareStagePromotesSanitizedDiskFailureReason(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = true
	cfg.AutoChangeDiskMethod = false
	cfg.DiskTestPath = t.TempDir()
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			return disk.MatrixResult{
				SchemaVersion: "goecs.disk/v1", Status: "unavailable",
				Error: "load https://private.example/data?token=secret from /root/cache failed",
			}
		},
	})
	if len(reports) != 1 || reports[0].Status != ReportStatusUnavailable {
		t.Fatalf("unexpected disk report: %#v", reports)
	}
	if !strings.Contains(reports[0].Reason, "[remote-url]") || !strings.Contains(reports[0].Reason, "[local-path]") {
		t.Fatalf("disk failure reason was not retained safely: %q", reports[0].Reason)
	}
	for _, forbidden := range []string{"private.example", "token=secret", "/root/cache"} {
		if strings.Contains(reports[0].Reason, forbidden) {
			t.Fatalf("disk report reason leaked %q: %q", forbidden, reports[0].Reason)
		}
	}
}

func TestHardwareStageHonorsSelectedDiskMethod(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = true
	cfg.DiskTestMethod = "dd"
	cfg.AutoChangeDiskMethod = false
	ddCalls := 0
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		DiskDD: func(_ context.Context, language string, multi bool, path string) string {
			ddCalls++
			if language != "zh" || multi || path != "" {
				t.Fatalf("unexpected DD adapter arguments: language=%q multi=%t path=%q", language, multi, path)
			}
			return "Test Path    Block Size    Direct Write(IOPS)    Direct Read(IOPS)\n/             4k            1 MB/s(1)               2 MB/s(2)\n"
		},
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			t.Fatal("selected DD method unexpectedly invoked FIO")
			return disk.MatrixResult{}
		},
	})
	if ddCalls != 1 || len(reports) != 1 || reports[0].Status != ReportStatusOK {
		t.Fatalf("selected DD method was not used: calls=%d reports=%#v", ddCalls, reports)
	}
	var payload struct {
		Method       string `json:"method"`
		LegacyOutput string `json:"legacy_output"`
	}
	if err := json.Unmarshal(reports[0].Payload, &payload); err != nil {
		t.Fatalf("decode DD payload: %v", err)
	}
	if payload.Method != "dd" || !strings.Contains(payload.LegacyOutput, "Direct Write") {
		t.Fatalf("DD payload did not preserve method/output: %#v", payload)
	}
}

func TestHardwareStageDiskMethodSelectionAcrossLanguages(t *testing.T) {
	for _, language := range []string{"zh", "en"} {
		for _, method := range []string{"dd", "fio"} {
			t.Run(language+"/"+method, func(t *testing.T) {
				cfg := NewDefaultConfig()
				cfg.Language = language
				cfg.BasicStatus = false
				cfg.CpuTestStatus = false
				cfg.MemoryTestStatus = false
				cfg.DiskTestStatus = true
				cfg.DiskTestMethod = method
				cfg.AutoChangeDiskMethod = false
				ddCalls, fioCalls := 0, 0
				reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
					DiskDD: func(_ context.Context, gotLanguage string, _ bool, _ string) string {
						ddCalls++
						if gotLanguage != language {
							t.Fatalf("DD language = %q, want %q", gotLanguage, language)
						}
						return "/ 4k 1 MB/s(1) 2 MB/s(2)\n"
					},
					Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
						fioCalls++
						return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok", Metrics: []disk.FioMetrics{{ScenarioID: "4k-q1-read"}}}
					},
				})
				if len(reports) != 1 || reports[0].Status != ReportStatusOK {
					t.Fatalf("unexpected %s report: %#v", method, reports)
				}
				if method == "dd" && (ddCalls != 1 || fioCalls != 0) {
					t.Fatalf("DD selection calls: dd=%d fio=%d", ddCalls, fioCalls)
				}
				if method == "fio" && (ddCalls != 0 || fioCalls != 1) {
					t.Fatalf("FIO selection calls: dd=%d fio=%d", ddCalls, fioCalls)
				}
			})
		}
	}
}

func TestHardwareStageDiskFallbackChangesReportedMethod(t *testing.T) {
	for _, test := range []struct {
		name, selected, expected string
		ddOutput                 string
		fioStatus                string
	}{
		{name: "fio to dd", selected: "fio", expected: "dd", ddOutput: "/ 4k 1 MB/s(1) 2 MB/s(2)\n", fioStatus: "unavailable"},
		{name: "dd to fio", selected: "dd", expected: "fio", ddOutput: "", fioStatus: "ok"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cfg := NewDefaultConfig()
			cfg.BasicStatus = false
			cfg.CpuTestStatus = false
			cfg.MemoryTestStatus = false
			cfg.DiskTestStatus = true
			cfg.DiskTestMethod = test.selected
			cfg.AutoChangeDiskMethod = true
			reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
				DiskDD: func(context.Context, string, bool, string) string { return test.ddOutput },
				Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
					return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: test.fioStatus, Metrics: []disk.FioMetrics{{ScenarioID: "4k-q1-read"}}}
				},
			})
			if len(reports) != 1 {
				t.Fatalf("unexpected fallback reports: %#v", reports)
			}
			var payload struct {
				Method string `json:"method"`
			}
			if err := json.Unmarshal(reports[0].Payload, &payload); err != nil {
				t.Fatalf("decode fallback payload: %v", err)
			}
			if payload.Method != test.expected {
				t.Fatalf("reported fallback method = %q, want %q", payload.Method, test.expected)
			}
		})
	}
}

func TestHardwareStageEmptyFioMetricsFallBackToDD(t *testing.T) {
	for _, language := range []string{"zh", "en"} {
		t.Run(language, func(t *testing.T) {
			cfg := NewDefaultConfig()
			cfg.Language = language
			cfg.BasicStatus = false
			cfg.CpuTestStatus = false
			cfg.MemoryTestStatus = false
			cfg.DiskTestStatus = true
			cfg.DiskTestMethod = "fio"
			cfg.AutoChangeDiskMethod = true
			ddCalls := 0
			reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
				Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
					return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
				},
				DiskDD: func(context.Context, string, bool, string) string {
					ddCalls++
					return "/ 4k 1.0 MB/s(1) 2.0 MB/s(2)\n"
				},
			})
			if ddCalls != 1 || len(reports) != 1 || reports[0].Status != ReportStatusOK {
				t.Fatalf("empty FIO metrics did not fall back: dd=%d reports=%#v", ddCalls, reports)
			}
			var payload struct {
				Method string `json:"method"`
			}
			if err := json.Unmarshal(reports[0].Payload, &payload); err != nil || payload.Method != "dd" {
				t.Fatalf("fallback payload = %#v err=%v", payload, err)
			}
		})
	}
}

func TestHardwareStageHeaderOnlyDDFallsBackToFio(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.Language = "en"
	cfg.BasicStatus = false
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = true
	cfg.DiskTestMethod = "dd"
	cfg.AutoChangeDiskMethod = true
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		DiskDD: func(context.Context, string, bool, string) string {
			return "Test Path Block Direct Write(IOPS) Direct Read(IOPS)\n"
		},
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok", Metrics: []disk.FioMetrics{{ScenarioID: "4k-q1-read"}}}
		},
	})
	if len(reports) != 1 || reports[0].Status != ReportStatusOK {
		t.Fatalf("header-only DD did not fall back: %#v", reports)
	}
	var payload struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal(reports[0].Payload, &payload); err != nil || payload.Method != "fio" {
		t.Fatalf("fallback payload = %#v err=%v", payload, err)
	}
}

func TestHardwareStageBothDiskMethodsUnavailableRetainsReason(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.Language = "en"
	cfg.BasicStatus = false
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = true
	cfg.DiskTestMethod = "fio"
	cfg.AutoChangeDiskMethod = true
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
		},
		DiskDD: func(context.Context, string, bool, string) string { return "" },
	})
	if len(reports) != 1 || reports[0].Status != ReportStatusUnavailable || reports[0].Reason != "dd_output_unavailable" {
		t.Fatalf("both-unavailable report = %#v", reports)
	}
	var payload struct {
		Attempts []diskAttemptEvidence `json:"attempts"`
	}
	if err := json.Unmarshal(reports[0].Payload, &payload); err != nil || len(payload.Attempts) != 2 {
		t.Fatalf("both-unavailable evidence = %#v err=%v payload=%s", payload.Attempts, err, reports[0].Payload)
	}
	if payload.Attempts[0].Method != "fio" || payload.Attempts[0].Reason != "fio_output_empty" || payload.Attempts[1].Method != "dd" || payload.Attempts[1].Reason != "dd_output_unavailable" {
		t.Fatalf("unexpected attempt evidence: %#v", payload.Attempts)
	}
}

func TestHardwareStageZeroBudgetInheritsParentDeadline(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = true
	cfg.HardwareBudget = 0
	parent, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	parentDeadline, _ := parent.Deadline()
	var diskDeadline time.Time
	reports := collectHardwareComponentReports(parent, cfg, hardwareComponentRunners{
		Disk: func(ctx context.Context, _ disk.MatrixConfig) disk.MatrixResult {
			diskDeadline, _ = ctx.Deadline()
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok", Metrics: []disk.FioMetrics{{ScenarioID: "4k-q1-read"}}}
		},
	})
	if len(reports) != 1 || !diskDeadline.Equal(parentDeadline) {
		t.Fatalf("zero budget did not inherit parent deadline: parent=%s disk=%s reports=%#v", parentDeadline, diskDeadline, reports)
	}
}

func TestHardwareStageZeroBudgetWithoutParentDeadlineStaysUnbounded(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = true
	cfg.HardwareBudget = 0
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		Disk: func(ctx context.Context, config disk.MatrixConfig) disk.MatrixResult {
			if _, hasDeadline := ctx.Deadline(); hasDeadline || config.MaxDuration != 0 {
				t.Fatalf("default disk run was bounded: context=%v config=%+v", hasDeadline, config)
			}
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok", Metrics: []disk.FioMetrics{{ScenarioID: "4k-q1-read"}}}
		},
	})
	if len(reports) != 1 || reports[0].Status != ReportStatusOK {
		t.Fatalf("unexpected unbounded disk report: %#v", reports)
	}
}

func TestHardwareStageSelectsDeepProfiles(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = true
	cfg.MemoryTestStatus = true
	cfg.DiskTestStatus = true
	cfg.DeepMode = true
	cfg.HardwareBudget = 5 * time.Minute
	cfg.DiskTestPath = t.TempDir()

	var cpuConfig cpu.StructuredConfig
	var memoryConfig memory.BenchmarkConfig
	var deepDiskConfig disk.MatrixConfig
	standardDiskCalls := 0
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		CPU: func(_ context.Context, config cpu.StructuredConfig) cpu.StructuredResult {
			cpuConfig = config
			return cpu.StructuredResult{SchemaVersion: "goecs.cpu/v1", Status: "ok"}
		},
		Memory: func(_ context.Context, config memory.BenchmarkConfig) (memory.BenchmarkResult, error) {
			memoryConfig = config
			return memory.BenchmarkResult{SchemaVersion: "goecs.memory/v1", Status: memory.BenchmarkOK}, nil
		},
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			standardDiskCalls++
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
		},
		DeepDisk: func(_ context.Context, config disk.MatrixConfig) disk.MatrixResult {
			deepDiskConfig = config
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
		},
	})

	if len(reports) != 6 || standardDiskCalls != 0 {
		t.Fatalf("reports=%d standard disk calls=%d, want 6 and 0", len(reports), standardDiskCalls)
	}
	for _, report := range reports[3:] {
		if report.Status != ReportStatusSkipped || report.Reason == "" {
			t.Fatalf("unconfigured optional deep operation was not explicit: %+v", report)
		}
	}
	if cpuConfig.Duration != 20*time.Second || cpuConfig.MaxPrime != 50000 {
		t.Fatalf("unexpected deep CPU config: %+v", cpuConfig)
	}
	if memoryConfig.WorkingSetBytes != 256<<20 || memoryConfig.Iterations != 8 {
		t.Fatalf("unexpected deep memory config: %+v", memoryConfig)
	}
	if deepDiskConfig.SizeBytes != 256<<20 || deepDiskConfig.Runtime != 0 || deepDiskConfig.MaxDuration != 5*time.Minute {
		t.Fatalf("unexpected deep disk config: %+v", deepDiskConfig)
	}
}

func TestDeepDeviceOperationsRequireExplicitTargets(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.DeepMode = true
	reports := collectExplicitDeepHardwareReports(context.Background(), cfg)
	if len(reports) != 3 {
		t.Fatalf("got %d deep placeholders", len(reports))
	}
	for _, report := range reports {
		if report.Status != ReportStatusSkipped || report.Reason == "" {
			t.Fatalf("implicit deep operation was not skipped: %+v", report)
		}
	}
	if got := splitExplicitTargets(" /mnt/a,/mnt/a, /mnt/b "); len(got) != 2 || got[0] != "/mnt/a" || got[1] != "/mnt/b" {
		t.Fatalf("unexpected explicit targets: %#v", got)
	}
}

func TestExplicitDeepHardwareCanRunWithoutStandardHardwareFlags(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.DeepMode = true
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = false
	cfg.DeepBurnDuration = 5 * time.Millisecond
	cfg.HardwareBudget = time.Second
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{})
	if len(reports) != 4 {
		t.Fatalf("explicit deep-only run produced %d reports: %+v", len(reports), reports)
	}
	if reports[2].Name != "cputest.burn" || reports[2].Status != ReportStatusOK {
		t.Fatalf("explicit burn did not run: %+v", reports[2])
	}
}

func TestDeepMultiDiskAutoDiscoveryRunsWithoutStandardHardware(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.DeepMode = true
	cfg.DiskMultiCheck = true
	cfg.CpuTestStatus = false
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = false
	cfg.HardwareBudget = time.Minute

	discoveredCalls, matrixCalls := 0, 0
	var gotPaths []string
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		DiscoverDiskPaths: func() (disk.TestPathInfo, error) {
			discoveredCalls++
			return disk.TestPathInfo{MountPoints: []string{"/mnt/fixture-a", "/mnt/fixture-b"}}, nil
		},
		DeepMultiDisk: func(_ context.Context, paths []string, _ disk.MatrixConfig) disk.MultiPathResult {
			matrixCalls++
			gotPaths = append([]string(nil), paths...)
			return disk.MultiPathResult{SchemaVersion: "goecs.disk/deep-multi-v1", Status: "ok"}
		},
	})

	if discoveredCalls != 1 || matrixCalls != 1 || len(gotPaths) != 2 {
		t.Fatalf("automatic multi-disk discovery was not used once: discover=%d matrix=%d paths=%v", discoveredCalls, matrixCalls, gotPaths)
	}
	if len(reports) != 3 || reports[0].Name != "disktest.deep_multi" || reports[0].Status != ReportStatusOK {
		t.Fatalf("unexpected deep-only reports: %+v", reports)
	}
}

func TestDeepCPUUsesStructuredRunnerOnceAndDoesNotRepeatBurn(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.DeepMode = true
	cfg.DeepBurnDuration = 20 * time.Second
	cfg.CpuTestStatus = true
	cfg.MemoryTestStatus = false
	cfg.DiskTestStatus = false
	cfg.HardwareBudget = time.Minute

	structuredCalls, burnCalls := 0, 0
	var gotConfig cpu.StructuredConfig
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		CPU: func(_ context.Context, config cpu.StructuredConfig) cpu.StructuredResult {
			structuredCalls++
			gotConfig = config
			return cpu.StructuredResult{SchemaVersion: "goecs.cpu/v1", Status: "ok"}
		},
		Burn: func(context.Context, cpu.BurnConfig) cpu.BurnResult {
			burnCalls++
			return cpu.BurnResult{SchemaVersion: "goecs.cpu/burn-v1", Status: "ok"}
		},
	})

	if structuredCalls != 1 || burnCalls != 0 || gotConfig.Duration != 20*time.Second {
		t.Fatalf("deep CPU execution mismatch: structured=%d burn=%d config=%+v", structuredCalls, burnCalls, gotConfig)
	}
	for _, report := range reports {
		if report.Name == "cputest.burn" {
			t.Fatalf("CPU burn was emitted as a second component: %+v", reports)
		}
	}
}

func TestInternationalSpeedFiltersExcludeOnlyMainlandChina(t *testing.T) {
	servers := []speedmodel.ServerMetadata{
		{ID: "cn", Country: "CN"}, {ID: "china", Country: "Mainland China"},
		{ID: "hk", Country: "Hong Kong"}, {ID: "jp", Country: "JP"}, {ID: "unknown"},
	}
	transfers := []transferTargetInput{
		{ID: "prc", Country: "People's Republic of China"}, {ID: "us", Country: "US"}, {ID: "hk", Country: "Hong Kong"},
	}
	filteredServers := internationalSpeedServers(servers)
	filteredTransfers := internationalTransferTargets(transfers)
	if len(servers) != 5 || len(filteredServers) != 2 || filteredServers[0].ID != "hk" || filteredServers[1].ID != "jp" {
		t.Fatalf("unexpected international speed servers: %+v", filteredServers)
	}
	if len(transfers) != 3 || len(filteredTransfers) != 2 || filteredTransfers[0].ID != "us" || filteredTransfers[1].ID != "hk" {
		t.Fatalf("unexpected international transfer targets: %+v", filteredTransfers)
	}
}

func TestInternationalPrivateRegistryDoesNotMutateLoadedSnapshot(t *testing.T) {
	loaded := privatepst.RegistryLoadResult{List: &privatepst.ServerList{TotalServers: 4, Servers: []privatepst.ServerConfig{
		{ID: "cn", Country: "China"}, {ID: "unknown"}, {ID: "hk", Country: "Hong Kong"}, {ID: "de", Country: "DE"},
	}}}
	filtered := filterInternationalPrivateRegistry(loaded)
	if len(loaded.List.Servers) != 4 {
		t.Fatalf("source registry was mutated: %+v", loaded.List.Servers)
	}
	if filtered.List.TotalServers != 2 || len(filtered.List.Servers) != 2 || filtered.List.Servers[0].ID != "hk" || filtered.List.Servers[1].ID != "de" {
		t.Fatalf("unexpected filtered private registry: %+v", filtered.List)
	}
}

func TestEnglishStructuredSpeedFiltersBeforeProbe(t *testing.T) {
	servers := []speedmodel.ServerMetadata{
		{ID: "cn", Host: "cn.test:80", URL: "https://cn.test/upload", Country: "CN", Availability: speedmodel.ServerCandidate},
		{ID: "unknown", Host: "unknown.test:80", URL: "https://unknown.test/upload", Availability: speedmodel.ServerCandidate},
		{ID: "jp", Host: "jp.test:80", URL: "https://jp.test/upload", Country: "JP", Availability: speedmodel.ServerCandidate},
		{ID: "hk", Host: "hk.test:80", URL: "https://hk.test/upload", Country: "Hong Kong", Availability: speedmodel.ServerCandidate},
	}
	transfers := []transferTargetInput{
		{ID: "transfer-cn", Host: "transfer-cn.test", PortFrom: 5201, Country: "China"},
		{ID: "transfer-unknown", Host: "transfer-unknown.test", PortFrom: 5201},
		{ID: "transfer-us", Host: "transfer-us.test", PortFrom: 5201, Country: "US"},
	}
	probed := make([]string, 0)
	var probedMu sync.Mutex
	report := collectSpeedComponentFromRegistryForLanguageWithDependencies(context.Background(), servers, transfers, "en", 2,
		func(_ context.Context, _, address string) (net.Conn, error) {
			probedMu.Lock()
			probed = append(probed, address)
			probedMu.Unlock()
			client, server := net.Pipe()
			go server.Close()
			return client, nil
		}, func(_ context.Context, server speedmodel.ServerMetadata) speedmodel.ThroughputResult {
			return speedmodel.ThroughputResult{ID: server.ID, Status: speedmodel.ThroughputAvailable, DownloadMbps: 100}
		}, nil)
	var payload speedComponentPayload
	if err := json.Unmarshal(report.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Nodes) != 3 || len(payload.Selected) != 2 {
		t.Fatalf("unexpected English speed payload: %+v", payload)
	}
	for _, address := range probed {
		if strings.Contains(address, "cn.test") || strings.Contains(address, "unknown.test") {
			t.Fatalf("excluded target was probed: %q in %v", address, probed)
		}
	}
}

func TestRepresentativeSpeedSelectionSpreadsRegions(t *testing.T) {
	nodes := []speedNodeResult{
		{ID: "jp", Host: "jp.test:80", URL: "https://jp.test/upload", Country: "JP", Availability: "available", LatencyMS: 5},
		{ID: "sg", Host: "sg.test:80", URL: "https://sg.test/upload", Country: "SG", Availability: "available", LatencyMS: 6},
		{ID: "de", Host: "de.test:80", URL: "https://de.test/upload", Country: "DE", Availability: "available", LatencyMS: 100},
	}
	selected := selectRepresentativeSpeedNodes(nodes, 2)
	if len(nodes) != 3 || len(selected) != 2 || selected[0].ID != "jp" || selected[1].ID != "de" {
		t.Fatalf("unexpected representative selection: %+v", selected)
	}
}

func TestStructuredPingTargetsAndOrdering(t *testing.T) {
	routes := []nt3model.ProvinceRoute{{
		Code: "BJ", Name: "Beijing", Province: 1, Short: "BJ",
		Targets: []nt3model.ProvinceCarrierTarget{{Carrier: "ct", IPv4: "192.0.2.10"}},
	}}
	cfg := NewDefaultConfig()
	cfg.Language = "zh"
	cfg.PingScope = "auto"
	chinaTargets := structuredPingTargets(cfg, routes, false)
	if len(chinaTargets) != 1 || chinaTargets[0].Host != "192.0.2.10" {
		t.Fatalf("Chinese automatic targets did not use province registry: %+v", chinaTargets)
	}
	cfg.Language = "en"
	cfg.PingScope = "china"
	internationalTargets := structuredPingTargets(cfg, routes, false)
	if len(internationalTargets) == 0 || internationalTargets[0].Host == "192.0.2.10" {
		t.Fatalf("English targets did not force international scope: %+v", internationalTargets)
	}

	for _, target := range structuredPingTargets(cfg, routes, true) {
		if target.IPVersion != "ipv6" || net.ParseIP(target.Host).To4() != nil {
			t.Fatalf("IPv6-only international targets contain IPv4: %+v", target)
		}
	}

	results := []pingprobe.ICMPResult{
		{Target: pingprobe.ICMPTarget{Name: "Zulu"}, Received: 1, Mean: 5 * time.Millisecond},
		{Target: pingprobe.ICMPTarget{Name: "Alpha"}, Received: 1, Mean: 20 * time.Millisecond},
		{Target: pingprobe.ICMPTarget{Name: "Offline"}, Received: 0},
	}
	sortICMPResults(results, "name")
	if results[0].Target.Name != "Alpha" || results[2].Target.Name != "Zulu" {
		t.Fatalf("name ordering was not applied: %+v", results)
	}
	sortICMPResults(results, "latency")
	if results[0].Target.Name != "Zulu" || results[1].Target.Name != "Alpha" || results[2].Target.Name != "Offline" {
		t.Fatalf("latency ordering was not applied: %+v", results)
	}
}

func TestHardwareStageStopsBeforeStartingNextBenchmarkOnCancel(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = true
	cfg.MemoryTestStatus = true
	cfg.DiskTestStatus = true
	cfg.HardwareBudget = time.Second
	cfg.DiskTestPath = t.TempDir()
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	memoryCalls, diskCalls := 0, 0
	runners := hardwareComponentRunners{
		CPU: func(ctx context.Context, _ cpu.StructuredConfig) cpu.StructuredResult {
			cancel()
			<-ctx.Done()
			return cpu.StructuredResult{SchemaVersion: "goecs.cpu/v1", Status: "canceled", Error: ctx.Err().Error()}
		},
		Memory: func(context.Context, memory.BenchmarkConfig) (memory.BenchmarkResult, error) {
			memoryCalls++
			return memory.BenchmarkResult{SchemaVersion: "goecs.memory/v1", Status: memory.BenchmarkOK}, nil
		},
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			diskCalls++
			return disk.MatrixResult{SchemaVersion: "goecs.disk/v1", Status: "ok"}
		},
	}

	reports := collectHardwareComponentReports(parent, cfg, runners)
	if memoryCalls != 0 || diskCalls != 0 {
		t.Fatalf("later benchmarks started after cancellation: memory=%d disk=%d", memoryCalls, diskCalls)
	}
	if len(reports) != 3 || reports[0].Status != ReportStatusCanceled || reports[1].Status != ReportStatusCanceled || reports[2].Status != ReportStatusCanceled {
		t.Fatalf("cancellation was not propagated to all enabled components: %#v", reports)
	}
}

func TestHardwareStageUsesOneBudgetAndStopsAtDeadline(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = true
	cfg.MemoryTestStatus = true
	cfg.DiskTestStatus = true
	cfg.HardwareBudget = 20 * time.Millisecond
	cfg.DiskTestPath = t.TempDir()
	memoryCalls, diskCalls := 0, 0
	started := time.Now()
	reports := collectHardwareComponentReports(context.Background(), cfg, hardwareComponentRunners{
		CPU: func(ctx context.Context, _ cpu.StructuredConfig) cpu.StructuredResult {
			<-ctx.Done()
			return cpu.StructuredResult{SchemaVersion: "goecs.cpu/v1", Status: "canceled", Error: ctx.Err().Error()}
		},
		Memory: func(context.Context, memory.BenchmarkConfig) (memory.BenchmarkResult, error) {
			memoryCalls++
			return memory.BenchmarkResult{}, nil
		},
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			diskCalls++
			return disk.MatrixResult{}
		},
	})
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("hardware stage did not return promptly after deadline: %s", elapsed)
	}
	if memoryCalls != 0 || diskCalls != 0 {
		t.Fatalf("later benchmarks started after shared deadline: memory=%d disk=%d", memoryCalls, diskCalls)
	}
	if len(reports) != 3 {
		t.Fatalf("got %d component reports, want 3: %#v", len(reports), reports)
	}
	for _, report := range reports {
		if report.Status != ReportStatusTimeout || report.Reason == "" {
			t.Fatalf("component %q did not retain shared deadline result: %#v", report.Name, report)
		}
	}
}

func TestStructuredPostLegacyCollectionSkipsHardware(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.BasicStatus = false
	cfg.CpuTestStatus = true
	cfg.MemoryTestStatus = true
	cfg.DiskTestStatus = true
	reports := collectHardwareComponentReports(skipStructuredHardware(context.Background()), cfg, hardwareComponentRunners{
		CPU: func(context.Context, cpu.StructuredConfig) cpu.StructuredResult {
			t.Fatal("CPU benchmark repeated")
			return cpu.StructuredResult{}
		},
		Memory: func(context.Context, memory.BenchmarkConfig) (memory.BenchmarkResult, error) {
			t.Fatal("memory benchmark repeated")
			return memory.BenchmarkResult{}, nil
		},
		Disk: func(context.Context, disk.MatrixConfig) disk.MatrixResult {
			t.Fatal("disk benchmark repeated")
			return disk.MatrixResult{}
		},
	})
	if len(reports) != 0 {
		t.Fatalf("post-legacy hardware should be omitted, got %#v", reports)
	}
}

func TestPublicIPMustUseTheCompleteResponse(t *testing.T) {
	for _, tc := range []struct{ input, family, want string }{
		{"192.0.2.123\n", "ipv4", "192.0.2.123"},
		{"2001:db8::100", "ipv6", "2001:db8::100"},
		{"2001:db8::10", "ipv4", ""},
		{"192.0.2.1 garbage", "ipv4", ""},
		{"::ffff:192.0.2.1", "ipv4", ""},
		{"::ffff:192.0.2.1", "ipv6", ""},
		{"127.0.0.1", "ipv4", ""},
		{"fd00::1", "ipv6", ""},
		{"192.0.2.1" + strings.Repeat(" ", 128), "ipv4", ""},
	} {
		got := readPublicIP(iotest.OneByteReader(strings.NewReader(tc.input)), tc.family)
		if got != tc.want {
			t.Errorf("readPublicIP(%q, %q) = %q", tc.input, tc.family, got)
		}
	}
}

func TestStructuredIdentityRetainsPartialResultOnFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct{ v4, v6 string }{{"1.1.1.1", ""}, {"", "2606:4700:4700::1111"}} {
		v4, v6 := structuredIdentity(ctx, tc.v4, tc.v6, true, true)
		if v4 != tc.v4 || v6 != tc.v6 {
			t.Fatalf("existing address lost: %s %s", v4, v6)
		}
	}
}

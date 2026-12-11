package main

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/oneclickvirt/basics/network/resolver"
	"github.com/oneclickvirt/ecs/internal/params"
	speedtestmodel "github.com/oneclickvirt/speedtest/model"
	showwinspeedtest "github.com/showwin/speedtest-go/speedtest"
)

func TestSpeedtestDependencyContract(t *testing.T) {
	componentPin := pinnedSpeedtestModuleVersion(t, "github.com/oneclickvirt/speedtest")
	if got := speedtestmodel.SpeedTestVersion; got != componentPin {
		t.Fatalf("speedtest component version = %q, want %q", got, componentPin)
	}
	libraryPin := strings.TrimPrefix(pinnedSpeedtestModuleVersion(t, "github.com/showwin/speedtest-go"), "v")
	if got := showwinspeedtest.Version(); got != libraryPin {
		t.Fatalf("speedtest-go version = %q, want %q", got, libraryPin)
	}
	client := speedtestmodel.NewThroughputHTTPClient(speedtestmodel.NetworkIPv4, time.Second)
	transport, ok := client.Transport.(*http.Transport)
	if !ok || !transport.DisableKeepAlives {
		t.Fatalf("speedtest throughput transport = %#v, want isolated HTTP connections", client.Transport)
	}
}

func pinnedSpeedtestModuleVersion(t *testing.T, module string) string {
	t.Helper()
	contents, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(contents), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[0] == module {
			return fields[1]
		}
	}
	t.Fatalf("module %s is not pinned", module)
	return ""
}

func TestEmbeddedResolverCatalogIncludesValidatedDoT(t *testing.T) {
	for _, endpoint := range resolver.DefaultEndpoints() {
		if endpoint.Name == "360 Public DNS" && endpoint.URL == "tls://dot.360.cn:853" {
			return
		}
	}
	t.Fatal("goecs did not load the validated 360 DoT endpoint from basics")
}

func TestApplyEnvironmentDefaultsPreservesMenuWhenNonInteractive(t *testing.T) {
	// noninteractive env var should NOT disable the menu.
	// Menu should only be disabled via explicit CLI flag -menu=false.
	// The noninteractive env var is used by goecs.sh install script
	// and should not leak to affect goecs runtime behavior.
	t.Setenv("noninteractive", "true")
	cfg := params.NewConfig("test")

	applyEnvironmentDefaults(cfg)

	if !cfg.MenuMode {
		t.Fatalf("MenuMode should remain enabled even in non-interactive mode; menu is controlled by -menu flag only")
	}
}

func TestApplyEnvironmentDefaultsKeepsExplicitMenuFlag(t *testing.T) {
	t.Setenv("noninteractive", "true")
	cfg := params.NewConfig("test")
	cfg.UserSetFlags["menu"] = true
	cfg.MenuMode = true

	applyEnvironmentDefaults(cfg)

	if !cfg.MenuMode {
		t.Fatalf("explicit menu flag should be preserved")
	}
}

func TestApplyEnvironmentDefaultsRespectsExplicitMenuFalse(t *testing.T) {
	// Explicit -menu=false should still work
	cfg := params.NewConfig("test")
	cfg.UserSetFlags["menu"] = true
	cfg.MenuMode = false

	applyEnvironmentDefaults(cfg)

	if cfg.MenuMode {
		t.Fatalf("explicit -menu=false should be respected")
	}
}

func TestStructuredCLIRequiresExplicitJSONOutput(t *testing.T) {
	cfg := params.NewConfig("test")
	if shouldRunStructuredCLI(cfg) {
		t.Fatal("structured adapters must not replace the default streaming text runner")
	}
	for _, path := range []string{"-", "report.json"} {
		cfg.JSONPath = path
		if !shouldRunStructuredCLI(cfg) {
			t.Fatalf("JSON path %q did not select structured CLI mode", path)
		}
	}
}

func TestLegacyDeadlineKeepsOneCleanupWindow(t *testing.T) {
	for _, test := range []struct {
		maximum, soft time.Duration
	}{
		{maximum: 15 * time.Second, soft: 12 * time.Second},
		{maximum: 15 * time.Minute, soft: 14*time.Minute + 30*time.Second},
		{maximum: 0, soft: 0},
	} {
		soft, hard := legacyDeadlineWindows(test.maximum)
		if soft != test.soft || hard != test.maximum {
			t.Fatalf("legacyDeadlineWindows(%s) = %s, %s", test.maximum, soft, hard)
		}
	}
}

func TestUploadDisabledDoesNotDisableSecuritySection(t *testing.T) {
	previous := configs
	defer func() { configs = previous }()
	configs = params.NewConfig("test")
	configs.Language = "zh"
	configs.EnableUpload = false
	configs.SecurityTestStatus = true
	handleLanguageSpecificSettings()
	if !configs.SecurityTestStatus {
		t.Fatal("security section was disabled when only result upload was disabled")
	}
}

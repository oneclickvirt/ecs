package runner

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oneclickvirt/ecs/internal/params"
	"github.com/oneclickvirt/ecs/internal/tests"
	"github.com/oneclickvirt/ecs/utils"
)

// The first network chapter must become visible after fio even when a later
// diagnostic is still running. Collecting the whole group first regresses the
// v0.1.174 workflow and makes an otherwise completed chapter look hung.
func TestLegacyWorkflowPublishesCompletedChaptersBeforeSlowDiagnostic(t *testing.T) {
	for _, cancelAfterFirst := range []bool{false, true} {
		name := "complete"
		if cancelAfterFirst {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			slowRelease := make(chan struct{})
			slowStarted := make(chan struct{})
			slowDone := make(chan struct{})
			emitted := make(chan string, 4)
			speedStarted := make(chan struct{}, 1)
			done := make(chan struct{})
			plan := legacyWorkflowPlan{
				hardware: []bufferedTask{{name: "disk", run: func(context.Context) string {
					return "fio finished\n"
				}}},
				independent: []bufferedTask{
					{name: "media", run: func(context.Context) string { return "media finished\n" }},
					{name: "routes", run: func(ctx context.Context) string {
						defer close(slowDone)
						close(slowStarted)
						select {
						case <-slowRelease:
							return "routes finished\n"
						case <-ctx.Done():
							return ""
						}
					}},
				},
				speed: func(context.Context) { speedStarted <- struct{}{} },
				emit:  func(value string) { emitted <- value },
			}
			go func() {
				runLegacyWorkflowPlan(ctx, plan)
				close(done)
			}()
			t.Cleanup(func() {
				cancel()
				<-done
				<-slowDone
			})
			for _, want := range []string{"fio finished\n", "media finished\n"} {
				select {
				case got := <-emitted:
					if got != want {
						t.Fatalf("chapter = %q, want %q", got, want)
					}
				case <-time.After(time.Second):
					t.Fatalf("completed chapter %q is waiting for a later diagnostic", want)
				}
			}
			<-slowStarted
			select {
			case <-speedStarted:
				t.Fatal("throughput overlapped the unfinished diagnostic")
			default:
			}
			if cancelAfterFirst {
				cancel()
			} else {
				close(slowRelease)
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("workflow did not finish after release or cancellation")
			}
			if cancelAfterFirst {
				select {
				case <-speedStarted:
					t.Fatal("throughput started after cancellation")
				case value := <-emitted:
					t.Fatalf("chapter emitted after cancellation: %q", value)
				default:
				}
			} else {
				if got := <-emitted; got != "routes finished\n" {
					t.Fatalf("last diagnostic = %q", got)
				}
				select {
				case <-speedStarted:
				default:
					t.Fatal("throughput did not start after diagnostics completed")
				}
			}
		})
	}
}

func TestFullConcurrentWorkflowKeepsOutputBufferedUntilAllStagesFinish(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan string, 3)
	finished := make(chan string, 3)
	releases := map[string]chan struct{}{
		"basic": make(chan struct{}), "disk": make(chan struct{}), "speed": make(chan struct{}),
	}
	task := func(name string) bufferedTask {
		return bufferedTask{name: name, run: func(ctx context.Context) string {
			started <- name
			select {
			case <-releases[name]:
			case <-ctx.Done():
			}
			finished <- name
			return name
		}}
	}
	emitted := make(chan string, 3)
	done := make(chan struct{})
	go func() {
		runLegacyWorkflowPlan(ctx, legacyWorkflowPlan{
			fullConcurrent: true, concurrentBasics: ptrBufferedTask(task("basic")),
			hardware: []bufferedTask{task("disk")}, concurrentSpeed: ptrBufferedTask(task("speed")),
			emit: func(value string) { emitted <- value },
		})
		close(done)
	}()
	t.Cleanup(func() { cancel(); <-done })
	for range 3 {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("concurrent suite did not start every stage")
		}
	}
	close(releases["basic"])
	close(releases["disk"])
	<-finished
	<-finished
	select {
	case value := <-emitted:
		t.Fatalf("concurrent output escaped while speed was running: %q", value)
	case <-time.After(25 * time.Millisecond):
	}
	close(releases["speed"])
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("concurrent suite did not finish")
	}
	for _, want := range []string{"basic", "disk", "speed"} {
		if got := <-emitted; got != want {
			t.Fatalf("concurrent chapter = %q, want %q", got, want)
		}
	}
}

// CLI and JSON-file runs do not receive the readiness channel supplied by the
// structured API. Their dependent route tasks still need the same guarantee.
func TestConcurrentCLIUsesPrecheckAndPublishesIdentity(t *testing.T) {
	cfg := &params.Config{Choice: "2", Language: "zh", UtTestStatus: true, BacktraceStatus: true}
	network := utils.NetCheckResult{Connected: true, StackType: "IPv4", HasIPv4: true}
	oldMedia, oldUpstream := runLegacyMedia, runLegacyUpstream
	t.Cleanup(func() { runLegacyMedia, runLegacyUpstream = oldMedia, oldUpstream })
	runLegacyMedia = func(language, region, version string, received utils.NetCheckResult) string {
		if received != network {
			t.Errorf("unlock network = %+v, want %+v", received, network)
		}
		return "Provider    YES\n"
	}
	runLegacyUpstream = func(ctx context.Context, language string, ipv6Only bool) string {
		ready, _ := ctx.Value(identityReadyContextKey{}).(*identityReadiness)
		if ready == nil {
			t.Error("concurrent CLI omitted the IP identity publication channel")
		} else {
			select {
			case <-ready.done:
			default:
				t.Error("route check read IP identity before publication")
			}
		}
		return "route complete\n"
	}
	var basic, security, email, media, ping, output string
	var outputMu, infoMu sync.Mutex
	runLegacyTests(context.Background(), network, cfg, nil, nil, nil, &basic, &security, &email, &media, &ping,
		&output, "", time.Now(), &outputMu, &infoMu)
	if !strings.Contains(output, "Provider    YES") || (runtime.GOOS != "windows" && !strings.Contains(output, "route complete")) {
		t.Fatalf("missing concurrent chapter: %q", output)
	}
}

func TestCanceledConcurrentReportKeepsCompletedChaptersInOrder(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan string, 1)
	pending := make(chan string, 1)
	last := make(chan string, 1)
	first <- "basic"
	last <- "media"
	cancel()
	got := collectBufferedTaskResults(ctx, []<-chan string{first, pending, last})
	if len(got) != 3 || got[0] != "basic" || got[1] != "" || got[2] != "media" {
		t.Fatalf("completed chapters lost at cancellation: %q", got)
	}
}

func TestSecurityStageUsesPublishedAddresses(t *testing.T) {
	oldProbe, previous4, previous6 := runLegacySecurity, tests.IPV4, tests.IPV6
	t.Cleanup(func() { runLegacySecurity, tests.IPV4, tests.IPV6 = oldProbe, previous4, previous6 })
	tests.IPV4, tests.IPV6 = "1.1.1.1", "2606:4700:4700::1111"
	runLegacySecurity = func(_ context.Context, _ utils.NetCheckResult, v4, v6, language string) string {
		if v4 != tests.IPV4 || v6 != tests.IPV6 || language != "zh" {
			t.Fatalf("lost identity: %q %q %q", v4, v6, language)
		}
		return "quality result\n"
	}
	var quality string
	text := bufferedSecuritySection(context.Background(), &params.Config{Language: "zh"}, utils.NetCheckResult{Connected: true}, &quality, nil)
	if quality != "quality result\n" || !strings.Contains(text, quality) {
		t.Fatalf("lost partial quality report %q", text)
	}
}

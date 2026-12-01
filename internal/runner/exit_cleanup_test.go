package runner

import (
	"context"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
)

func TestStopBenchmarkChildren(t *testing.T) {
	const role = "GOECS_CHILD_CLEANUP_TEST"
	switch os.Getenv(role) {
	case "child":
		time.Sleep(20 * time.Second)
		return
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=^TestStopBenchmarkChildren$")
		child.Env = append(os.Environ(), role+"=child")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		defer child.Process.Kill()
		StopBenchmarkChildren()
		if err := child.Wait(); err == nil {
			t.Fatal("benchmark child continued after cancellation")
		}
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	parent := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStopBenchmarkChildren$")
	parent.Env = append(os.Environ(), role+"=parent")
	if output, err := parent.CombinedOutput(); err != nil {
		t.Fatalf("cleanup process: %v: %s", err, output)
	}
}

func TestRunExitCleanupRunsOnceConcurrently(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	SetExitCleanup(func() {
		mu.Lock()
		calls++
		mu.Unlock()
	})
	defer SetExitCleanup(nil)

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runExitCleanup()
		}()
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("cleanup callback called %d times, want once", calls)
	}
}

func TestRunExitCleanupRecoversPanic(t *testing.T) {
	called := false
	SetExitCleanup(func() {
		called = true
		panic("cleanup failure")
	})
	defer SetExitCleanup(nil)
	runExitCleanup()
	if !called {
		t.Fatal("cleanup callback was not called")
	}
	// A recovered callback remains one-shot even after a panic.
	runExitCleanup()
}

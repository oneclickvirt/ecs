package utils

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidatePasteUploadSize(t *testing.T) {
	for _, test := range []struct {
		name    string
		size    int64
		wantErr bool
	}{
		{name: "empty", size: 0},
		{name: "exact limit", size: MaxPasteUploadBytes},
		{name: "one byte over", size: MaxPasteUploadBytes + 1, wantErr: true},
		{name: "negative", size: -1, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validatePasteUploadSize(test.size)
			if (err != nil) != test.wantErr {
				t.Fatalf("validatePasteUploadSize(%d) error = %v, wantErr=%t", test.size, err, test.wantErr)
			}
			if test.wantErr && !strings.Contains(err.Error(), "80 KiB") {
				t.Fatalf("limit error = %v", err)
			}
		})
	}
}

func TestUploadTextContextHonorsCancellationBeforeFileAccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := UploadTextContext(ctx, "/path/that/must/not/be/read")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected upload error: %v", err)
	}
}

func TestProcessAndUploadPreservesLastReportAndOutputDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "goecs.txt")
	ProcessAndUpload("\x1b[32mcomplete\x1b[0m\n", path, false, "en")
	ProcessAndUpload("  \n", path, false, "en")
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "complete\n" {
		t.Fatalf("saved report = %q, %v", got, err)
	}
	outputDir := filepath.Join(dir, "directory")
	if err := os.Mkdir(outputDir, 0700); err != nil {
		t.Fatal(err)
	}
	ProcessAndUpload("next report", outputDir, false, "en")
	info, err := os.Stat(outputDir)
	if err != nil || !info.IsDir() {
		t.Fatalf("lost output directory: %v", err)
	}
	left, err := filepath.Glob(filepath.Join(dir, ".goecs-report-*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("leftover reports %v: %v", left, err)
	}
}

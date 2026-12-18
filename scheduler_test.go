package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSchedulerPersistence(t *testing.T) {
	config := t.TempDir()
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	path := filepath.Join(config, "job.js")
	if err := os.WriteFile(path, []byte("return 123;"), 0600); err != nil {
		t.Fatal(err)
	}

	var scheduler taskScheduler
	t.Cleanup(scheduler.close)
	if _, err := scheduler.change(func(tasks []scheduledTask) ([]scheduledTask, error) {
		return appendTask(tasks, path, "0 0 0 1 1 *", false)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := scheduler.change(func(tasks []scheduledTask) ([]scheduledTask, error) {
		return editTask(tasks, "1", path, "0 0 0 1 13 *")
	}); err == nil {
		t.Fatal("accepted invalid month")
	}
	if _, err := scheduler.change(func(tasks []scheduledTask) ([]scheduledTask, error) {
		return changeTaskNumber(tasks, "1", false)
	}); err != nil {
		t.Fatal(err)
	}
	scheduler.close()

	var restored taskScheduler
	t.Cleanup(restored.close)
	summary, err := restored.change(nil)
	if err != nil || !strings.Contains(summary, "job.js · 0 0 0 1 1 * · 已停用") {
		t.Fatalf("unexpected restored summary %q: %v", summary, err)
	}
	if result, err := restored.runNumber(context.Background(), "1"); err != nil || result != "任务已完成 · 123" {
		t.Fatalf("manual job = %q: %v", result, err)
	}
	summary, err = restored.change(nil)
	if err != nil || !strings.Contains(summary, "运行记录") || !strings.Contains(summary, "任务已完成 · 123") {
		t.Fatalf("unexpected run record %q: %v", summary, err)
	}
}

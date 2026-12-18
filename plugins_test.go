package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPluginInstallRefreshAndDisable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	var version atomic.Int32
	version.Store(1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if current := version.Load(); current > 0 {
			fmt.Fprintf(w, "const onRun = async () => %d;", current)
		} else {
			fmt.Fprint(w, "const onRun = ;")
		}
	}))
	defer server.Close()
	ctx := context.Background()
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.install(ctx, server.URL+"/sample.js", ""); err != nil {
		t.Fatal(err)
	}
	store, err = openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	run := func(want string) {
		t.Helper()
		if got, err := store.run(ctx, "1"); err != nil || !strings.HasSuffix(got, want) {
			t.Fatalf("plugin run = %q, %v", got, err)
		}
	}
	run(" · 1")
	version.Store(2)
	if err := store.refresh(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	run(" · 2")
	version.Store(0)
	if err := store.refresh(ctx, "1"); err == nil {
		t.Fatal("accepted an invalid update")
	}
	run(" · 2")
	if err := store.change("1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.run(ctx, "1"); err == nil {
		t.Fatal("ran a disabled plugin")
	}
	if err := store.change("1", true); err != nil {
		t.Fatal(err)
	}
}

func TestPluginImportAndScheduledHook(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	ctx := context.Background()
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "input.js")
	code := "const onGenerate = config => ({ ...config, mode: 'direct' }); const onTask = async () => 7;"
	if err := os.WriteFile(file, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.install(ctx, file, "test"); err != nil {
		t.Fatal(err)
	}
	if err := store.configureHooks("1", "onGenerate"); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "original.yaml")
	if err := os.WriteFile(source, []byte("mode: rule"), 0600); err != nil {
		t.Fatal(err)
	}
	generated, err := importProfile(ctx, source, "", "")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(generated)
	if err != nil || generated == source || !strings.Contains(string(data), "mode: direct") {
		t.Fatalf("unexpected generated profile %s: %q, %v", generated, data, err)
	}
	tasks, err := appendPluginTask(nil, "1", "0 0 0 1 1 *")
	if err != nil {
		t.Fatal(err)
	}
	var scheduler taskScheduler
	result, err := scheduler.runTask(ctx, tasks[0])
	if err != nil || result != "test 已完成 · 7" {
		t.Fatalf("unexpected task result %q: %v", result, err)
	}
	if err := store.change("1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := scheduler.runTask(ctx, tasks[0]); err == nil {
		t.Fatal("ran a disabled plugin from a saved task")
	}
}

func TestPluginManifestMergesConcurrentManagementAndStatus(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	file := filepath.Join(dir, "merge.js")
	if err := os.WriteFile(file, []byte(`const onRun = () => 0;`), 0600); err != nil {
		t.Fatal(err)
	}
	initial, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := initial.install(ctx, file, "initial"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	initialFile := initial.plugins[0].File
	const workers = 18
	ready, start, done := make(chan struct{}, workers), make(chan struct{}), make(chan error, workers)
	for worker := 0; worker < workers; worker++ {
		go func(worker int) {
			store, err := openPluginLibrary()
			ready <- struct{}{}
			<-start
			if err != nil {
				done <- err
				return
			}
			switch worker % 3 {
			case 0:
				for round := 0; round < 20 && err == nil; round++ {
					err = store.saveStatus(initialFile, 7)
				}
			case 1:
				err = store.configureSettings(ctx, "1", `{"Label":"persist"}`)
				if err == nil {
					err = store.configureHooks("1", "onStartup")
				}
			case 2:
				err = store.install(ctx, file, fmt.Sprintf("added-%d", worker))
			}
			done <- err
		}(worker)
	}
	for worker := 0; worker < workers; worker++ {
		<-ready
	}
	close(start)
	for worker := 0; worker < workers; worker++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	fresh, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh.plugins) != 7 {
		t.Fatalf("concurrent installs lost: %d", len(fresh.plugins))
	}
	index, err := findPluginFile(fresh.plugins, initialFile)
	if err != nil {
		t.Fatal(err)
	}
	plugin := fresh.plugins[index]
	if plugin.Status != 7 || plugin.Settings["Label"] != "persist" || len(plugin.Triggers) != 1 || plugin.Triggers[0] != "onStartup" {
		t.Fatalf("management/status fields were overwritten: %#v", plugin)
	}
	// Remove from the original one-item snapshot after other plugins arrived.
	// A late status write must neither restore that item nor discard additions.
	if err := initial.changeContext(ctx, "1", true); err != nil {
		t.Fatal(err)
	}
	if err := initial.saveStatus(initialFile, 9); err != nil {
		t.Fatal(err)
	}
	fresh, err = openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh.plugins) != 6 {
		t.Fatalf("stale removal/status changed other plugins: %d", len(fresh.plugins))
	}
	if _, err := findPluginFile(fresh.plugins, initialFile); err == nil {
		t.Fatal("removed plugin was restored")
	}
}

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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

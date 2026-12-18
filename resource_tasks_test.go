package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestScopedSubscriptionRefreshUsesStableIDsAndPreservesOtherProfiles(t *testing.T) {
	dir := pluginTestData(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte("mode: direct\nrules: ['MATCH,DIRECT']\n"))
	}))
	defer server.Close()
	library := profileLibrary{Profiles: []savedProfile{{ID: "target", Name: "target", Source: server.URL, Path: filepath.Join(dir, "before.yaml")}, {ID: "other", Name: "other", Source: server.URL + "/other", Path: filepath.Join(dir, "other.yaml")}}}
	if err := library.save(); err != nil {
		t.Fatal(err)
	}
	if _, err := refreshSelectedSubscriptions(context.Background(), []string{"missing"}); err == nil {
		t.Fatal("missing scope accepted")
	}
	if calls != 0 {
		t.Fatal("scope failure triggered download")
	}
	if _, err := refreshSelectedSubscriptions(context.Background(), []string{"target"}); err != nil {
		t.Fatal(err)
	}
	updated, err := readLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || updated.Profiles[0].ID != "target" || updated.Profiles[0].Path == library.Profiles[0].Path || updated.Profiles[1].Path != library.Profiles[1].Path {
		t.Fatalf("calls=%d library=%#v", calls, updated)
	}
}

func TestPluginTaskExecutionDoesNotRefreshPluginSource(t *testing.T) {
	dir := pluginTestData(t)
	path := filepath.Join(dir, "task.js")
	if err := writePluginFile(path, []byte(`function onTask(){return "ran"}`)); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.install(context.Background(), path, "task"); err != nil {
		t.Fatal(err)
	}
	if _, err := runSelectedPlugins(context.Background(), []string{store.plugins[0].File}); err != nil {
		t.Fatal(err)
	}
	if _, err := runSelectedPlugins(context.Background(), []string{"missing"}); err == nil {
		t.Fatal("unknown plugin accepted")
	}
}

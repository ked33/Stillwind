package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestGenerateProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "profile.yaml")
	script := filepath.Join(dir, "generate.js")
	input := []byte("mode: rule\nproxy-groups:\n  - name: Auto\n    use: [remote]\n")
	if err := os.WriteFile(path, input, 0600); err != nil {
		t.Fatal(err)
	}
	code := "async function onGenerate(config) { await Promise.resolve(); config.mode = 'global'; return config; }"
	if err := os.WriteFile(script, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}

	generated, err := importProfile(context.Background(), path, script, "")
	if err != nil {
		t.Fatal(err)
	}
	if generated == path || filepath.Dir(generated) != dir {
		t.Fatalf("unexpected generated path %s", generated)
	}
	data, err := os.ReadFile(generated)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Mode string
		Groups []struct{ Use []string } `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if config.Mode != "global" || len(config.Groups) != 1 || len(config.Groups[0].Use) != 1 || config.Groups[0].Use[0] != "remote" {
		t.Fatalf("unexpected config %#v", config)
	}
	original, err := os.ReadFile(path)
	if err != nil || string(original) != string(input) {
		t.Fatal("original profile changed")
	}
}

func TestGenerateProfileInterrupt(t *testing.T) {
	script := filepath.Join(t.TempDir(), "loop.js")
	if err := os.WriteFile(script, []byte("function onGenerate(config) { for (;;) {} }"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := generateProfile(ctx, script, []byte("mode: rule")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestSubscriptionHookPreservesProviders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "subscribe.js")
	code := "function onSubscribe(proxies) { proxies[0].name = 'renamed'; return proxies; }"
	if err := os.WriteFile(path, []byte(code), 0600); err != nil {
		t.Fatal(err)
	}
	input := []byte("proxies:\n- name: original\n  type: direct\nproxy-groups:\n- name: Auto\n  use: [remote]\n")
	output, err := processSubscription(context.Background(), path, input)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Proxies []struct{ Name string }
		Groups  []struct{ Use []string } `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal(output, &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Proxies) != 1 || config.Proxies[0].Name != "renamed" || len(config.Groups) != 1 || len(config.Groups[0].Use) != 1 || config.Groups[0].Use[0] != "remote" {
		t.Fatalf("unexpected config %#v", config)
	}
}

func TestTaskScript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "task.js")
	for _, tc := range []struct {
		code string
		want string
	}{
		{"await Promise.resolve();", "任务已完成"},
		{"return await Promise.resolve(42);", "任务已完成 · 42"},
	} {
		if err := os.WriteFile(path, []byte(tc.code), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := runTaskScript(context.Background(), path); err != nil || got != tc.want {
			t.Fatalf("result = %q, %v, want %q", got, err, tc.want)
		}
	}
}

func TestSubscriptionRequestAndUsage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.UserAgent() != "Stillwind-Test" || r.Header.Get("X-Fixture") != "enabled" {
			t.Errorf("unexpected subscription request: %s", r.Method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Subscription-Userinfo", "upload=100; download=200; total=1500; expire=2000000000")
		_, _ = w.Write([]byte("proxies:\n  - {name: test, type: direct}\n"))
	}))
	defer server.Close()

	options, err := parseSubscriptionOptions(`{"Method":"POST","UserAgent":"Stillwind-Test","Headers":{"X-Fixture":"enabled"},"Timeout":5,"Direct":true}`)
	if err != nil {
		t.Fatal(err)
	}
	var stats subscriptionStats
	if _, err := fetchProfile(context.Background(), server.URL, "", "", options, &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Nodes != 1 || stats.Updated == 0 || stats.Upload != 100 || stats.Download != 200 || stats.Total != 1500 || stats.Expire != 2000000000 {
		t.Fatalf("unexpected subscription statistics: %+v", stats)
	}
	if _, err := parseSubscriptionOptions(`{"Timeot":5}`); err == nil {
		t.Fatal("unknown option accepted")
	}
}

func TestPluginTools(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.js")
	source := `
		const value = window.Plugins.YAML.parse("name: 中文😀");
		const encoded = Plugins.base64UrlEncode(value.name);
		if (encoded.includes("=")) throw Error("padding");
		value.name = Plugins.base64Decode(" " + encoded);
		return Plugins.YAML.parse(Plugins.YAML.stringify(value)).name;
	`
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := runJavaScript(context.Background(), path, "task", "", true, true)
	if err != nil || string(got) != `"中文😀"` {
		t.Fatalf("got %s, err %v", got, err)
	}
}

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func pluginTestData(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	return dir
}

func TestPluginFactorySettingsAndLifecycle(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "factory.js")
	source := `
export default async Plugin => {
	if (Plugin.configuration[0].key !== "Label") throw Error("metadata field names");
	let runs = 0;
	const log = async event => {
		const old = await Plugins.FileExists("events.txt") ? await Plugins.ReadFile("events.txt") : "";
		await Plugins.WriteFile("events.txt", old + event + "\n");
	};
	return {
		onInstall: () => log("install:" + Plugin.Label),
		onEnabled: () => log("enabled"),
		onDisabled: () => log("disabled"),
		onDispose: () => log("dispose"),
		onUninstall: () => log("uninstall"),
		onConfigure: (config, old) => log("configure:" + old.Label + ":" + config.Label),
		onRun: async () => { await Plugins.sleep(1); return (++runs) + ":" + Plugin.Label; }
	};
};
`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	entry := pluginCatalogItem{ID: "factory", Version: "v1", Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(source))), Configuration: []pluginConfiguration{{Key: "Label", Value: "默认😀"}}}
	ctx := context.Background()
	if err := store.installWithCatalog(ctx, file, "factory", entry); err != nil {
		t.Fatal(err)
	}
	run := func(want string) {
		t.Helper()
		got, err := store.run(ctx, "1")
		if err != nil || !strings.HasSuffix(got, want) {
			t.Fatalf("run = %q, %v; want suffix %q", got, err, want)
		}
	}
	run(` · "1:默认😀"`)
	if err := store.configureSettings(ctx, "1", `{"Label":"自定义中文"}`); err != nil {
		t.Fatal(err)
	}
	run(` · "2:自定义中文"`)
	store, err = openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if got := store.plugins[0].configurationValues()["Label"]; got != "自定义中文" {
		t.Fatalf("setting = %v", got)
	}
	if err := store.changeContext(ctx, "1", false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.run(ctx, "1"); err == nil {
		t.Fatal("disabled plugin ran")
	}
	if err := store.changeContext(ctx, "1", false); err != nil {
		t.Fatal(err)
	}
	run(` · "1:自定义中文"`)
	if err := store.changeContext(ctx, "1", true); err != nil {
		t.Fatal(err)
	}
	base, err := stillwindDataDir()
	if err != nil {
		t.Fatal(err)
	}
	events, err := os.ReadFile(filepath.Join(base, "events.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "install:默认😀\nconfigure:默认😀:自定义中文\ndisabled\ndispose\nenabled\ndisabled\ndispose\nuninstall\n"
	if string(events) != want {
		t.Fatalf("events = %q, want %q", events, want)
	}
	if len(store.plugins) != 0 {
		t.Fatal("plugin was not removed")
	}
}

func TestPluginRequestsDownloadsAndAsyncTimers(t *testing.T) {
	dir := pluginTestData(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/file" {
			_, _ = w.Write([]byte("download😀"))
			return
		}
		if r.Method == http.MethodPost {
			var input map[string]string
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["name"] != "中文" || r.Header.Get("X-Plugin") != "yes" {
				t.Errorf("request body/headers = %#v, %v", input, err)
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"value":"ok😀"}`))
	}))
	defer server.Close()
	file := filepath.Join(dir, "request.js")
	source := fmt.Sprintf(`
	const url = %q;
	const canceled = setTimeout(() => { throw Error("canceled timer fired"); }, 0);
	clearTimeout(canceled);
	const marker = await new Promise(resolve => setTimeout(resolve, 1, "timer"));
	const response = await Plugins.Requests({url, method: "POST", headers: {"Content-Type":"application/json", "X-Plugin":"yes"}, body:{name:"中文"}});
	let progress = 0;
	await Plugins.Download(url + "/file", "download.txt", {}, current => { progress = current; }, {Sha256: %q});
	if (progress === 0) throw Error("no progress");
	const content = await Plugins.ReadFile("download.txt");
	await Plugins.CopyFile("download.txt", "copy.txt");
	await Plugins.MoveFile("copy.txt", "moved.txt");
	const files = await Plugins.ReadDir("data");
	if (!files.some(file => file.name === "moved.txt")) throw Error("missing moved file");
	await Plugins.RemoveFile("moved.txt");
	return [marker, response.body.value, content, await Plugins.FileExists("moved.txt")];
	`, server.URL, fmt.Sprintf("%x", sha256.Sum256([]byte("download😀"))))
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := runJavaScript(context.Background(), file, "task", "", true, true)
	if err != nil || string(got) != `["timer","ok😀","download😀",false]` {
		t.Fatalf("output = %s, %v", got, err)
	}
}

func TestPluginNamedExportsAndHookMetadata(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "named.js")
	source := "const text = `export default remains text`; const regex = /export default/;\n" +
		"export const onGenerate = async (config, profile) => { config.name = profile.name; config.note = text; return config; };\n" +
		"const subscription = (proxies, info) => proxies.map(proxy => ({...proxy, name: info.name}));\nexport {subscription as onSubscribe};\n"
	if err := validatePluginScript([]byte(source)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.install(context.Background(), file, "named"); err != nil {
		t.Fatal(err)
	}
	if err := store.configureHooks("1", "onGenerate onSubscribe"); err != nil {
		t.Fatal(err)
	}
	ctx := withPluginHookMetadata(context.Background(), map[string]any{"name": "profile😀"})
	data, _, err := store.transformProfile(ctx, []byte("mode: rule\nproxies: [{name: original, type: direct}]\n"), false)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := yaml.Unmarshal(data, &config); err != nil || config["name"] != "profile😀" || config["note"] != "export default remains text" {
		t.Fatalf("config = %#v, %v", config, err)
	}
	data, _, err = store.transformProfile(ctx, data, true)
	if err != nil {
		t.Fatalf("subscription = %s, %v", data, err)
	}
	var subscription struct {
		Proxies []struct {
			Name string
			Type string
		} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &subscription); err != nil || len(subscription.Proxies) != 1 || subscription.Proxies[0].Name != "profile😀" || subscription.Proxies[0].Type != "direct" {
		t.Fatalf("subscription proxies = %#v, %v", subscription.Proxies, err)
	}
}

func TestPluginLifecycleAndStatusPersistence(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "status.js")
	source := `const onRun = () => 1; const onStartup = () => { Plugin.status = 2; };`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, file, "status"); err != nil {
		t.Fatal(err)
	}
	if err := store.configureHooks("1", "onStartup"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.run(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	store, err = openPluginLibrary()
	if err != nil || store.plugins[0].Status != 1 {
		t.Fatalf("run status = %#v, %v", store.plugins, err)
	}
	if err := store.invokeLifecycle(ctx, "onStartup"); err != nil {
		t.Fatal(err)
	}
	store, err = openPluginLibrary()
	if err != nil || store.plugins[0].Status != 2 {
		t.Fatalf("startup status = %#v, %v", store.plugins, err)
	}
	if err := disposePluginRuntimes(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPluginDownloadRejectsChecksumWithoutReplacingFile(t *testing.T) {
	dir := pluginTestData(t)
	base, err := stillwindDataDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(base, "download.txt")
	if err := os.WriteFile(output, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("wrong")) }))
	defer server.Close()
	file := filepath.Join(dir, "download.js")
	source := fmt.Sprintf(`await Plugins.Download(%q, "download.txt", {}, undefined, {Sha256: %q});`, server.URL, strings.Repeat("0", 64))
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := runJavaScript(context.Background(), file, "task", "", true, true); err == nil {
		t.Fatal("incorrect checksum accepted")
	}
	data, err := os.ReadFile(output)
	if err != nil || string(data) != "original" {
		t.Fatalf("output changed = %q, %v", data, err)
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPluginCompatEnvironmentKernelAndSystemCallbacks(t *testing.T) {
	dir := pluginTestData(t)
	var mu sync.Mutex
	var calls []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("controller auth missing")
		}
		switch r.URL.Path {
		case "/configs":
			if r.Method == http.MethodPatch {
				var value map[string]any
				if json.NewDecoder(r.Body).Decode(&value) != nil || value["mode"] != "global" {
					t.Error("controller config payload")
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			fmt.Fprint(w, `{"mode":"global","mixed-port":7890}`)
		case "/proxies":
			fmt.Fprint(w, `{"proxies":{"Auto":{"type":"Selector"}}}`)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer server.Close()
	profile := filepath.Join(dir, "profile.yaml")
	if err := os.WriteFile(profile, []byte("mode: rule\nmixed-port: 7890\nexternal-controller: "+strings.TrimPrefix(server.URL, "http://")+"\nsecret: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	previous := getPluginCompatCallbacks()
	defer setPluginCompatCallbacks(previous)
	setPluginCompatCallbacks(pluginCompatCallbacks{
		Environment: func() (map[string]any, error) { return map[string]any{"appVersion": "v-test"}, nil }, ControllerPath: func() string { return profile }, KernelState: func() (map[string]any, error) {
			return map[string]any{"config": map[string]any{"mixed-port": 7890}, "running": true, "corePid": 123}, nil
		},
		SetSystemProxy: func(ctx context.Context, enabled bool, server, kind, bypass string, services []string) error {
			mu.Lock()
			calls = append(calls, fmt.Sprint(enabled)+":"+server+":"+kind+":"+bypass+":"+strings.Join(services, ","))
			mu.Unlock()
			return nil
		},
		GetSystemProxy: func(context.Context) (string, error) { return "127.0.0.1:7890", nil }, SetSystemDNS: func(ctx context.Context, servers string, services []string) error {
			mu.Lock()
			calls = append(calls, "dns:"+servers)
			mu.Unlock()
			return nil
		}, Interfaces: func(context.Context) ([]string, error) { return []string{"ethernet"}, nil }, KernelAction: func(ctx context.Context, action string, arg any) (any, error) { return action, nil }, AppAction: func(ctx context.Context, action string, arg any) (any, error) { return action, nil },
	})
	file := filepath.Join(dir, "compat.js")
	source := `const env=await Plugins.GetEnv(); const kernel=Plugins.useKernelApiStore(); await kernel.updateConfig({mode:'global'}); await kernel.refreshProviderProxies(); await Plugins.SetSystemProxy(true,'127.0.0.1:7890','mixed','localhost',['ethernet']); await Plugins.SetSystemDNS('1.1.1.1'); return [env.appVersion,kernel.config.mode,kernel.running,kernel.getProxyEndpoint().port,Object.keys(kernel.proxies),await Plugins.GetInterfaces(),await kernel.startCore(),await Plugins.UpdateTray()];`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runJavaScript(context.Background(), file, "task", "", true, true)
	if err != nil || string(output) != `["v-test","global",true,7890,["Auto"],["ethernet"],"startCore","UpdateTray"]` {
		t.Fatalf("compat = %s,%v", output, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != "true:127.0.0.1:7890:mixed:localhost:ethernet" || calls[1] != "dns:1.1.1.1" {
		t.Fatalf("system callbacks=%#v", calls)
	}
}

func TestPluginCompatProfilesMutationsCreateCopies(t *testing.T) {
	dir := pluginTestData(t)
	original := filepath.Join(dir, "original.yaml")
	input := []byte("mode: rule\nproxies: [{name: original,type: direct}]\n")
	if err := os.WriteFile(original, input, 0600); err != nil {
		t.Fatal(err)
	}
	library := profileLibrary{Profiles: []savedProfile{{ID: "original", Name: "Original", Path: original, Source: original}}}
	if err := library.save(); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "profiles.js")
	source := `const profiles=Plugins.useProfilesStore(); const original=profiles.currentProfile; original.name='Renamed'; original.advancedConfig.mode='global'; await profiles.saveProfiles(); const created=profiles.getProfileTemplate('Added'); created.advancedConfig.mode='direct'; await profiles.addProfile(created); await profiles.selectProfile(created.id); const names=profiles.profiles.map(p=>p.name); await profiles.deleteProfile('original'); return names;`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runJavaScript(context.Background(), file, "task", "", true, true)
	if err != nil || string(output) != `["Renamed","Added"]` {
		t.Fatalf("profile store=%s,%v", output, err)
	}
	fresh, err := readLibrary()
	if err != nil || len(fresh.Profiles) != 1 || fresh.Profiles[0].Name != "Added" || fresh.Profiles[0].ID == "" {
		t.Fatalf("saved profiles=%#v,%v", fresh, err)
	}
	data, err := os.ReadFile(fresh.Profiles[0].Path)
	var config map[string]any
	if err != nil || yaml.Unmarshal(data, &config) != nil || config["mode"] != "direct" {
		t.Fatalf("added profile=%q,%v", data, err)
	}
	data, err = os.ReadFile(original)
	if err != nil || string(data) != string(input) {
		t.Fatal("original profile was overwritten")
	}
}

func TestPluginSourcePreviewEditingAndMenuCallback(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "edit.js")
	source := `const onRun=()=>1; const onTrayUpdate=(tray,menus)=>({tray,menus:[{label:'Custom',event:()=>42}]});`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, file, "edit"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	if err := store.configureHooks("1", "onTrayUpdate"); err != nil {
		t.Fatal(err)
	}
	if output, err := store.previewSource(ctx, "1", `export const onRun=()=>9;`, "onRun", []any{}); err != nil || !strings.HasSuffix(output, " · 9") {
		t.Fatalf("preview=%s,%v", output, err)
	}
	if output, err := store.run(ctx, "1"); err != nil || !strings.HasSuffix(output, " · 1") {
		t.Fatalf("preview changed installed plugin=%s,%v", output, err)
	}
	_, menus, err := store.transformTray(ctx, map[string]any{"title": "Stillwind"}, []map[string]any{})
	if err != nil || len(menus) != 1 {
		t.Fatalf("menu=%#v,%v", menus, err)
	}
	wire, _ := menus[0]["event"].(string)
	parts := strings.Split(wire, ":")
	if len(parts) != 3 || parts[0] != "plugin-callback" {
		t.Fatalf("menu callback wire=%q", wire)
	}
	if output, err := runPluginMenuCallback(ctx, parts[1], parts[2], []any{}); err != nil || !strings.HasSuffix(output, " · 42") {
		t.Fatalf("callback=%s,%v", output, err)
	}
	if err := store.editSource(ctx, "1", `import {base64Encode} from '@gui/utils'; export const onRun=()=>base64Encode('changed');`); err != nil {
		t.Fatal(err)
	}
	if output, err := store.run(ctx, "1"); err != nil || !strings.HasSuffix(output, ` · "Y2hhbmdlZA=="`) {
		t.Fatalf("edit=%s,%v", output, err)
	}
	if _, err := runPluginMenuCallback(ctx, parts[1], parts[2], []any{}); err == nil {
		t.Fatal("stale menu callback survived source replacement")
	}
	if err := store.editSource(ctx, "1", `export const onRun = ;`); err == nil {
		t.Fatal("invalid source edit accepted")
	}
}

func TestPluginDirectTrayCallbacksSurviveHooks(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "direct-tray.js")
	source := `let clicks=0; const onRun=async()=>{const tray={title:'Direct',tooltip:'Plugin tray'};const menus=[{label:'Click',event:()=>++clicks}];await Plugins.UpdateTray(tray);await Plugins.UpdateTrayMenus(menus);await Plugins.UpdateTrayAndMenus(tray,menus);};`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	previous := getPluginCompatCallbacks()
	defer setPluginCompatCallbacks(previous)
	var mu sync.Mutex
	captured := make(map[string][]any)
	setPluginCompatCallbacks(pluginCompatCallbacks{AppAction: func(ctx context.Context, action string, arg any) (any, error) {
		args, ok := arg.([]any)
		if !ok {
			return nil, fmt.Errorf("tray args shape %T", arg)
		}
		mu.Lock()
		captured[action] = args
		mu.Unlock()
		return nil, nil
	}})
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, file, "direct"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	if _, err := store.run(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	trayArgs, menuArgs, bothArgs := captured["UpdateTray"], captured["UpdateTrayMenus"], captured["UpdateTrayAndMenus"]
	mu.Unlock()
	if len(trayArgs) != 1 || len(menuArgs) != 1 || len(bothArgs) != 2 {
		t.Fatalf("tray args=%#v,%#v,%#v", trayArgs, menuArgs, bothArgs)
	}
	tray := trayArgs[0].(map[string]any)
	if tray["title"] != "Direct" || tray["tooltip"] != "Plugin tray" {
		t.Fatalf("tray=%#v", tray)
	}
	menus := menuArgs[0].([]any)
	event := menus[0].(map[string]any)["event"].(string)
	parts := strings.Split(event, ":")
	if len(parts) != 3 || parts[0] != "plugin-callback" {
		t.Fatalf("wire=%q", event)
	}
	for click := 1; click <= 2; click++ {
		output, err := runPluginMenuCallback(ctx, parts[1], parts[2], []any{})
		if err != nil || !strings.HasSuffix(output, fmt.Sprintf(" · %d", click)) {
			t.Fatalf("direct callback=%s,%v", output, err)
		}
	}
}

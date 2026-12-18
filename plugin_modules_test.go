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
	"sync/atomic"
	"testing"
	"time"
)

func TestPluginInstalledRelativeESMAndDynamicModuleIdentity(t *testing.T) {
	dir := pluginTestData(t)
	files := map[string]string{
		"utils.js":  `globalThis.moduleCount=(globalThis.moduleCount||0)+1; export let count=0; export const token={}; export const bump=()=>++count;`,
		"a.js":      `import {b} from './b.js'; export const a='a'; export const pair=()=>a+b;`,
		"b.js":      `import {a} from './a.js'; export const b='b'; export const first=()=>a;`,
		"data.json": `{"value":"中文😀"}`,
		"main.js": `import {token,bump,count} from './utils.js'; import {pair} from './a.js'; import {ref} from 'vue'; import {base64Encode} from '@gui/utils'; const state=ref(0);
export const onRun=async()=>{const [one,two]=await Promise.all([import('./utils.js'),import('./utils.js')]); const data=await import('./data.json'); return {same:one===two&&one.token===token,count:bump(),live:count,cycles:pair(),loads:globalThis.moduleCount,state:++state.value,text:data.default.value,encoded:base64Encode('中文'),url:import.meta.url};};`,
	}
	for name, source := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, filepath.Join(dir, "main.js"), "modules"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	for run := 1; run <= 3; run++ {
		output, err := store.invokePlugin(ctx, &store.plugins[0], "onRun", []any{}, false)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Same                       bool
			Count, Live, Loads, State  int
			Cycles, Text, Encoded, URL string
		}
		if json.Unmarshal(output, &result) != nil || !result.Same || result.Count != run || result.Live != run || result.Loads != 1 || result.State != run || result.Cycles != "ab" || result.Text != "中文😀" || result.Encoded == "" || !strings.HasSuffix(result.URL, "/main.js") {
			t.Fatalf("module run %d = %s", run, output)
		}
	}
}

func TestPluginHTTPSModulesCacheCancellationAndPolicy(t *testing.T) {
	dir := pluginTestData(t)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/entry.js":
			fmt.Fprint(w, `import {label} from './value.js'; export const onRun=()=>label;`)
		case "/value.js":
			fmt.Fprint(w, `export const label='HTTPS😀';`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	previous := pluginModuleHTTPClient
	pluginModuleHTTPClient = server.Client()
	defer func() { pluginModuleHTTPClient = previous }()
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	entry := filepath.Join(dir, "entry.js")
	source := `import {label} from './value.js'; export const onRun=()=>label;`
	if err := os.WriteFile(entry, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.install(ctx, entry, "https"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	if err := store.commitManifest(func(plugins []installedPlugin) ([]installedPlugin, error) {
		plugins[0].Source = server.URL + "/entry.js"
		plugins[0].ModuleBase = ""
		return plugins, nil
	}); err != nil {
		t.Fatal(err)
	}
	path, _ := store.scriptPath(store.plugins[0])
	forgetPluginRuntime(path)
	for run := 0; run < 3; run++ {
		output, err := store.run(ctx, "1")
		if err != nil || !strings.HasSuffix(output, ` · "HTTPS😀"`) {
			t.Fatalf("HTTPS module = %q,%v", output, err)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("HTTPS dependency cache requests=%d", requests.Load())
	}
	if _, err := canonicalPluginModule("http://example.com/a.js", ""); err == nil {
		t.Fatal("insecure HTTP module accepted")
	}
	if _, err := canonicalPluginModule("https://user:pass@example.com/a.js", ""); err == nil {
		t.Fatal("credential module URL accepted")
	}
	if _, err := canonicalPluginModule("unknown-package", pluginFileModuleURI(entry)); err == nil {
		t.Fatal("unregistered package module accepted")
	}
	blocked := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer blocked.Close()
	loader := newPluginModuleLoader(blocked.URL + "/entry.js")
	loader.client = blocked.Client()
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, _, err := loader.source(short, blocked.URL+"/wait.js"); err == nil {
		t.Fatal("module download ignored cancellation")
	}
}

func TestPluginDynamicTopLevelAwaitAndRegisteredModule(t *testing.T) {
	dir := pluginTestData(t)
	dependency := `await Promise.resolve(); export const value=11;`
	if err := os.WriteFile(filepath.Join(dir, "await.js"), []byte(dependency), 0600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "task.js")
	source := `Plugins.registerModule('fixture',{value:7}); const [module,builtin]=await Promise.all([import('./await.js'),import('fixture')]); return [module.value,builtin.value,import.meta.resolve('./await.js')];`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runJavaScript(context.Background(), file, "task", "", true, true)
	if err != nil {
		t.Fatal(err)
	}
	var result []any
	if json.Unmarshal(output, &result) != nil || len(result) != 3 || result[0] != float64(11) || result[1] != float64(7) || !strings.HasSuffix(result[2].(string), "/await.js") {
		t.Fatalf("dynamic modules = %s", output)
	}
}

func TestPluginModuleBudgetsAndLexerPreserveLiterals(t *testing.T) {
	dir := pluginTestData(t)
	loader := newPluginModuleLoader(pluginFileModuleURI(filepath.Join(dir, "main.js")))
	for index := 0; index < maxPluginModules; index++ {
		ready := make(chan struct{})
		close(ready)
		loader.sources[fmt.Sprintf("builtin:%d", index)] = &pluginModuleSource{ready: ready}
	}
	if _, _, err := loader.source(context.Background(), "builtin:overflow"); err == nil {
		t.Fatal("module count budget ignored")
	}
	file := filepath.Join(dir, "literal.js")
	source := `const text="import('bad') export default"; const pattern=/import\('bad'\)/; const template="😀"; export const onRun=()=>[text,pattern.test(text),template];`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runJavaScript(context.Background(), file, "onRun", "null", false, true)
	if err != nil || string(output) != `["import('bad') export default",true,"😀"]` {
		t.Fatalf("literal transform = %s,%v", output, err)
	}
}

func TestPluginImportModuleRegistryLifecycle(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "counter.js")
	if err := os.WriteFile(filepath.Join(dir, "dependency.js"), []byte(`globalThis.loaded=(globalThis.loaded||0)+1; export const count=globalThis.loaded;`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(`const onRun=async()=>{const module=await import('./dependency.js');return module.count;};`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, file, "counter"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	for run := 0; run < 2; run++ {
		if output, err := store.run(ctx, "1"); err != nil || !strings.HasSuffix(output, " · 1") {
			t.Fatalf("cache = %s,%v", output, err)
		}
	}
	if err := store.changeContext(ctx, "1", false); err != nil {
		t.Fatal(err)
	}
	if err := store.changeContext(ctx, "1", false); err != nil {
		t.Fatal(err)
	}
	if output, err := store.run(ctx, "1"); err != nil || !strings.HasSuffix(output, " · 1") {
		t.Fatalf("new module lifetime = %s,%v", output, err)
	}
}

func TestPluginConcurrentDynamicGraphsShareAwaitedDependency(t *testing.T) {
	dir := pluginTestData(t)
	files := map[string]string{
		"shared.js": `await Plugins.sleep(5); globalThis.sharedLoads=(globalThis.sharedLoads||0)+1; export const token={};`,
		"a.js":      `import {token} from './shared.js'; export const a=token; const nested=await import('./nested.js'); export const nestedValue=nested.value;`,
		"b.js":      `import {token} from './shared.js'; export const b=token;`,
		"nested.js": `export const value=17;`,
		"main.js":   `export const onRun=async()=>{const[a,b]=await Promise.all([import('./a.js'),import('./b.js')]);return[a.a===b.b,globalThis.sharedLoads,a.nestedValue];};`,
	}
	for name, source := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.install(ctx, filepath.Join(dir, "main.js"), "shared graphs"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(context.Background())
	for run := 0; run < 3; run++ {
		output, err := store.invokePlugin(ctx, &store.plugins[0], "onRun", []any{}, false)
		if err != nil || string(output) != `[true,1,17]` {
			t.Fatalf("shared dynamic graph=%s,%v", output, err)
		}
	}
}

func TestPluginModuleURLResolution(t *testing.T) {
	if origin, err := canonicalPluginModule("/shared.js", "https://example.com/pkg/main.js"); err != nil || origin != "https://example.com/shared.js" {
		t.Fatalf("HTTPS root module=%q,%v", origin, err)
	}
	if origin, err := canonicalPluginModule("//cdn.example.com/shared.js", "https://example.com/pkg/main.js"); err != nil || origin != "https://cdn.example.com/shared.js" {
		t.Fatalf("HTTPS network module=%q,%v", origin, err)
	}
	dir := t.TempDir()
	base := pluginFileModuleURI(filepath.Join(dir, "main.js"))
	origin, err := canonicalPluginModule("./with%20space.js?v=1", base)
	if err != nil {
		t.Fatal(err)
	}
	path, err := pluginFileModulePath(origin)
	if err != nil || path != filepath.Join(dir, "with space.js") || !strings.Contains(origin, "?v=1") {
		t.Fatalf("file module URL=%q,path=%q,%v", origin, path, err)
	}
}

func TestPluginRedirectedModuleUsesFinalSourceBase(t *testing.T) {
	pluginTestData(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start.js":
			http.Redirect(w, r, "/pkg/main.js", http.StatusFound)
		case "/pkg/main.js":
			fmt.Fprint(w, `import {value,url} from './redirect.js'; export const onRun=()=>[value,url,import.meta.url];`)
		case "/pkg/redirect.js":
			http.Redirect(w, r, "/other/actual.js", http.StatusFound)
		case "/other/actual.js":
			fmt.Fprint(w, `import {label} from './value.js'; export const value=label; export const url=import.meta.url;`)
		case "/other/value.js":
			fmt.Fprint(w, `export const label='redirected';`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	previousHTTP, previousProfile := pluginModuleHTTPClient, profileClient
	pluginModuleHTTPClient = server.Client()
	profileClient = server.Client()
	defer func() { pluginModuleHTTPClient, profileClient = previousHTTP, previousProfile }()
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, server.URL+"/start.js", "redirect"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	if store.plugins[0].ModuleBase != server.URL+"/pkg/main.js" {
		t.Fatalf("installed base=%q", store.plugins[0].ModuleBase)
	}
	output, err := store.invokePlugin(ctx, &store.plugins[0], "onRun", []any{}, false)
	if err != nil {
		t.Fatal(err)
	}
	var result []string
	if json.Unmarshal(output, &result) != nil || len(result) != 3 || result[0] != "redirected" || result[1] != server.URL+"/other/actual.js" || result[2] != server.URL+"/pkg/main.js" {
		t.Fatalf("redirect module=%s", output)
	}
}

package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dop251/goja"
)

func TestPluginExtendedUploadPreservesBinary(t *testing.T) {
	dir := pluginTestData(t)
	payload := []byte{0, 255, 1, 254, 2}
	input := filepath.Join(dir, "binary.bin")
	if err := os.WriteFile(input, payload, 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file, _, err := r.FormFile("payload")
		if err != nil {
			t.Errorf("multipart = %v", err)
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if err != nil || !bytes.Equal(data, payload) {
			t.Errorf("uploaded = %v, %v", data, err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"uploaded":true}`))
	}))
	defer server.Close()
	script := filepath.Join(dir, "upload.js")
	source := fmt.Sprintf(`let progress = 0; const result = await Plugins.Upload(%q, %q, {}, value => progress = value, {FileField:"payload"}); await Plugins.sleep(1); return [result.body.uploaded, progress];`, server.URL, input)
	if err := os.WriteFile(script, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runJavaScript(context.Background(), script, "task", "", true, true)
	if err != nil || string(output) != `[true,5]` {
		t.Fatalf("upload = %s, %v", output, err)
	}
}

func TestPluginExtendedServerSelfRequestAndCleanup(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "server.js")
	source := `const onRun = async () => {
		const server = await Plugins.StartServer("127.0.0.1:0", "local", async (request, response) => {
			await Plugins.sleep(2); response.end(200, {"Content-Type":"application/json"}, JSON.stringify({path:request.url}));
		});
		const result = await Plugins.HttpGet(server.url + "/self");
		return {url:server.url, path:result.body.path};
	};`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, file, "server"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	output, err := store.invokePlugin(ctx, &store.plugins[0], "onRun", []any{}, false)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ URL, Path string }
	if err := json.Unmarshal(output, &result); err != nil || result.Path != "/self" {
		t.Fatalf("self request = %s, %v", output, err)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	response, err := client.Get(result.URL + "/outside")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 || !strings.Contains(string(data), "/outside") {
		t.Fatalf("server response = %q, %v", data, err)
	}
	if err := store.changeContext(ctx, "1", false); err != nil {
		t.Fatal(err)
	}
	if response, err := client.Get(result.URL + "/closed"); err == nil {
		response.Body.Close()
		t.Fatal("server remained open after plugin disable")
	}
}

func TestPluginExtendedIdleTimer(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "timer.js")
	source := `const onRun = () => { setTimeout(async () => { await Plugins.sleep(1); await Plugins.WriteFile("timer.txt", "ready"); }, 5); };`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, file, "timer"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	if _, err := store.run(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	base, err := stillwindDataDir()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(filepath.Join(base, "timer.txt")); err == nil && string(data) == "ready" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("background timer did not execute")
}

func TestPluginExtendedInteractionCallbacks(t *testing.T) {
	dir := pluginTestData(t)
	var mu sync.Mutex
	var calls []string
	previous := currentPluginHostCallbacks()
	defer setPluginHostCallbacks(previous)
	setPluginHostCallbacks(pluginHostCallbacks{
		Notify: func(ctx context.Context, id, title, body string) error {
			mu.Lock()
			calls = append(calls, title+":"+body)
			mu.Unlock()
			return nil
		},
		Interact: func(ctx context.Context, request pluginUIRequest) (any, error) {
			if request.Kind != "form" || request.Title != "测试界面" || len(request.Fields) != 1 {
				return nil, fmt.Errorf("unexpected form %#v", request)
			}
			return map[string]any{"answer": "中文😀"}, nil
		},
	})
	file := filepath.Join(dir, "ui.js")
	source := `await Plugins.Notify("标题", "正文"); const form = await Plugins.ShowNativeUI({title:"测试界面",fields:[{key:"answer",type:"text"}]}); return form.answer;`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runJavaScript(context.Background(), file, "task", "", true, true)
	if err != nil || string(output) != `"中文😀"` {
		t.Fatalf("form = %s, %v", output, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 || calls[0] != "标题:正文" {
		t.Fatalf("notifications = %#v", calls)
	}
}

func TestPluginExtendedSocketRequests(t *testing.T) {
	dir := pluginTestData(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		defer connection.Close()
		data, err := io.ReadAll(connection)
		if err == nil {
			_, _ = connection.Write(append([]byte("tcp:"), data...))
		}
	}()
	packet, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer packet.Close()
	go func() {
		buffer := make([]byte, 65535)
		n, address, err := packet.ReadFrom(buffer)
		if err == nil {
			_, _ = packet.WriteTo(append([]byte("udp:"), buffer[:n]...), address)
		}
	}()
	file := filepath.Join(dir, "socket.js")
	source := fmt.Sprintf(`return [await Plugins.TcpRequest(%q, "中文", {Timeout:2}), await Plugins.UdpRequest(%q, "😀", {Timeout:2})];`, listener.Addr().String(), packet.LocalAddr().String())
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := runJavaScript(context.Background(), file, "task", "", true, true)
	if err != nil || string(output) != `["tcp:中文","udp:😀"]` {
		t.Fatalf("socket = %s, %v", output, err)
	}
}

func TestPluginExtendedArchiveAndTraversal(t *testing.T) {
	dir := pluginTestData(t)
	archive := filepath.Join(dir, "archive.zip")
	create := func(name string) {
		t.Helper()
		file, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		writer := zip.NewWriter(file)
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte("中文😀"))
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	output := filepath.Join(dir, "output")
	create("nested/file.txt")
	if err := extractPluginArchive(context.Background(), "zip", archive, output); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(output, "nested", "file.txt")); err != nil || string(data) != "中文😀" {
		t.Fatalf("extracted = %q, %v", data, err)
	}
	create("../escape.txt")
	if err := extractPluginArchive(context.Background(), "zip", archive, output); err == nil {
		t.Fatal("archive traversal accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("archive wrote outside output directory")
	}
	gzipPath := filepath.Join(dir, "file.gz")
	file, err := os.Create(gzipPath)
	if err != nil {
		t.Fatal(err)
	}
	compressor := gzip.NewWriter(file)
	_, _ = compressor.Write([]byte("gzip😀"))
	compressor.Close()
	file.Close()
	if err := extractPluginArchive(context.Background(), "gz", gzipPath, filepath.Join(dir, "gunzip.txt")); err != nil {
		t.Fatal(err)
	}
}

func TestPluginProcessHelper(t *testing.T) {
	if os.Getenv("STILLWIND_PROCESS_HELPER") != "1" {
		return
	}
	fmt.Print("child😀")
	if os.Getenv("STILLWIND_PROCESS_WAIT") == "1" {
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

func TestPluginExtendedExecAndBackgroundCleanup(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "process.js")
	source := fmt.Sprintf(`const onRun = async () => {
		const result = await Plugins.Exec(%q, ["-test.run=^TestPluginProcessHelper$"], {Env:{STILLWIND_PROCESS_HELPER:"1"},Timeout:10});
		if (result !== "child😀") throw Error("unexpected child output");
		return await Plugins.ExecBackground(%q, ["-test.run=^TestPluginProcessHelper$"], undefined, undefined, {Env:{STILLWIND_PROCESS_HELPER:"1",STILLWIND_PROCESS_WAIT:"1"},Timeout:10});
	};`, os.Args[0], os.Args[0])
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.install(ctx, file, "process"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(ctx)
	output, err := store.invokePlugin(ctx, &store.plugins[0], "onRun", []any{}, false)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	if json.Unmarshal(output, &pid) != nil || pid <= 0 {
		t.Fatalf("pid = %s", output)
	}
	path, _ := store.scriptPath(store.plugins[0])
	pluginRuntimes.Lock()
	host := pluginRuntimes.items[filepath.Clean(path)]
	pluginRuntimes.Unlock()
	host.resourcesMu.Lock()
	process := host.processes[pid]
	host.resourcesMu.Unlock()
	if process == nil {
		t.Fatal("background process not registered")
	}
	if err := store.changeContext(ctx, "1", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-process.done:
	case <-time.After(12 * time.Second):
		t.Fatal("background process survived plugin disable")
	}
}

func TestPluginRepeatedAsyncHookAndSelfHTTP(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "repeated.js")
	source := `let server; let runs = 0;
		const onInstall = async () => { server = await Plugins.StartServer("127.0.0.1:0", "repeated", async (request, response) => { await Plugins.sleep(1); response.end(200, {}, request.url); }); };
		const onRun = async () => { const response = await Plugins.HttpGet(server.url + "/run-" + (++runs)); return response.body; };`
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.install(ctx, file, "repeated"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(context.Background())
	for run := 1; run <= 80; run++ {
		// Let the persistent runtime return to its idle wait between Hooks.
		// A resolver/handler must remain available to the foreground await.
		time.Sleep(time.Millisecond)
		output, err := store.invokePlugin(ctx, &store.plugins[0], "onRun", []any{}, false)
		if err != nil || string(output) != fmt.Sprintf("%q", fmt.Sprintf("/run-%d", run)) {
			t.Fatalf("async Hook %d = %s, %v", run, output, err)
		}
	}
}

func TestPluginAsyncWorkHonorsParentCancellation(t *testing.T) {
	lifetime, closeLifetime := context.WithCancel(context.Background())
	defer closeLifetime()
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	host := &pluginRuntime{vm: goja.New(), ctx: parent, resourceCtx: lifetime, jobs: make(chan func(), 2), timerWake: make(chan struct{}, 1)}
	started, stopped := make(chan struct{}), make(chan struct{})
	host.asyncWork(func(ctx context.Context) (any, error) {
		close(started)
		<-ctx.Done()
		close(stopped)
		return nil, ctx.Err()
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("async work did not start")
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("async work ignored parent cancellation")
	}
}

func TestPluginOldHookFailurePreservesReplacementRuntime(t *testing.T) {
	dir := pluginTestData(t)
	file := filepath.Join(dir, "replace.js")
	if err := os.WriteFile(file, []byte(`const onRun = async () => { await Plugins.prompt("old"); };`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := openPluginLibrary()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.install(context.Background(), file, "replacement"); err != nil {
		t.Fatal(err)
	}
	defer disposePluginRuntimes(context.Background())
	previous := currentPluginHostCallbacks()
	defer setPluginHostCallbacks(previous)
	started := make(chan struct{})
	setPluginHostCallbacks(pluginHostCallbacks{Interact: func(ctx context.Context, request pluginUIRequest) (any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	oldContext, cancelOld := context.WithCancel(context.Background())
	defer cancelOld()
	oldPlugin := store.plugins[0]
	oldDone := make(chan error, 1)
	go func() { _, err := store.invokePlugin(oldContext, &oldPlugin, "onRun", []any{}, false); oldDone <- err }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("old Hook did not start")
	}
	installed, err := store.scriptPath(store.plugins[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, []byte(`let calls = 0; const onRun = () => ++calls;`), 0600); err != nil {
		t.Fatal(err)
	}
	newPlugin := store.plugins[0]
	if output, err := store.invokePlugin(context.Background(), &newPlugin, "onRun", []any{}, false); err != nil || string(output) != "1" {
		t.Fatalf("replacement Hook = %s, %v", output, err)
	}
	cancelOld()
	select {
	case err := <-oldDone:
		if err == nil {
			t.Fatal("old canceled Hook succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("old Hook did not stop")
	}
	if output, err := store.invokePlugin(context.Background(), &newPlugin, "onRun", []any{}, false); err != nil || string(output) != "2" {
		t.Fatalf("replacement runtime was discarded = %s, %v", output, err)
	}
}

package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

type pluginUIRequest struct {
	PluginID string           `json:"pluginID"`
	Kind     string           `json:"kind"`
	Title    string           `json:"title"`
	Body     string           `json:"body"`
	Initial  any              `json:"initial"`
	Options  map[string]any   `json:"options"`
	Fields   []map[string]any `json:"fields"`
}

type pluginHostCallbacks struct {
	Notify     func(context.Context, string, string, string) error
	Interact   func(context.Context, pluginUIRequest) (any, error)
	OpenURI    func(context.Context, string) error
	ShowWindow func(context.Context) error
}

var pluginCallbacks = struct {
	sync.RWMutex
	value pluginHostCallbacks
}{}

func setPluginHostCallbacks(callbacks pluginHostCallbacks) {
	pluginCallbacks.Lock()
	pluginCallbacks.value = callbacks
	pluginCallbacks.Unlock()
}

func currentPluginHostCallbacks() pluginHostCallbacks {
	pluginCallbacks.RLock()
	defer pluginCallbacks.RUnlock()
	return pluginCallbacks.value
}

func (host *pluginRuntime) asyncWork(work func(context.Context) (any, error)) goja.Value {
	parent := host.ctx
	if parent == nil {
		parent = host.resourceCtx
	}
	return host.asyncWorkWithContext(parent, work)
}

func (host *pluginRuntime) asyncWorkWithContext(parent context.Context, work func(context.Context) (any, error)) goja.Value {
	promise, resolve, reject := host.vm.NewPromise()
	if host.pending.Add(1) > 32 {
		host.pending.Add(-1)
		_ = reject(host.vm.NewGoError(errors.New("插件并发异步任务超过 32 个")))
		return host.vm.ToValue(promise)
	}
	lifetime := host.resourceCtx
	scope := host.eventScope
	if scope != nil && parent == scope.ctx {
		scope.retain()
	} else {
		scope = nil
	}
	ctx, cancel := context.WithCancel(parent)
	stopLifetime := context.AfterFunc(lifetime, cancel)
	jobs, vm := host.jobs, host.vm
	go func() {
		if scope != nil {
			defer scope.release()
		}
		defer cancel()
		defer stopLifetime()
		result, err := work(ctx)
		job := func() {
			host.pending.Add(-1)
			if err != nil {
				_ = reject(vm.NewGoError(err))
			} else {
				_ = resolve(result)
			}
		}
		select {
		case jobs <- job:
			host.wakeEvents()
		case <-lifetime.Done():
			host.pending.Add(-1)
		}
	}()
	return host.vm.ToValue(promise)
}

func (host *pluginRuntime) wakeEvents() {
	select {
	case host.timerWake <- struct{}{}:
	default:
	}
}

func (host *pluginRuntime) enqueueCallback(callback goja.Callable, args []any) {
	job := func() {
		values := make([]goja.Value, len(args))
		for index, value := range args {
			values[index] = host.vm.ToValue(value)
		}
		value, err := callback(goja.Undefined(), values...)
		if err == nil {
			_, err = host.await(value)
		}
		if err != nil {
			host.recordEventError("插件异步回调执行失败")
		}
	}
	select {
	case host.jobs <- job:
		host.wakeEvents()
	default:
		host.recordEventErrorThreadSafe("插件回调队列已满")
	}
}

func (host *pluginRuntime) recordEventError(text string) {
	if len(host.logs) == 100 {
		host.logs = host.logs[1:]
	}
	host.logs = append(host.logs, text)
}

func (host *pluginRuntime) recordEventErrorThreadSafe(text string) {
	// Drop a saturated callback queue without blocking a process/network writer.
	select {
	case host.jobs <- func() { host.recordEventError(text) }:
		host.wakeEvents()
	default:
	}
}

func (host *pluginRuntime) idleEvents(ctx context.Context, jobs <-chan func(), wake <-chan struct{}) {
	for {
		// A foreground Hook owns the VM while await also consumes jobs. Never
		// remove a job from the queue before owning the same mutex: its Promise
		// resolver or HTTP handler may be exactly what that Hook is waiting for.
		if !host.mu.TryLock() {
			timer := time.NewTimer(5 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-wake:
				timer.Stop()
			case <-timer.C:
			}
			continue
		}
		if ctx.Err() != nil {
			host.mu.Unlock()
			return
		}
		var id int64
		var next *pluginTimer
		var job func()
		select {
		case job = <-jobs:
		default:
		}
		for candidate, timer := range host.timers {
			if next == nil || timer.due.Before(next.due) {
				id, next = candidate, timer
			}
		}
		if job == nil && next != nil && !time.Now().Before(next.due) {
			delete(host.timers, id)
			if next.interval > 0 {
				next.due = time.Now().Add(next.interval)
				host.timers[id] = next
			}
			job = func() {
				value, err := next.callback(goja.Undefined(), next.args...)
				if err == nil {
					_, err = host.await(value)
				}
				if err != nil {
					host.recordEventError("插件后台计时器执行失败")
				}
			}
		}
		if job != nil {
			host.runEventLocked(ctx, job)
			host.mu.Unlock()
			continue
		}
		wait := time.Hour
		if next != nil {
			wait = time.Until(next.due)
			if wait < 0 {
				wait = 0
			}
		}
		host.mu.Unlock()
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (host *pluginRuntime) runEventLocked(parent context.Context, job func()) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	scope := &pluginEventScope{ctx: ctx, cancel: cancel}
	previousScope := host.eventScope
	host.eventScope = scope
	defer func() { host.eventScope = previousScope; scope.finish() }()
	previous := host.ctx
	host.ctx = ctx
	vm := host.vm
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()); close(done) })
	defer func() {
		if !stop() {
			<-done
		}
		vm.ClearInterrupt()
		host.ctx = previous
	}()
	job()
	if _, err := vm.RunString("void 0"); err != nil {
		host.recordEventError("插件后台事件执行失败")
	}
	host.persistEventStatus()
}

// Native work created by an idle JS turn outlives that synchronous turn, while
// its deadline and the runtime lifetime still cancel the work. The next
// Promise reaction receives its own event scope when the queued job runs.
type pluginEventScope struct {
	sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	references int
	finished   bool
}

func (scope *pluginEventScope) retain() { scope.Lock(); scope.references++; scope.Unlock() }
func (scope *pluginEventScope) release() {
	scope.Lock()
	scope.references--
	close := scope.finished && scope.references == 0
	scope.Unlock()
	if close {
		scope.cancel()
	}
}
func (scope *pluginEventScope) finish() {
	scope.Lock()
	scope.finished = true
	close := scope.references == 0
	scope.Unlock()
	if close {
		scope.cancel()
	}
}

func (host *pluginRuntime) persistEventStatus() {
	dirty := host.vm.Get("__stillwindStatusDirty")
	if dirty == nil || !dirty.ToBoolean() {
		return
	}
	defer host.vm.Set("__stillwindStatusDirty", false)
	id := host.pluginID()
	if id == "" {
		return
	}
	metadata := host.vm.Get("__stillwindMetadata").ToObject(host.vm)
	value := metadata.Get("status")
	if value == nil || goja.IsUndefined(value) {
		return
	}
	status := int(value.ToInteger())
	store, err := openPluginLibrary()
	if err != nil {
		host.recordEventError("插件状态保存失败")
		return
	}
	for _, plugin := range store.plugins {
		if plugin.File == id || plugin.CatalogID == id {
			if plugin.Status != status {
				if err := store.saveStatus(plugin.File, status); err != nil {
					host.recordEventError("插件状态保存失败")
				}
			}
			return
		}
	}
}

func (host *pluginRuntime) closeResources() {
	host.closed.Store(true)
	host.resourcesMu.Lock()
	cancel := host.resourceCancel
	processes := make([]*pluginManagedProcess, 0, len(host.processes))
	for _, process := range host.processes {
		processes = append(processes, process)
	}
	servers := make([]*pluginManagedServer, 0, len(host.servers))
	for _, server := range host.servers {
		servers = append(servers, server)
	}
	host.processes = nil
	host.servers = nil
	host.resourcesMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if host.mmdb != nil {
		host.mmdb.closeAll()
	}
	for _, process := range processes {
		process.stop()
	}
	for _, server := range servers {
		_ = server.server.Close()
	}
}

func (host *pluginRuntime) registerExtendedTools() error {
	ctx, cancel := context.WithCancel(context.Background())
	host.resourcesMu.Lock()
	if host.closed.Load() {
		host.resourcesMu.Unlock()
		cancel()
		return errors.New("插件运行时已关闭")
	}
	host.resourceCtx, host.resourceCancel = ctx, cancel
	host.processes = make(map[int]*pluginManagedProcess)
	host.servers = make(map[string]*pluginManagedServer)
	host.resourcesMu.Unlock()
	vm := host.vm
	native := map[string]any{
		"exec": func(path, rawArgs, rawOptions string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return host.execCommand(ctx, path, rawArgs, rawOptions) })
		},
		"execBackground": host.execBackground,
		"killProcess":    host.killProcess,
		"processInfo":    host.processInfo,
		"processMemory": func(pid int) (uint64, error) {
			host.resourcesMu.Lock()
			process := host.processes[pid]
			host.resourcesMu.Unlock()
			if process == nil {
				return 0, errors.New("PID 不属于此插件的后台命令")
			}
			return pluginProcessMemory(pid)
		},
		"tcpPing": func(address, raw string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return pluginSocket(ctx, "tcp", address, "", raw, true) })
		},
		"tcpRequest": func(address, payload, raw string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return pluginSocket(ctx, "tcp", address, payload, raw, false) })
		},
		"udpRequest": func(address, payload, raw string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return pluginSocket(ctx, "udp", address, payload, raw, false) })
		},
		"upload": func(raw, path string, progress goja.Value) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return host.upload(ctx, raw, path, progress) })
		},
		"extract": func(kind, path, output string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return nil, extractPluginArchive(ctx, kind, path, output) })
		},
		"notify": func(title, body string) goja.Value {
			id := host.pluginID()
			return host.asyncWork(func(ctx context.Context) (any, error) {
				callback := currentPluginHostCallbacks().Notify
				if callback == nil {
					return nil, errors.New("当前界面未接入插件通知")
				}
				return nil, callback(ctx, id, title, body)
			})
		},
		"interact": func(raw string) goja.Value {
			id := host.pluginID()
			var request pluginUIRequest
			parent := host.ctx
			if json.Unmarshal([]byte(raw), &request) == nil && strings.HasPrefix(request.Kind, "component") {
				parent = host.resourceCtx
			}
			return host.asyncWorkWithContext(parent, func(ctx context.Context) (any, error) {
				var request pluginUIRequest
				if len(raw) > maxScriptBytes || json.Unmarshal([]byte(raw), &request) != nil {
					return nil, errors.New("插件界面声明无效")
				}
				request.PluginID = id
				if request.Kind == "" || len(request.Fields) > 100 {
					return nil, errors.New("插件界面声明无效")
				}
				callback := currentPluginHostCallbacks().Interact
				if callback == nil {
					return nil, errors.New("当前界面未接入插件交互")
				}
				return callback(ctx, request)
			})
		},
		"openURI": func(uri string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				callback := currentPluginHostCallbacks().OpenURI
				if callback == nil {
					return nil, errors.New("当前界面未接入打开链接")
				}
				return nil, callback(ctx, uri)
			})
		},
		"showWindow": func() goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) {
				callback := currentPluginHostCallbacks().ShowWindow
				if callback == nil {
					return nil, errors.New("当前界面未接入显示窗口")
				}
				return nil, callback(ctx)
			})
		},
		"startServer": host.startServer,
		"stopServer":  host.stopServer,
		"listServers": host.listServers,
	}
	if err := vm.Set("__stillwindExtended", native); err != nil {
		cancel()
		return err
	}
	if _, err := vm.RunString(pluginExtendedBootstrap); err != nil {
		cancel()
		return err
	}
	go host.idleEvents(ctx, host.jobs, host.timerWake)
	return nil
}

func (host *pluginRuntime) pluginID() string {
	metadata := host.vm.Get("__stillwindMetadata")
	if metadata == nil || goja.IsUndefined(metadata) {
		return ""
	}
	value := metadata.ToObject(host.vm).Get("id")
	if value == nil || goja.IsUndefined(value) {
		return ""
	}
	return value.String()
}

type pluginManagedServer struct {
	server  *http.Server
	address string
	slots   chan struct{}
}

type pluginServerReply struct {
	status  int
	headers map[string]string
	body    []byte
	err     error
}

func (host *pluginRuntime) startServer(address, id string, handler goja.Value, raw string) (map[string]any, error) {
	callback, ok := goja.AssertFunction(handler)
	if !ok {
		return nil, errors.New("HTTP 服务需要函数 handler")
	}
	if id == "" || len(id) > 128 {
		return nil, errors.New("HTTP 服务 ID 无效")
	}
	var options struct {
		Cert, Key               string
		StaticPath, StaticRoute string
		UploadPath, UploadRoute string
		MaxUploadSize           int64
	}
	if json.Unmarshal([]byte(raw), &options) != nil {
		return nil, errors.New("HTTP 服务选项无效")
	}
	if options.StaticPath != "" || options.UploadPath != "" {
		return nil, errors.New("HTTP 服务静态文件/上传请通过 handler 与文件 API 处理")
	}
	if address == "" {
		address = "127.0.0.1:0"
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		return nil, errors.New("HTTP 服务需要 host:port 地址")
	}
	host.resourcesMu.Lock()
	if host.resourceCtx.Err() != nil {
		host.resourcesMu.Unlock()
		return nil, errors.New("插件正在关闭")
	}
	if len(host.servers) >= 4 || host.servers[id] != nil {
		host.resourcesMu.Unlock()
		return nil, errors.New("HTTP 服务已存在或超过 4 个")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		host.resourcesMu.Unlock()
		return nil, errors.New("HTTP 服务监听失败")
	}
	managed := &pluginManagedServer{address: listener.Addr().String(), slots: make(chan struct{}, 8)}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 1 << 20}
	managed.server = server
	lifetime := host.resourceCtx
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case managed.slots <- struct{}{}:
		default:
			http.Error(w, "插件 HTTP 请求过多", http.StatusServiceUnavailable)
			return
		}
		worker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { <-managed.slots }()
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			stop := context.AfterFunc(lifetime, cancel)
			defer stop()
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxProfileBytes))
			if err != nil {
				http.Error(w, "请求体过大或读取失败", http.StatusRequestEntityTooLarge)
				return
			}
			headers := make(map[string]string)
			for key, values := range r.Header {
				headers[key] = strings.Join(values, ", ")
			}
			request := map[string]any{"id": id, "method": r.Method, "url": r.URL.String(), "headers": headers, "body": strings.ToValidUTF8(string(data), "�")}
			done := make(chan pluginServerReply, 1)
			job := func() { done <- host.handleServerLocked(ctx, callback, request) }
			select {
			case host.jobs <- job:
				host.wakeEvents()
			case <-ctx.Done():
				http.Error(w, "插件 HTTP 请求已超时", http.StatusGatewayTimeout)
				return
			}
			var reply pluginServerReply
			select {
			case reply = <-done:
			case <-ctx.Done():
				http.Error(w, "插件 HTTP 请求已超时", http.StatusGatewayTimeout)
				return
			}
			if reply.err != nil {
				http.Error(w, "插件 HTTP handler 执行失败", http.StatusInternalServerError)
				return
			}
			for key, value := range reply.headers {
				w.Header().Set(key, value)
			}
			w.WriteHeader(reply.status)
			_, _ = w.Write(reply.body)
		})
		http.TimeoutHandler(worker, 20*time.Second, "插件 HTTP handler 已超时").ServeHTTP(w, r)
	})
	if options.Cert != "" || options.Key != "" {
		base, baseErr := stillwindDataDir()
		if baseErr != nil {
			listener.Close()
			host.resourcesMu.Unlock()
			return nil, baseErr
		}
		cert, certErr := pluginFilePath(base, options.Cert)
		key, keyErr := pluginFilePath(base, options.Key)
		if certErr != nil || keyErr != nil {
			listener.Close()
			host.resourcesMu.Unlock()
			return nil, errors.New("HTTP TLS 文件路径无效")
		}
		go func() {
			if err := server.ServeTLS(listener, cert, key); err != nil && !errors.Is(err, http.ErrServerClosed) {
				host.recordEventErrorThreadSafe("插件 HTTPS 服务停止")
			}
		}()
	} else {
		go func() {
			if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				host.recordEventErrorThreadSafe("插件 HTTP 服务停止")
			}
		}()
	}
	host.servers[id] = managed
	host.resourcesMu.Unlock()
	name, port, _ := net.SplitHostPort(managed.address)
	if name == "" || name == "::" || name == "0.0.0.0" {
		name = "127.0.0.1"
	}
	scheme := "http"
	if options.Cert != "" {
		scheme = "https"
	}
	return map[string]any{"id": id, "address": managed.address, "url": scheme + "://" + net.JoinHostPort(name, port)}, nil
}

func (host *pluginRuntime) handleServerLocked(parent context.Context, callback goja.Callable, request map[string]any) pluginServerReply {
	if parent.Err() != nil || host.resourceCtx.Err() != nil {
		return pluginServerReply{err: context.Canceled}
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	previous := host.ctx
	host.ctx = ctx
	vm := host.vm
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()); close(done) })
	defer func() {
		if !stop() {
			<-done
		}
		vm.ClearInterrupt()
		host.ctx = previous
	}()
	reply := pluginServerReply{}
	response := vm.NewObject()
	_ = response.Set("end", func(call goja.FunctionCall) goja.Value {
		if reply.status != 0 {
			panic(vm.NewTypeError("HTTP 响应已结束"))
		}
		status := int(call.Argument(0).ToInteger())
		if status < 100 || status > 599 {
			panic(vm.NewTypeError("HTTP 状态码无效"))
		}
		headers := make(map[string]string)
		if !goja.IsUndefined(call.Argument(1)) && !goja.IsNull(call.Argument(1)) {
			if err := vm.ExportTo(call.Argument(1), &headers); err != nil {
				panic(vm.NewTypeError("HTTP 响应头无效"))
			}
		}
		for key, value := range headers {
			if strings.ContainsAny(key+value, "\r\n") {
				panic(vm.NewTypeError("HTTP 响应头无效"))
			}
		}
		body := []byte(call.Argument(2).String())
		var options struct{ Mode string }
		if !goja.IsUndefined(call.Argument(3)) {
			_ = vm.ExportTo(call.Argument(3), &options)
		}
		if options.Mode == "Binary" {
			data, err := base64.StdEncoding.DecodeString(string(body))
			if err != nil {
				panic(vm.NewTypeError("HTTP 二进制响应无效"))
			}
			body = data
		}
		if len(body) > maxProfileBytes {
			panic(vm.NewTypeError("HTTP 响应超过 8 MiB"))
		}
		reply.status, reply.headers, reply.body = status, headers, body
		return goja.Undefined()
	})
	value, err := callback(goja.Undefined(), vm.ToValue(request), response)
	if err == nil {
		_, err = host.await(value)
	}
	if err != nil {
		reply.err = err
	} else if reply.status == 0 {
		reply.err = errors.New("HTTP handler 未结束响应")
	}
	return reply
}

func (host *pluginRuntime) stopServer(id string) error {
	host.resourcesMu.Lock()
	server := host.servers[id]
	delete(host.servers, id)
	host.resourcesMu.Unlock()
	if server == nil {
		return errors.New("插件 HTTP 服务不存在")
	}
	return server.server.Close()
}

func (host *pluginRuntime) listServers() []string {
	host.resourcesMu.Lock()
	defer host.resourcesMu.Unlock()
	ids := make([]string, 0, len(host.servers))
	for id := range host.servers {
		ids = append(ids, id)
	}
	return ids
}

func pluginSocket(parent context.Context, network, address, payload, raw string, ping bool) (any, error) {
	var options struct {
		Mode    string
		Timeout int
	}
	if json.Unmarshal([]byte(raw), &options) != nil {
		return nil, errors.New("网络选项无效")
	}
	if options.Timeout < 0 || options.Timeout > 60 {
		return nil, errors.New("网络超时需要 0–60 秒")
	}
	timeout := 15 * time.Second
	if options.Timeout > 0 {
		timeout = time.Duration(options.Timeout) * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	start := time.Now()
	connection, err := (&net.Dialer{}).DialContext(ctx, network, address)
	if err != nil {
		return nil, errors.New("网络连接失败")
	}
	defer connection.Close()
	if ping {
		return time.Since(start).Milliseconds(), nil
	}
	deadline, _ := ctx.Deadline()
	_ = connection.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { connection.Close() })
	defer stop()
	data := []byte(payload)
	if options.Mode == "Binary" {
		data, err = base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return nil, errors.New("网络二进制 payload 无效")
		}
	}
	if len(data) > maxProfileBytes {
		return nil, errors.New("网络 payload 超过 8 MiB")
	}
	if _, err := connection.Write(data); err != nil {
		return nil, errors.New("网络发送失败")
	}
	if network == "tcp" {
		if tcp, ok := connection.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}
	buffer := make([]byte, 64<<10)
	var output bytes.Buffer
	for {
		n, readErr := connection.Read(buffer)
		if n > 0 {
			if output.Len()+n > maxProfileBytes {
				return nil, errors.New("网络响应超过 8 MiB")
			}
			output.Write(buffer[:n])
		}
		if network == "udp" && n > 0 {
			break
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if netErr, ok := readErr.(net.Error); ok && netErr.Timeout() && output.Len() > 0 {
				break
			}
			return nil, errors.New("网络接收失败")
		}
	}
	if options.Mode == "Binary" {
		return base64.StdEncoding.EncodeToString(output.Bytes()), nil
	}
	return strings.ToValidUTF8(output.String(), "�"), nil
}

func (host *pluginRuntime) upload(ctx context.Context, raw, path string, progress goja.Value) (map[string]any, error) {
	base, err := stillwindDataDir()
	if err != nil {
		return nil, err
	}
	path, err = pluginFilePath(base, path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return nil, errors.New("上传文件无效或超过 64 MiB")
	}
	var options struct {
		pluginRequest
		Options struct {
			Proxy     string
			Insecure  bool
			Redirect  *bool
			Timeout   int
			FileField string
		} `json:"options"`
	}
	if json.Unmarshal([]byte(raw), &options) != nil {
		return nil, errors.New("上传选项无效")
	}
	field := options.Options.FileField
	if field == "" {
		field = "file"
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile(field, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(part, io.LimitReader(file, (64<<20)+1)); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	var request pluginRequest
	if json.Unmarshal([]byte(raw), &request) != nil {
		return nil, errors.New("上传选项无效")
	}
	if request.Headers == nil {
		request.Headers = make(map[string]string)
	}
	for key := range request.Headers {
		if strings.EqualFold(key, "Content-Type") {
			delete(request.Headers, key)
		}
	}
	request.Headers["Content-Type"] = writer.FormDataContentType()
	if request.Method == "" {
		request.Method = http.MethodPost
	}
	response, err := host.responseWithOptions(ctx, request, bytes.NewReader(body.Bytes()))
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxProfileBytes+1))
	if err != nil || len(data) > maxProfileBytes {
		return nil, errors.New("上传响应无效或超过 8 MiB")
	}
	result := pluginHTTPResult(response, strings.ToValidUTF8(string(data), "�"))
	if err == nil {
		if callback, ok := goja.AssertFunction(progress); ok {
			host.enqueueCallback(callback, []any{info.Size(), info.Size()})
		}
	}
	return result, err
}

type pluginExecOptions struct {
	PidFile                string
	LogFile                string
	Env                    map[string]any
	LowerEnv               map[string]any `json:"env"`
	StopOutputKeyword      string
	LowerStopOutputKeyword string `json:"stopOutputKeyword"`
	WorkingDirectory       string
	Timeout                int
}

type pluginManagedProcess struct {
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	done    chan struct{}
	output  *pluginProcessOutput
	pidFile string
	logFile *os.File
}

func (process *pluginManagedProcess) stop() {
	process.cancel()
	if process.cmd.Process != nil {
		_ = stopPluginProcess(process.cmd.Process)
	}
}

type pluginProcessOutput struct {
	sync.Mutex
	buffer      bytes.Buffer
	limit       int
	callback    goja.Callable
	host        *pluginRuntime
	stopKeyword string
	stopEvents  bool
	log         *os.File
	cancel      context.CancelFunc
}

func (output *pluginProcessOutput) Write(data []byte) (int, error) {
	output.Lock()
	defer output.Unlock()
	if output.buffer.Len()+len(data) > output.limit {
		output.cancel()
		return 0, errors.New("命令输出超过 1 MiB")
	}
	output.buffer.Write(data)
	if output.log != nil {
		if _, err := output.log.Write(data); err != nil {
			return 0, err
		}
	}
	if output.callback != nil && !output.stopEvents {
		output.host.enqueueCallback(output.callback, []any{strings.ToValidUTF8(string(data), "�")})
		if output.stopKeyword != "" && strings.Contains(output.buffer.String(), output.stopKeyword) {
			output.stopEvents = true
		}
	}
	return len(data), nil
}

func (output *pluginProcessOutput) text() string {
	output.Lock()
	defer output.Unlock()
	return strings.ToValidUTF8(output.buffer.String(), "�")
}

func parsePluginCommand(path, rawArgs, rawOptions string) (string, []string, pluginExecOptions, error) {
	var args []string
	var options pluginExecOptions
	if path == "" || len(path) > 32768 || len(rawArgs) > maxScriptBytes || len(rawOptions) > maxScriptBytes || json.Unmarshal([]byte(rawArgs), &args) != nil || json.Unmarshal([]byte(rawOptions), &options) != nil {
		return "", nil, options, errors.New("命令参数无效")
	}
	if len(args) > 1000 {
		return "", nil, options, errors.New("命令参数超过 1000 个")
	}
	if len(options.Env) == 0 {
		options.Env = options.LowerEnv
	}
	if options.StopOutputKeyword == "" {
		options.StopOutputKeyword = options.LowerStopOutputKeyword
	}
	if options.Timeout < 0 || options.Timeout > 3600 {
		return "", nil, options, errors.New("命令超时需要 0–3600 秒")
	}
	base, err := stillwindDataDir()
	if err != nil {
		return "", nil, options, err
	}
	if strings.ContainsAny(path, "/\\") && !filepath.IsAbs(path) {
		path, err = pluginFilePath(base, path)
		if err != nil {
			return "", nil, options, err
		}
	}
	if options.WorkingDirectory != "" {
		options.WorkingDirectory, err = pluginFilePath(base, options.WorkingDirectory)
		if err != nil {
			return "", nil, options, err
		}
	}
	return path, args, options, nil
}

func makePluginCommand(ctx context.Context, path string, args []string, options pluginExecOptions) (*exec.Cmd, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = options.WorkingDirectory
	cmd.Env = os.Environ()
	for key, value := range options.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") {
			return nil, errors.New("命令环境变量名无效")
		}
		cmd.Env = append(cmd.Env, key+"="+fmt.Sprint(value))
	}
	hidePluginProcess(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return stopPluginProcess(cmd.Process)
	}
	cmd.WaitDelay = 2 * time.Second
	return cmd, nil
}

func (host *pluginRuntime) execCommand(parent context.Context, path, rawArgs, rawOptions string) (string, error) {
	path, args, options, err := parsePluginCommand(path, rawArgs, rawOptions)
	if err != nil {
		return "", err
	}
	timeout := 30 * time.Second
	if options.Timeout > 0 {
		timeout = time.Duration(options.Timeout) * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd, err := makePluginCommand(ctx, path, args, options)
	if err != nil {
		return "", err
	}
	output := &pluginProcessOutput{limit: 1 << 20, cancel: cancel}
	base, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	if options.LogFile != "" {
		logPath, err := pluginFilePath(base, options.LogFile)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
			return "", err
		}
		log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return "", err
		}
		defer log.Close()
		output.log = log
	}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		return "", errors.New("命令启动失败")
	}
	if options.PidFile != "" {
		pidPath, err := pluginFilePath(base, options.PidFile)
		if err != nil {
			_ = stopPluginProcess(cmd.Process)
			cmd.Wait()
			return "", err
		}
		pid := strconv.Itoa(cmd.Process.Pid)
		if err := writePluginFile(pidPath, []byte(pid)); err != nil {
			_ = stopPluginProcess(cmd.Process)
			cmd.Wait()
			return "", err
		}
		defer func() {
			if data, err := os.ReadFile(pidPath); err == nil && string(data) == pid {
				_ = os.Remove(pidPath)
			}
		}()
	}
	stop := context.AfterFunc(ctx, func() { _ = stopPluginProcess(cmd.Process) })
	defer stop()
	if err := cmd.Wait(); err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("命令执行失败（退出码 %d）", cmd.ProcessState.ExitCode())
	}
	return output.text(), nil
}

func (host *pluginRuntime) execBackground(path, rawArgs string, onOut, onEnd goja.Value, rawOptions string) (int, error) {
	path, args, options, err := parsePluginCommand(path, rawArgs, rawOptions)
	if err != nil {
		return 0, err
	}
	host.resourcesMu.Lock()
	defer host.resourcesMu.Unlock()
	if host.resourceCtx.Err() != nil || len(host.processes) >= 8 {
		return 0, errors.New("插件正在关闭或后台命令超过 8 个")
	}
	timeout := 10 * time.Minute
	if options.Timeout > 0 {
		timeout = time.Duration(options.Timeout) * time.Second
	}
	ctx, cancel := context.WithTimeout(host.resourceCtx, timeout)
	cmd, err := makePluginCommand(ctx, path, args, options)
	if err != nil {
		cancel()
		return 0, err
	}
	output := &pluginProcessOutput{limit: 1 << 20, cancel: cancel, host: host, stopKeyword: options.StopOutputKeyword}
	if callback, ok := goja.AssertFunction(onOut); ok {
		output.callback = callback
	}
	process := &pluginManagedProcess{cmd: cmd, cancel: cancel, done: make(chan struct{}), output: output}
	base, err := stillwindDataDir()
	if err != nil {
		cancel()
		return 0, err
	}
	if options.LogFile != "" {
		path, err := pluginFilePath(base, options.LogFile)
		if err != nil {
			cancel()
			return 0, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			cancel()
			return 0, err
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			cancel()
			return 0, err
		}
		process.logFile, output.log = file, file
	}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		cancel()
		if process.logFile != nil {
			process.logFile.Close()
		}
		return 0, errors.New("后台命令启动失败")
	}
	pid := cmd.Process.Pid
	if options.PidFile != "" {
		path, err := pluginFilePath(base, options.PidFile)
		if err != nil {
			process.stop()
			cmd.Wait()
			if process.logFile != nil {
				process.logFile.Close()
			}
			return 0, err
		}
		if err := writePluginFile(path, []byte(strconv.Itoa(pid))); err != nil {
			process.stop()
			cmd.Wait()
			if process.logFile != nil {
				process.logFile.Close()
			}
			return 0, err
		}
		process.pidFile = path
	}
	host.processes[pid] = process
	endCallback, hasEnd := goja.AssertFunction(onEnd)
	go func() {
		stop := context.AfterFunc(ctx, func() { _ = stopPluginProcess(cmd.Process) })
		_ = cmd.Wait()
		stop()
		cancel()
		if process.logFile != nil {
			_ = process.logFile.Close()
		}
		if process.pidFile != "" {
			if data, err := os.ReadFile(process.pidFile); err == nil && string(data) == strconv.Itoa(pid) {
				_ = os.Remove(process.pidFile)
			}
		}
		host.resourcesMu.Lock()
		if host.processes[pid] == process {
			delete(host.processes, pid)
		}
		host.resourcesMu.Unlock()
		close(process.done)
		if hasEnd {
			host.enqueueCallback(endCallback, []any{output.text()})
		}
	}()
	return pid, nil
}

func (host *pluginRuntime) killProcess(pid int) error {
	host.resourcesMu.Lock()
	process := host.processes[pid]
	host.resourcesMu.Unlock()
	if process == nil {
		return errors.New("PID 不属于此插件的后台命令")
	}
	process.stop()
	return nil
}

func (host *pluginRuntime) processInfo(pid int) (map[string]any, error) {
	host.resourcesMu.Lock()
	process := host.processes[pid]
	host.resourcesMu.Unlock()
	if process == nil {
		return nil, errors.New("PID 不属于此插件的后台命令")
	}
	return map[string]any{"pid": pid, "path": process.cmd.Path, "running": true}, nil
}

func extractPluginArchive(ctx context.Context, kind, path, output string) error {
	base, err := stillwindDataDir()
	if err != nil {
		return err
	}
	path, err = pluginFilePath(base, path)
	if err != nil {
		return err
	}
	output, err = pluginFilePath(base, output)
	if err != nil {
		return err
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<20 {
		return errors.New("压缩文件无效或超过 64 MiB")
	}
	if kind == "gz" {
		reader, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		defer reader.Close()
		data, err := io.ReadAll(io.LimitReader(reader, (64<<20)+1))
		if err != nil {
			return err
		}
		if len(data) > 64<<20 {
			return errors.New("解压内容超过 64 MiB")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return writePluginFile(output, data)
	}
	if kind != "zip" && kind != "tar.gz" {
		return errors.New("压缩格式无效")
	}
	if err := os.MkdirAll(output, 0700); err != nil {
		return err
	}
	var total int64
	var count int
	write := func(name string, size int64, directory bool, reader io.Reader) error {
		count++
		if count > 10000 || size < 0 || total+size > 64<<20 {
			return errors.New("解压条目过多或内容超过 64 MiB")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		target, err := pluginArchiveTarget(output, name)
		if err != nil {
			return err
		}
		if directory {
			return os.MkdirAll(target, 0700)
		}
		data, err := io.ReadAll(io.LimitReader(reader, (64<<20)-total+1))
		if err != nil {
			return err
		}
		total += int64(len(data))
		if total > 64<<20 {
			return errors.New("解压内容超过 64 MiB")
		}
		return writePluginFile(target, data)
	}
	if kind == "zip" {
		reader, err := zip.NewReader(file, info.Size())
		if err != nil {
			return err
		}
		for _, entry := range reader.File {
			if entry.Mode()&os.ModeSymlink != 0 || (!entry.FileInfo().IsDir() && !entry.Mode().IsRegular()) {
				return errors.New("压缩包不允许链接或特殊文件")
			}
			if entry.UncompressedSize64 > 64<<20 {
				return errors.New("解压内容超过 64 MiB")
			}
			input, err := entry.Open()
			if err != nil {
				return err
			}
			err = write(entry.Name, int64(entry.UncompressedSize64), entry.FileInfo().IsDir(), input)
			input.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	reader, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer reader.Close()
	archive := tar.NewReader(reader)
	for {
		entry, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Typeflag != tar.TypeReg && entry.Typeflag != tar.TypeDir {
			return errors.New("压缩包不允许链接或特殊文件")
		}
		if err := write(entry.Name, entry.Size, entry.Typeflag == tar.TypeDir, archive); err != nil {
			return err
		}
	}
}

func pluginArchiveTarget(root, name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.FromSlash(name)
	if !filepath.IsLocal(name) {
		return "", errors.New("压缩包路径超出解压目录")
	}
	target := filepath.Join(root, name)
	relative, err := filepath.Rel(root, target)
	if err != nil || !filepath.IsLocal(relative) {
		return "", errors.New("压缩包路径超出解压目录")
	}
	for current := target; ; current = filepath.Dir(current) {
		if info, err := os.Lstat(current); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("解压路径不允许符号链接")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if current == root {
			break
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", errors.New("解压路径超出目录")
		}
	}
	return target, nil
}

const pluginExtendedBootstrap = `
((native) => {
	Plugins.Exec = async (path, args = [], options = {}) => native.exec(path, JSON.stringify(args), JSON.stringify(options));
	Plugins.ExecBackground = async (path, args = [], onOut, onEnd, options = {}) => native.execBackground(path, JSON.stringify(args), onOut, onEnd, JSON.stringify(options));
	Plugins.KillProcess = async pid => native.killProcess(Number(pid));
	Plugins.ProcessInfo = async pid => native.processInfo(Number(pid));
	Plugins.ProcessMemory = async pid => native.processMemory(Number(pid));
	Plugins.TcpPing = async (address, options = {}) => native.tcpPing(address, JSON.stringify(options));
	Plugins.TcpRequest = async (address, payload, options = {}) => native.tcpRequest(address, String(payload), JSON.stringify(options));
	Plugins.UdpRequest = async (address, payload, options = {}) => native.udpRequest(address, String(payload), JSON.stringify(options));
	Plugins.Upload = async (url, path, headers = {}, progress, options = {}) => {
		const result = await native.upload(JSON.stringify({url, method: options.Method || "POST", headers, options}), path, progress);
		const type = Object.keys(result.headers).find(key => key.toLowerCase() === "content-type");
		if (type && String(result.headers[type]).includes("application/json")) { try { result.body = JSON.parse(result.body); } catch (_) {} }
		return result;
	};
	for (const [name, kind] of Object.entries({UnzipZIPFile:"zip", UnzipGZFile:"gz", UnzipTarGZFile:"tar.gz"})) Plugins[name] = async (path, output) => native.extract(kind, path, output);
	Plugins.Notify = async (title, body) => native.notify(String(title), String(body));
	Plugins.OpenURI = async uri => native.openURI(String(uri));
	Plugins.OpenDir = Plugins.OpenURI;
	Plugins.ShowMainWindow = async () => native.showWindow();
	const interact = request => native.interact(JSON.stringify(request));
	Plugins.prompt = async (title, initial = "", options = {}) => interact({kind:"prompt", title, initial, options});
	Plugins.confirm = async (title, body, options = {}) => interact({kind:"confirm", title, body, options});
	Plugins.alert = async (title, body, options = {}) => interact({kind:"alert", title, body, options});
	Plugins.ShowNativeUI = async specification => interact({...specification, kind:"form"});
	Plugins.__ShowComponent = async component => interact({kind:"component",title:component.title||"",options:{component}});
	Plugins.__UpdateComponent = async component => interact({kind:"component-update",title:component.title||"",options:{component}});
	Plugins.__CloseComponent = async id => interact({kind:"component-close",options:{id}});
	Plugins.picker = {single: async (title, options, initial = []) => interact({kind:"single",title,initial,options:{items:options}}), multi: async (title, options, initial = []) => interact({kind:"multi",title,initial,options:{items:options}})};
	Plugins.message = Object.fromEntries(["info","warn","error","success"].map(kind => [kind, (body) => { native.notify(kind, String(body)); return {update: value => native.notify(kind, String(value)), destroy: () => {}}; }]));
	Plugins.StartServer = async (address, id, handler, options = {}) => { const result = native.startServer(address, id, handler, JSON.stringify(options)); return {...result, close: async () => native.stopServer(id)}; };
	Plugins.StopServer = async id => native.stopServer(id);
	Plugins.ListServer = async () => native.listServers();
})(__stillwindExtended);
delete globalThis.__stillwindExtended;
`

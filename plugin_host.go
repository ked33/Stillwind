package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
)

type pluginInvocationKey struct{}
type pluginHookMetadataKey struct{}

type pluginInvocation struct {
	plugin       *installedPlugin
	args         []any
	allowMissing bool
}

func withPluginHookMetadata(ctx context.Context, metadata any) context.Context {
	return context.WithValue(ctx, pluginHookMetadataKey{}, metadata)
}

var pluginIdentifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

func normalizePluginSource(source string) (string, error) {
	source = strings.TrimPrefix(source, "\ufeff")
	var output strings.Builder
	for offset := 0; offset < len(source); {
		start := offset
		if source[offset] == '\'' || source[offset] == '"' || source[offset] == '`' {
			quote := source[offset]
			offset++
			for offset < len(source) {
				if source[offset] == '\\' {
					offset += 2
					continue
				}
				if source[offset] == quote {
					offset++
					break
				}
				offset++
			}
			if offset > len(source) {
				offset = len(source)
			}
			output.WriteString(source[start:offset])
			continue
		}
		if strings.HasPrefix(source[offset:], "//") {
			end := strings.IndexByte(source[offset:], '\n')
			if end < 0 {
				end = len(source) - offset
			}
			offset += end
			output.WriteString(source[start:offset])
			continue
		}
		if strings.HasPrefix(source[offset:], "/*") {
			end := strings.Index(source[offset+2:], "*/")
			if end < 0 {
				return "", errors.New("插件注释未结束")
			}
			offset += end + 4
			output.WriteString(source[start:offset])
			continue
		}
		if source[offset] == '/' {
			previous := offset - 1
			for previous >= 0 && isPluginSpace(source[previous]) {
				previous--
			}
			if previous < 0 || strings.ContainsRune("=(:[,!?{;", rune(source[previous])) {
				end, inClass := offset+1, false
				for end < len(source) && source[end] != '\n' && source[end] != '\r' {
					if source[end] == '\\' {
						end += 2
						continue
					}
					if source[end] == '[' {
						inClass = true
					}
					if source[end] == ']' {
						inClass = false
					}
					if source[end] == '/' && !inClass {
						end++
						for end < len(source) && isPluginIdentifierByte(source[end]) {
							end++
						}
						output.WriteString(source[offset:end])
						offset = end
						break
					}
					end++
				}
				if offset != start {
					continue
				}
			}
		}
		if isPluginIdentifierByte(source[offset]) {
			for offset < len(source) && isPluginIdentifierByte(source[offset]) {
				offset++
			}
			if source[start:offset] != "export" {
				output.WriteString(source[start:offset])
				continue
			}
			// Leave an object property such as obj.export or {export: value} intact.
			previous := start - 1
			for previous >= 0 && isPluginSpace(source[previous]) {
				previous--
			}
			next := offset
			for next < len(source) && isPluginSpace(source[next]) {
				next++
			}
			if (previous >= 0 && source[previous] == '.') || (next < len(source) && (source[next] == ':' || source[next] == '(')) {
				output.WriteString(source[start:offset])
				continue
			}
			if next < len(source) && source[next] == '{' {
				end := strings.IndexByte(source[next:], '}')
				if end < 0 {
					return "", errors.New("插件导出列表未结束")
				}
				end += next
				var aliases []string
				for _, item := range strings.Split(source[next+1:end], ",") {
					fields := strings.Fields(item)
					if len(fields) == 0 {
						continue
					}
					original, exported := fields[0], fields[0]
					if len(fields) == 3 && fields[1] == "as" {
						exported = fields[2]
					} else if len(fields) != 1 {
						return "", errors.New("插件导出列表无效")
					}
					if !pluginIdentifier.MatchString(original) || !pluginIdentifier.MatchString(exported) {
						return "", errors.New("插件导出名称无效")
					}
					aliases = append(aliases, fmt.Sprintf("%q: %s", exported, original))
				}
				output.WriteString("Object.assign(globalThis.__stillwindNamed, {" + strings.Join(aliases, ",") + "});")
				offset = end + 1
				continue
			}
			wordEnd := next
			for wordEnd < len(source) && isPluginIdentifierByte(source[wordEnd]) {
				wordEnd++
			}
			word := source[next:wordEnd]
			if word == "default" {
				output.WriteString("const __stillwindDefault = ")
				offset = wordEnd
				continue
			}
			if word != "const" && word != "let" && word != "var" && word != "function" && word != "async" {
				return "", errors.New("插件不支持外部模块导出")
			}
			output.WriteString(source[offset:next])
			offset = next
			continue
		}
		output.WriteByte(source[offset])
		offset++
	}
	return output.String(), nil
}

func isPluginIdentifierByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= 'A' && value <= 'Z' || value >= '0' && value <= '9' || value == '_' || value == '$' || value >= 128
}
func isPluginSpace(value byte) bool {
	return value == ' ' || value == '\t' || value == '\n' || value == '\r'
}

type pluginTimer struct {
	callback goja.Callable
	args     []goja.Value
	due      time.Time
	interval time.Duration
}

type pluginRuntime struct {
	mu               sync.Mutex
	vm               *goja.Runtime
	hash             [32]byte
	loaded           bool
	ctx              context.Context
	timers           map[int64]*pluginTimer
	nextTimer        int64
	logs             []string
	jobs             chan func()
	pending          atomic.Int64
	resourcesMu      sync.Mutex
	resourceCtx      context.Context
	resourceCancel   context.CancelFunc
	processes        map[int]*pluginManagedProcess
	servers          map[string]*pluginManagedServer
	timerWake        chan struct{}
	modules          *pluginModuleLoader
	mmdb             *pluginMMDBStore
	closed           atomic.Bool
	menuCallbacks    map[string]goja.Callable
	nextMenuCallback uint64
	pluginFile       string
	eventScope       *pluginEventScope
	menuCallbackKeys map[string]string
}

var pluginRuntimes = struct {
	sync.Mutex
	items map[string]*pluginRuntime
}{items: make(map[string]*pluginRuntime)}

func forgetPluginRuntime(path string) {
	forgetPluginRuntimeInstance(path, nil)
}

func forgetPluginRuntimeInstance(path string, expected *pluginRuntime) {
	pluginRuntimes.Lock()
	key := filepath.Clean(path)
	host := pluginRuntimes.items[key]
	if expected == nil || host == expected {
		delete(pluginRuntimes.items, key)
	}
	pluginRuntimes.Unlock()
	if expected != nil {
		expected.closeResources()
	} else if host != nil {
		host.closeResources()
	}
}

func getPluginRuntime(path string, script []byte, persistent bool) *pluginRuntime {
	hash := sha256.Sum256(script)
	if !persistent {
		return &pluginRuntime{hash: hash}
	}
	pluginRuntimes.Lock()
	key := filepath.Clean(path)
	host := pluginRuntimes.items[key]
	var previous *pluginRuntime
	if host == nil || host.hash != hash {
		previous = host
		host = &pluginRuntime{hash: hash}
		pluginRuntimes.items[key] = host
	}
	pluginRuntimes.Unlock()
	if previous != nil {
		previous.closeResources()
	}
	return host
}

func executePluginScript(parent context.Context, path string, script []byte, hook, input string, task, optionalResult bool) (output []byte, executionErr error) {
	invocation, _ := parent.Value(pluginInvocationKey{}).(*pluginInvocation)
	host := getPluginRuntime(path, script, invocation != nil && !task)
	host.mu.Lock()
	defer host.mu.Unlock()
	if invocation == nil || task {
		defer host.closeResources()
	}
	if err := parent.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	host.ctx = ctx
	if host.vm == nil {
		host.vm = goja.New()
		host.vm.SetFieldNameMapper(goja.TagFieldNameMapper("json", true))
		host.timers = make(map[int64]*pluginTimer)
		host.jobs = make(chan func(), 128)
		host.timerWake = make(chan struct{}, 1)
		if err := registerPluginTools(host.vm); err != nil {
			return nil, err
		}
		if err := host.registerNativeTools(); err != nil {
			return nil, err
		}
		if err := host.registerExtendedTools(); err != nil {
			return nil, err
		}
		if err := registerNativePluginComponents(host.vm); err != nil {
			return nil, err
		}
		if err := registerNativePluginHTML(host.vm); err != nil {
			return nil, err
		}
		if err := host.registerCompatTools(); err != nil {
			return nil, err
		}
		var plugin *installedPlugin
		if invocation != nil {
			plugin = invocation.plugin
			host.pluginFile = plugin.File
		}
		var err error
		host.mmdb, err = registerPluginMMDB(host)
		if err != nil {
			return nil, err
		}
		if host.closed.Load() {
			host.mmdb.closeAll()
			return nil, errors.New("插件运行时已关闭")
		}
		if err := host.registerModuleTools(pluginModuleOrigin(path, plugin)); err != nil {
			return nil, err
		}
		host.menuCallbacks = make(map[string]goja.Callable)
		host.menuCallbackKeys = make(map[string]string)
	}
	stopLifetime := context.AfterFunc(host.resourceCtx, cancel)
	defer stopLifetime()
	vm := host.vm
	interrupted := make(chan struct{})
	stopInterrupt := context.AfterFunc(ctx, func() { vm.Interrupt(ctx.Err()); close(interrupted) })
	defer func() {
		if !stopInterrupt() {
			<-interrupted
		}
		vm.ClearInterrupt()
		host.ctx = nil
		if (!host.loaded || executionErr != nil) && !task {
			if invocation != nil {
				forgetPluginRuntimeInstance(path, host)
			} else {
				host.closeResources()
			}
		}
	}()
	metadata := map[string]any{}
	if invocation != nil {
		metadata = invocation.plugin.metadata()
	}
	if err := vm.Set("__stillwindMetadata", metadata); err != nil {
		return nil, err
	}
	if err := vm.Set("__stillwindStatusDirty", false); err != nil {
		return nil, err
	}
	var result goja.Value
	var err error
	if task {
		var source string
		source, err = transformPluginTaskScript(string(script), host.modules.base)
		if err == nil {
			result, err = vm.RunScript(path, source)
		}
	} else {
		if !pluginIdentifier.MatchString(hook) {
			return nil, errors.New("插件触发器名称无效")
		}
		if !host.loaded {
			var plugin *installedPlugin
			if invocation != nil {
				plugin = invocation.plugin
			}
			namespace, loadErr := host.loadPluginModule(ctx, path, script, plugin)
			if loadErr != nil {
				return nil, loadErr
			}
			if err := vm.Set("__stillwindModuleNamespace", namespace); err != nil {
				return nil, err
			}
			if _, err := vm.RunString(`globalThis.__stillwindNamed = new Proxy(__stillwindModuleNamespace,{get:(module,name)=>module[name] === undefined && module.__stillwindLegacy ? module.__stillwindLegacy[name] : module[name]});`); err != nil {
				return nil, err
			}
			value, loadErr := vm.RunString(`(() => { const factory = __stillwindNamed.default; return typeof factory === "function" ? factory(Plugin) : factory; })()`)
			if loadErr != nil {
				return nil, scriptExecutionError(ctx, hook)
			}
			value, loadErr = host.await(value)
			if loadErr != nil {
				return nil, loadErr
			}
			if err = vm.Set("__stillwindHandlers", value); err != nil {
				return nil, err
			}
			host.loaded = true
		}
		var args []any
		if invocation != nil && invocation.args != nil {
			args = invocation.args
		} else if input != "" && input != "null" {
			var argument any
			if err = json.Unmarshal([]byte(input), &argument); err != nil {
				return nil, err
			}
			args = append(args, argument)
			if hook == "onGenerate" || hook == "onSubscribe" || hook == "onBeforeCoreStart" {
				second := parent.Value(pluginHookMetadataKey{})
				if second == nil {
					second = map[string]any{}
				}
				args = append(args, second)
			}
		}
		if args == nil {
			args = []any{}
		}
		if err = vm.Set("__stillwindArguments", args); err != nil {
			return nil, err
		}
		value, lookupErr := vm.RunString(`(__stillwindHandlers && __stillwindHandlers[` + fmt.Sprintf("%q", hook) + `]) || __stillwindNamed[` + fmt.Sprintf("%q", hook) + `] || (typeof ` + hook + ` === "function" ? ` + hook + ` : undefined)`)
		if lookupErr != nil {
			return nil, scriptExecutionError(ctx, hook)
		}
		if _, ok := goja.AssertFunction(value); !ok {
			if invocation != nil && invocation.allowMissing {
				return nil, nil
			}
			return nil, fmt.Errorf("插件未定义 %s", hook)
		}
		if err = vm.Set("__stillwindHook", value); err != nil {
			return nil, err
		}
		result, err = vm.RunString(`__stillwindHook(...__stillwindArguments)`)
	}
	if err != nil {
		return nil, scriptExecutionError(ctx, hook)
	}
	result, err = host.await(result)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%s：%w", hook, err)
	}
	if invocation != nil {
		if status := vm.Get("__stillwindMetadata").ToObject(vm).Get("status"); status != nil && !goja.IsUndefined(status) {
			invocation.plugin.Status = int(status.ToInteger())
		}
		_ = vm.Set("__stillwindStatusDirty", false)
	}
	if err = vm.Set("__stillwindResult", result); err != nil {
		return nil, err
	}
	if hook == "onTrayUpdate" {
		result, err = host.serializeMenuCallbacks(result, "root", 0)
		if err != nil {
			return nil, err
		}
		if err = vm.Set("__stillwindResult", result); err != nil {
			return nil, err
		}
	}
	encoded, err := vm.RunString("JSON.stringify(__stillwindResult)")
	if err != nil {
		return nil, scriptExecutionError(ctx, hook)
	}
	if goja.IsUndefined(encoded) {
		if optionalResult {
			return nil, nil
		}
		return nil, fmt.Errorf("%s 必须返回一个值", hook)
	}
	encodedOutput := encoded.String()
	if len(encodedOutput) > maxProfileBytes {
		return nil, fmt.Errorf("%s 输出超过 8 MiB", hook)
	}
	return []byte(encodedOutput), nil
}

func (host *pluginRuntime) await(value goja.Value) (goja.Value, error) {
	object, ok := value.(*goja.Object)
	if !ok || object.ExportType() != reflect.TypeFor[*goja.Promise]() {
		return value, nil
	}
	promise := object.Export().(*goja.Promise)
	for promise.State() == goja.PromiseStatePending {
		if err := host.ctx.Err(); err != nil {
			return nil, err
		}
		var id int64
		var next *pluginTimer
		for candidate, timer := range host.timers {
			if next == nil || timer.due.Before(next.due) {
				id, next = candidate, timer
			}
		}
		wait := time.Duration(0)
		if next != nil {
			wait = time.Until(next.due)
			if wait < 0 {
				wait = 0
			}
		} else {
			wait = time.Hour
		}
		if next == nil && host.pending.Load() == 0 && len(host.jobs) == 0 {
			return nil, errors.New("Promise 没有可继续执行的异步任务")
		}
		timer := time.NewTimer(wait)
		select {
		case <-host.ctx.Done():
			timer.Stop()
			return nil, host.ctx.Err()
		case job := <-host.jobs:
			timer.Stop()
			job()
			if _, err := host.vm.RunString("void 0"); err != nil {
				return nil, err
			}
			continue
		case <-timer.C:
		}
		if next == nil {
			continue
		}
		delete(host.timers, id)
		if next.interval > 0 {
			next.due = time.Now().Add(next.interval)
			host.timers[id] = next
		}
		if _, err := next.callback(goja.Undefined(), next.args...); err != nil {
			return nil, errors.New("计时器回调执行失败")
		}
	}
	if promise.State() == goja.PromiseStateRejected {
		return nil, errors.New("Promise 执行失败，请检查插件请求和回调")
	}
	return promise.Result(), nil
}

func (host *pluginRuntime) registerNativeTools() error {
	vm := host.vm
	base, err := stillwindDataDir()
	if err != nil {
		return err
	}
	native := map[string]any{
		"request": func(raw string) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return host.requestContext(ctx, raw) })
		},
		"download": func(raw, path string, progress goja.Value) goja.Value {
			return host.asyncWork(func(ctx context.Context) (any, error) { return host.downloadContext(ctx, raw, path, progress) })
		},
		"readFile": func(path, mode string) (string, error) {
			path, err := pluginFilePath(base, path)
			if err != nil {
				return "", err
			}
			file, err := os.Open(path)
			if err != nil {
				return "", err
			}
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
			if err != nil {
				return "", err
			}
			if len(data) > maxProfileBytes {
				return "", errors.New("文件超过 8 MiB")
			}
			if mode == "Binary" {
				return base64.StdEncoding.EncodeToString(data), nil
			}
			return strings.ToValidUTF8(string(data), "�"), nil
		},
		"writeFile": func(path, content, mode string) (string, error) {
			path, err := pluginFilePath(base, path)
			if err != nil {
				return "", err
			}
			data := []byte(content)
			if mode == "Binary" {
				data, err = base64.StdEncoding.DecodeString(content)
				if err != nil {
					return "", err
				}
			}
			if len(data) > maxProfileBytes {
				return "", errors.New("写入内容超过 8 MiB")
			}
			return "", writePluginFile(path, data)
		},
		"makeDir": func(path string) (string, error) {
			path, err := pluginFilePath(base, path)
			if err != nil {
				return "", err
			}
			return path, os.MkdirAll(path, 0700)
		},
		"fileExists": func(path string) (bool, error) {
			path, err := pluginFilePath(base, path)
			if err != nil {
				return false, err
			}
			_, err = os.Stat(path)
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return err == nil, err
		},
		"removeFile": func(path string) error {
			path, err := pluginFilePath(base, path)
			if err != nil {
				return err
			}
			return os.Remove(path)
		},
		"absolutePath": func(path string) (string, error) { return pluginFilePath(base, path) },
		"fileSHA256": func(path string) (string, error) {
			path, err := pluginFilePath(base, path)
			if err != nil {
				return "", err
			}
			file, err := os.Open(path)
			if err != nil {
				return "", err
			}
			defer file.Close()
			hash := sha256.New()
			if _, err = io.Copy(hash, file); err != nil {
				return "", err
			}
			return fmt.Sprintf("%x", hash.Sum(nil)), nil
		},
		"readDir": func(path string) ([]map[string]any, error) {
			path, err := pluginFilePath(base, path)
			if err != nil {
				return nil, err
			}
			entries, err := os.ReadDir(path)
			if err != nil {
				return nil, err
			}
			output := make([]map[string]any, 0, len(entries))
			for _, entry := range entries {
				info, err := entry.Info()
				if err != nil {
					return nil, err
				}
				output = append(output, map[string]any{"name": entry.Name(), "size": info.Size(), "isDir": entry.IsDir()})
			}
			return output, nil
		},
		"copyFile": func(source, target string) error {
			source, err := pluginFilePath(base, source)
			if err != nil {
				return err
			}
			target, err = pluginFilePath(base, target)
			if err != nil {
				return err
			}
			file, err := os.Open(source)
			if err != nil {
				return err
			}
			defer file.Close()
			data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
			if err != nil {
				return err
			}
			if len(data) > maxProfileBytes {
				return errors.New("文件超过 8 MiB")
			}
			return writePluginFile(target, data)
		},
		"moveFile": func(source, target string) error {
			source, err := pluginFilePath(base, source)
			if err != nil {
				return err
			}
			target, err = pluginFilePath(base, target)
			if err != nil {
				return err
			}
			return os.Rename(source, target)
		},
		"sha256":  func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) },
		"dataDir": base,
		"log": func(text string) {
			if len(host.logs) == 100 {
				host.logs = host.logs[1:]
			}
			if len(text) > 2000 {
				text = text[:2000]
			}
			host.logs = append(host.logs, text)
		},
	}
	if err := vm.Set("__stillwindNative", native); err != nil {
		return err
	}
	setTimer := func(interval bool) func(goja.FunctionCall) goja.Value {
		return func(call goja.FunctionCall) goja.Value {
			callback, ok := goja.AssertFunction(call.Argument(0))
			if !ok {
				panic(vm.NewTypeError("计时器需要函数回调"))
			}
			if len(host.timers) >= 100 {
				panic(vm.NewTypeError("计时器超过 100 个"))
			}
			ms := call.Argument(1).ToInteger()
			if ms < 0 {
				ms = 0
			}
			if ms > 86400000 {
				ms = 86400000
			}
			delay := time.Duration(ms) * time.Millisecond
			host.nextTimer++
			timer := &pluginTimer{callback: callback, due: time.Now().Add(delay)}
			if len(call.Arguments) > 2 {
				timer.args = append([]goja.Value(nil), call.Arguments[2:]...)
			}
			if interval {
				if delay < time.Millisecond {
					delay = time.Millisecond
				}
				timer.interval = delay
			}
			host.timers[host.nextTimer] = timer
			host.wakeEvents()
			return vm.ToValue(host.nextTimer)
		}
	}
	if err := vm.Set("setTimeout", setTimer(false)); err != nil {
		return err
	}
	if err := vm.Set("setInterval", setTimer(true)); err != nil {
		return err
	}
	clear := func(id int64) { delete(host.timers, id); host.wakeEvents() }
	if err := vm.Set("clearTimeout", clear); err != nil {
		return err
	}
	if err := vm.Set("clearInterval", clear); err != nil {
		return err
	}
	_, err = vm.RunString(pluginHostBootstrap)
	return err
}

func pluginFilePath(base, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("文件路径为空")
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path), nil
	}
	path = filepath.FromSlash(strings.ReplaceAll(path, "\\", "/"))
	if path == "data" {
		return base, nil
	}
	if strings.HasPrefix(path, "data"+string(filepath.Separator)) {
		path = strings.TrimPrefix(path, "data"+string(filepath.Separator))
	}
	if !filepath.IsLocal(path) {
		return "", errors.New("相对路径必须位于应用数据目录内")
	}
	return filepath.Join(base, path), nil
}

func writePluginFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".plugin-write-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

type pluginRequest struct {
	URL     string            `json:"url"`
	Method  string            `json:"method"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
	Options struct {
		Proxy    string
		Insecure bool
		Redirect *bool
		Timeout  int
		Sha256   string
	} `json:"options"`
}

func (host *pluginRuntime) response(raw string) (*http.Response, error) {
	return host.responseContext(host.ctx, raw)
}

func (host *pluginRuntime) responseContext(ctx context.Context, raw string) (*http.Response, error) {
	var options pluginRequest
	if err := json.Unmarshal([]byte(raw), &options); err != nil {
		return nil, errors.New("HTTP 请求参数无效")
	}
	return host.responseWithOptions(ctx, options, strings.NewReader(options.Body))
}

func (host *pluginRuntime) responseWithOptions(ctx context.Context, options pluginRequest, body io.Reader) (*http.Response, error) {
	link, err := url.Parse(options.URL)
	if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Hostname() == "" || link.User != nil {
		return nil, errors.New("HTTP 请求需要有效的 HTTP(S) URL")
	}
	method := strings.ToUpper(options.Method)
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, options.URL, body)
	if err != nil {
		return nil, errors.New("HTTP 请求参数无效")
	}
	for key, value := range options.Headers {
		req.Header.Set(key, value)
	}
	if req.UserAgent() == "" {
		req.Header.Set("User-Agent", "Stillwind")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: options.Options.Insecure}
	if options.Options.Proxy != "" {
		proxy, err := url.Parse(options.Options.Proxy)
		if err != nil || proxy.Hostname() == "" || (proxy.Scheme != "http" && proxy.Scheme != "https" && proxy.Scheme != "socks5" && proxy.Scheme != "socks5h") {
			return nil, errors.New("请求代理 URL 无效")
		}
		transport.Proxy = http.ProxyURL(proxy)
	}
	timeout := 15 * time.Second
	if options.Options.Timeout > 0 {
		timeout = time.Duration(options.Options.Timeout) * time.Second
	}
	client := &http.Client{Transport: transport, Timeout: timeout}
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if options.Options.Redirect != nil && !*options.Options.Redirect {
			return http.ErrUseLastResponse
		}
		if len(via) >= 10 {
			return errors.New("HTTP 重定向过多")
		}
		if next.URL.Scheme != "http" && next.URL.Scheme != "https" {
			return errors.New("HTTP 重定向地址无效")
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		transport.CloseIdleConnections()
		return nil, errors.New("HTTP 请求失败")
	}
	resp.Body = &pluginResponseBody{ReadCloser: resp.Body, transport: transport}
	return resp, nil
}

type pluginResponseBody struct {
	io.ReadCloser
	transport *http.Transport
}

func (body *pluginResponseBody) Close() error {
	err := body.ReadCloser.Close()
	body.transport.CloseIdleConnections()
	return err
}

func (host *pluginRuntime) request(raw string) (map[string]any, error) {
	return host.requestContext(host.ctx, raw)
}

func (host *pluginRuntime) requestContext(ctx context.Context, raw string) (map[string]any, error) {
	resp, err := host.responseContext(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxProfileBytes+1))
	if err != nil {
		return nil, errors.New("HTTP 响应读取失败")
	}
	if len(data) > maxProfileBytes {
		return nil, errors.New("HTTP 响应超过 8 MiB")
	}
	return pluginHTTPResult(resp, string(data)), nil
}

func pluginHTTPResult(resp *http.Response, body string) map[string]any {
	headers := make(map[string]any)
	for key, values := range resp.Header {
		if len(values) == 1 {
			headers[key] = values[0]
		} else {
			headers[key] = values
		}
	}
	return map[string]any{"status": resp.StatusCode, "headers": headers, "body": body}
}

func (host *pluginRuntime) download(raw, path string, progress goja.Value) (map[string]any, error) {
	return host.downloadContext(host.ctx, raw, path, progress)
}

func (host *pluginRuntime) downloadContext(ctx context.Context, raw, path string, progress goja.Value) (map[string]any, error) {
	base, err := stillwindDataDir()
	if err != nil {
		return nil, err
	}
	path, err = pluginFilePath(base, path)
	if err != nil {
		return nil, err
	}
	resp, err := host.responseContext(ctx, raw)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("下载返回 HTTP %d", resp.StatusCode)
	}
	const limit = 64 << 20
	if resp.ContentLength > limit {
		return nil, errors.New("下载超过 64 MiB")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".plugin-download-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	reader := io.LimitReader(resp.Body, limit+1)
	var written int64
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	callback, hasCallback := goja.AssertFunction(progress)
	for {
		if err := ctx.Err(); err != nil {
			file.Close()
			return nil, err
		}
		n, readErr := reader.Read(buffer)
		if n > 0 {
			written += int64(n)
			if written > limit {
				file.Close()
				return nil, errors.New("下载超过 64 MiB")
			}
			if _, err := file.Write(buffer[:n]); err != nil {
				file.Close()
				return nil, err
			}
			hash.Write(buffer[:n])
			if hasCallback {
				current := written
				host.enqueueCallback(callback, []any{current, resp.ContentLength})
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			file.Close()
			return nil, errors.New("下载读取失败")
		}
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return nil, err
	}
	var options pluginRequest
	if err := json.Unmarshal([]byte(raw), &options); err != nil {
		return nil, err
	}
	if options.Options.Sha256 != "" && !strings.EqualFold(fmt.Sprintf("%x", hash.Sum(nil)), options.Options.Sha256) {
		return nil, errors.New("下载文件 SHA-256 不符")
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return nil, err
	}
	return pluginHTTPResult(resp, ""), nil
}

const pluginHostBootstrap = `
((native) => {
	globalThis.__stillwindNamed = {};
	globalThis.__stillwindMetadata = {};
	const clone = value => value == null ? value : JSON.parse(JSON.stringify(value));
	globalThis.Plugin = new Proxy({}, {
		get: (_, key) => clone(globalThis.__stillwindMetadata[key]),
		set: (_, key, value) => { if (key !== "status") throw Error("Plugin 元数据只读"); globalThis.__stillwindMetadata.status = Number(value); globalThis.__stillwindStatusDirty = true; return true; },
		ownKeys: () => Object.keys(globalThis.__stillwindMetadata),
		getOwnPropertyDescriptor: () => ({enumerable: true, configurable: true})
	});
	const encodeRequest = request => {
		const headers = {...(request.headers || {})};
		let body = request.body == null ? "" : request.body;
		const type = Object.keys(headers).find(key => key.toLowerCase() === "content-type");
		if (typeof body !== "string") {
			if (type && headers[type].includes("application/x-www-form-urlencoded")) body = Object.keys(body).map(key => encodeURIComponent(key) + "=" + encodeURIComponent(body[key])).join("&");
			else body = JSON.stringify(body);
		}
		return JSON.stringify({url: request.url, method: request.method || "GET", headers, body, options: request.options || {}});
	};
	const transform = (result, auto = true) => {
		const type = Object.keys(result.headers).find(key => key.toLowerCase() === "content-type");
		if (auto && type && String(result.headers[type]).includes("application/json")) {
			try { result.body = JSON.parse(result.body); } catch (_) {}
		}
		return result;
	};
	Plugins.Requests = async request => transform(await native.request(encodeRequest(request)), request.autoTransformBody !== false);
	for (const method of ["Get", "Head", "Delete"]) Plugins["Http" + method] = async (url, headers = {}, options = {}) => Plugins.Requests({url, method: method.toUpperCase(), headers, options});
	for (const method of ["Post", "Put", "Patch"]) Plugins["Http" + method] = async (url, headers = {}, body = {}, options = {}) => Plugins.Requests({url, method: method.toUpperCase(), headers, body, options});
	Plugins.Download = async (url, path, headers = {}, progress, options = {}) => transform(await native.download(encodeRequest({url, method: options.Method || "GET", headers, options}), path, progress));
	Plugins.ReadFile = async (path, options = {}) => { if (options.Range) throw Error("文件 Range 尚不支持"); return native.readFile(path, options.Mode || "Text"); };
	Plugins.WriteFile = async (path, content, options = {}) => { if (options.Range) throw Error("文件 Range 尚不支持"); return native.writeFile(path, String(content), options.Mode || "Text"); };
	for (const [name, method] of Object.entries({MakeDir: "makeDir", FileExists: "fileExists", RemoveFile: "removeFile", AbsolutePath: "absolutePath", ReadDir: "readDir", FileSHA256: "fileSHA256", CopyFile: "copyFile", MoveFile: "moveFile"})) Plugins[name] = async (...args) => native[method](...args);
	Plugins.sha256 = async text => native.sha256(String(text));
	Plugins.deepClone = clone;
	Plugins.sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
	Plugins.getUserAgent = () => "Stillwind";
	Plugins.sampleID = () => "stillwind-" + Date.now().toString(36) + Math.random().toString(36).slice(2);
	Plugins.dataDir = native.dataDir;
	globalThis.queueMicrotask = callback => Promise.resolve().then(callback);
	globalThis.console = Object.fromEntries(["log", "info", "warn", "error", "debug"].map(name => [name, (...args) => native.log(args.map(value => typeof value === "string" ? value : JSON.stringify(value)).join(" "))]));
})(__stillwindNative);
delete globalThis.__stillwindNative;
`

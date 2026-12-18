package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
	"github.com/evanw/esbuild/pkg/api"
	parse "github.com/tdewolff/parse/v2"
	js "github.com/tdewolff/parse/v2/js"
)

const maxPluginModules = 128
const maxPluginModuleBytes = 8 << 20

var pluginModuleHTTPClient = func() *http.Client {
	client := nativeHTTPClient(10 * time.Second)
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 || next.URL.Scheme != "https" || next.URL.User != nil {
			return errors.New("模块 HTTPS 重定向无效")
		}
		return nil
	}
	return client
}()

var pluginBuiltinModules = struct {
	sync.RWMutex
	sources map[string]string
}{sources: make(map[string]string)}

func registerPluginBuiltinModule(name, source string) error {
	if name == "" || len(name) > 128 || len(source) > maxScriptBytes || strings.ContainsAny(name, "\x00\r\n") {
		return errors.New("内置模块声明无效")
	}
	pluginBuiltinModules.Lock()
	defer pluginBuiltinModules.Unlock()
	if len(pluginBuiltinModules.sources) >= 64 {
		if _, exists := pluginBuiltinModules.sources[name]; !exists {
			return errors.New("内置模块超过 64 个")
		}
	}
	pluginBuiltinModules.sources[name] = source
	return nil
}

type pluginModuleSource struct {
	ready  chan struct{}
	text   string
	loader api.Loader
	err    error
}
type pluginModuleLoader struct {
	mu           sync.Mutex
	sources      map[string]*pluginModuleSource
	bytes        int
	client       *http.Client
	values       map[string]goja.Value // VM mutex owns values and promises.
	promises     map[string]goja.Value
	builtinNames map[string][]string
	base         string
	buildSlots   chan struct{}
	generation   uint64
	evaluations  []*pluginModuleEvaluation
	queued       []func()
	redirects    map[string]string
}

type pluginModuleEvaluation struct{ origins map[string]bool }

func newPluginModuleLoader(base string) *pluginModuleLoader {
	return &pluginModuleLoader{sources: make(map[string]*pluginModuleSource), values: make(map[string]goja.Value), promises: make(map[string]goja.Value), builtinNames: make(map[string][]string), client: pluginModuleHTTPClient, base: base, buildSlots: make(chan struct{}, 4), redirects: make(map[string]string)}
}

func (loader *pluginModuleLoader) effectiveOrigin(origin string) string {
	loader.mu.Lock()
	defer loader.mu.Unlock()
	if redirected := loader.redirects[origin]; redirected != "" {
		return redirected
	}
	return origin
}

func pluginFileModuleURI(path string) string {
	path = filepath.ToSlash(filepath.Clean(path))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func pluginFileModulePath(origin string) (string, error) {
	link, err := url.Parse(origin)
	if err != nil || link.Scheme != "file" || link.Host != "" && link.Host != "localhost" {
		return "", errors.New("文件模块地址无效")
	}
	path := link.Path
	if len(path) > 2 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	path = filepath.FromSlash(path)
	if !filepath.IsAbs(path) {
		return "", errors.New("文件模块需要绝对路径")
	}
	return filepath.Clean(path), nil
}

func pluginModuleOrigin(path string, plugin *installedPlugin) string {
	if plugin != nil && plugin.ModuleBase != "" {
		if origin, err := canonicalPluginModule(plugin.ModuleBase, ""); err == nil {
			return origin
		}
	}
	if plugin != nil && plugin.Source != "" {
		if origin, err := canonicalPluginModule(plugin.Source, ""); err == nil {
			return origin
		}
	}
	origin, _ := canonicalPluginModule(path, "")
	return origin
}

func canonicalPluginModule(specifier, base string) (string, error) {
	if specifier == "" || len(specifier) > 32768 || strings.ContainsAny(specifier, "\x00\r\n") {
		return "", errors.New("模块地址无效")
	}
	if strings.HasPrefix(specifier, "builtin:") {
		return specifier, nil
	}
	if specifier == "vue" || specifier == "yaml" || specifier == "@gui/bridge" || specifier == "@gui/utils" || specifier == "@gui/stores" {
		return "builtin:" + specifier, nil
	}
	pluginBuiltinModules.RLock()
	_, builtin := pluginBuiltinModules.sources[specifier]
	pluginBuiltinModules.RUnlock()
	if builtin {
		return "builtin:" + specifier, nil
	}
	if filepath.IsAbs(specifier) && !strings.HasPrefix(base, "https:") {
		return pluginFileModuleURI(specifier), nil
	}
	link, err := url.Parse(specifier)
	if err != nil {
		return "", errors.New("模块地址无效")
	}
	if link.Scheme == "https" {
		if link.Hostname() == "" || link.User != nil {
			return "", errors.New("模块需要无凭证的 HTTPS 地址")
		}
		link.Fragment = ""
		return link.String(), nil
	}
	if link.Scheme == "file" {
		path, err := pluginFileModulePath(specifier)
		if err != nil {
			return "", err
		}
		return pluginFileModuleURI(path), nil
	}
	if link.Scheme != "" {
		return "", errors.New("模块仅支持本地文件、HTTPS 和内置模块")
	}
	if strings.HasPrefix(base, "https:") {
		parent, err := url.Parse(base)
		if err != nil {
			return "", errors.New("模块来源无效")
		}
		resolved := parent.ResolveReference(link)
		resolved.Fragment = ""
		if resolved.Scheme != "https" || resolved.User != nil {
			return "", errors.New("模块 HTTPS 地址无效")
		}
		return resolved.String(), nil
	}
	if strings.HasPrefix(base, "file:") && (strings.HasPrefix(specifier, "./") || strings.HasPrefix(specifier, "../") || strings.HasPrefix(specifier, ".\\") || strings.HasPrefix(specifier, "..\\")) {
		path, err := pluginFileModulePath(base)
		if err != nil {
			return "", err
		}
		relative := link.Path
		if strings.Contains(specifier, "\\") {
			relative = strings.ReplaceAll(specifier, "\\", "/")
		}
		relative = filepath.FromSlash(relative)
		resolved, err := url.Parse(pluginFileModuleURI(filepath.Join(filepath.Dir(path), relative)))
		if err != nil {
			return "", errors.New("相对模块文件地址无效")
		}
		resolved.RawQuery = link.RawQuery
		resolved.Fragment = link.Fragment
		return resolved.String(), nil
	}
	return "", errors.New("相对模块需以 ./ 或 ../ 开头；包模块需使用内置名称或 HTTPS URL")
}

func (loader *pluginModuleLoader) source(ctx context.Context, origin string) (string, api.Loader, error) {
	loader.mu.Lock()
	if cached := loader.sources[origin]; cached != nil {
		loader.mu.Unlock()
		select {
		case <-cached.ready:
			return cached.text, cached.loader, cached.err
		case <-ctx.Done():
			return "", api.LoaderJS, ctx.Err()
		}
	}
	if len(loader.sources) >= maxPluginModules {
		loader.mu.Unlock()
		return "", api.LoaderJS, errors.New("模块超过 128 个")
	}
	cached := &pluginModuleSource{ready: make(chan struct{})}
	loader.sources[origin] = cached
	loader.mu.Unlock()
	text, kind, err := loader.readSource(ctx, origin)
	loader.mu.Lock()
	if err == nil {
		if loader.bytes+len(text) > maxPluginModuleBytes {
			err = errors.New("模块总内容超过 8 MiB")
		} else {
			loader.bytes += len(text)
		}
	}
	cached.text, cached.loader, cached.err = text, kind, err
	close(cached.ready)
	loader.mu.Unlock()
	return text, kind, err
}

func (loader *pluginModuleLoader) readSource(ctx context.Context, origin string) (string, api.Loader, error) {
	var data []byte
	var err error
	name, contentType := origin, ""
	if strings.HasPrefix(origin, "builtin:") {
		pluginBuiltinModules.RLock()
		source, ok := pluginBuiltinModules.sources[strings.TrimPrefix(origin, "builtin:")]
		pluginBuiltinModules.RUnlock()
		if !ok {
			return "", api.LoaderJS, errors.New("内置模块未注册")
		}
		return source, api.LoaderJS, nil
	}
	if strings.HasPrefix(origin, "file:") {
		path, pathErr := pluginFileModulePath(origin)
		if pathErr != nil {
			return "", api.LoaderJS, pathErr
		}
		name = path
		file, openErr := os.Open(path)
		if openErr != nil {
			return "", api.LoaderJS, errors.New("本地模块读取失败")
		}
		defer file.Close()
		info, statErr := file.Stat()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() > maxScriptBytes {
			return "", api.LoaderJS, errors.New("本地模块无效或超过 1 MiB")
		}
		data, err = io.ReadAll(io.LimitReader(file, maxScriptBytes+1))
	} else if strings.HasPrefix(origin, "https:") {
		request, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, origin, nil)
		if requestErr != nil {
			return "", api.LoaderJS, errors.New("模块 HTTPS 请求无效")
		}
		response, requestErr := loader.client.Do(request)
		if requestErr != nil {
			return "", api.LoaderJS, errors.New("HTTPS 模块下载失败")
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK || response.Request.URL.Scheme != "https" {
			return "", api.LoaderJS, errors.New("HTTPS 模块服务器响应无效")
		}
		contentType = response.Header.Get("Content-Type")
		loader.mu.Lock()
		loader.redirects[origin] = response.Request.URL.String()
		loader.mu.Unlock()
		data, err = io.ReadAll(io.LimitReader(response.Body, maxScriptBytes+1))
		name = response.Request.URL.Path
	} else {
		return "", api.LoaderJS, errors.New("模块来源无效")
	}
	if err != nil || len(data) > maxScriptBytes {
		return "", api.LoaderJS, errors.New("模块读取失败或超过 1 MiB")
	}
	if ctx.Err() != nil {
		return "", api.LoaderJS, ctx.Err()
	}
	kind := api.LoaderJS
	switch strings.ToLower(filepath.Ext(name)) {
	case ".ts":
		kind = api.LoaderTS
	case ".tsx":
		kind = api.LoaderTSX
	case ".jsx":
		kind = api.LoaderJSX
	case ".json":
		kind = api.LoaderJSON
	}
	if strings.Contains(contentType, "application/json") {
		kind = api.LoaderJSON
	}
	return string(data), kind, nil
}

type pluginImportVisitor struct{ base string }

func (visitor *pluginImportVisitor) Enter(node js.INode) js.IVisitor {
	if call, ok := node.(*js.CallExpr); ok {
		if literal, ok := call.X.(*js.LiteralExpr); ok && literal.TokenType == js.ImportToken {
			call.X = &js.Var{Data: []byte("globalThis.__stillwindImport")}
			base, _ := json.Marshal(visitor.base)
			call.Args.List = append([]js.Arg{{Value: &js.LiteralExpr{TokenType: js.StringToken, Data: base}}}, call.Args.List...)
		}
	}
	return visitor
}
func (*pluginImportVisitor) Exit(js.INode) {}

func transformPluginModuleSource(source, origin string, kind api.Loader) (string, error) {
	if kind == api.LoaderJSON {
		if !json.Valid([]byte(source)) {
			return "", errors.New("JSON 模块无效")
		}
		encoded, _ := json.Marshal(source)
		source = "export default JSON.parse(" + string(encoded) + ");"
		kind = api.LoaderJS
	}
	digest := sha256.Sum256([]byte(origin))
	meta := fmt.Sprintf("__stillwindMeta_%x", digest[:12])
	encoded, _ := json.Marshal(origin)
	result := api.Transform("const "+meta+" = globalThis.__stillwindImportMeta("+string(encoded)+");\n"+source, api.TransformOptions{Loader: kind, Format: api.FormatESModule, Target: api.ES2020, Supported: map[string]bool{"top-level-await": true}, Define: map[string]string{"import.meta": meta}, JSXFactory: "Vue.h", JSXFragment: "Vue.Fragment", LogLevel: api.LogLevelSilent})
	if len(result.Errors) > 0 {
		return "", errors.New("模块 JavaScript/TypeScript 语法无效")
	}
	ast, err := js.Parse(parse.NewInputBytes(result.Code), js.Options{})
	if err != nil {
		return "", errors.New("模块语法无法转换")
	}
	js.Walk(&pluginImportVisitor{base: origin}, ast)
	var output bytes.Buffer
	ast.JS(&output)
	return output.String(), nil
}

func legacyPluginHookExport(plugin *installedPlugin) string {
	names := []string{"onRun", "onTask", "onGenerate", "onSubscribe", "onStartup", "onShutdown", "onReady", "onReload", "onInstall", "onUninstall", "onEnabled", "onDisabled", "onDispose", "onConfigure", "onCoreStarted", "onCoreStopped", "onBeforeCoreStart", "onBeforeCoreStop", "onTrayUpdate"}
	if plugin != nil {
		for _, name := range plugin.Menus {
			names = append(names, name)
		}
		for _, menus := range plugin.Context {
			for _, name := range menus {
				names = append(names, name)
			}
		}
	}
	sort.Strings(names)
	seen := make(map[string]bool)
	var fields []string
	for _, name := range names {
		if pluginIdentifier.MatchString(name) && !seen[name] {
			seen[name] = true
			fields = append(fields, fmt.Sprintf("%q: typeof %s === 'function' ? %s : undefined", name, name, name))
		}
	}
	return "\nexport const __stillwindLegacy = {" + strings.Join(fields, ",") + "};\n"
}

func builtinPluginModule(origin string, names []string) (string, bool) {
	value := ""
	switch origin {
	case "builtin:vue":
		value = "globalThis.Vue"
	case "builtin:yaml":
		value = "globalThis.Plugins.YAML"
	case "builtin:@gui/bridge", "builtin:@gui/utils", "builtin:@gui/stores":
		value = "globalThis.Plugins"
	}
	if value == "" {
		return "", false
	}
	var source strings.Builder
	source.WriteString("const builtin = " + value + "; export default builtin;\n")
	for _, name := range names {
		if pluginIdentifier.MatchString(name) && name != "default" {
			source.WriteString("export const " + name + " = builtin[" + fmt.Sprintf("%q", name) + "];\n")
		}
	}
	return source.String(), true
}

func (loader *pluginModuleLoader) build(ctx context.Context, entry string, source *string, legacy string, existing map[string]bool) (string, error) {
	code, _, err := loader.buildGraph(ctx, entry, source, legacy, existing)
	return code, err
}

func (loader *pluginModuleLoader) buildGraph(ctx context.Context, entry string, source *string, legacy string, existing map[string]bool) (string, map[string]bool, error) {
	graph := make(map[string]bool)
	var graphMu sync.Mutex
	select {
	case loader.buildSlots <- struct{}{}:
		defer func() { <-loader.buildSlots }()
	case <-ctx.Done():
		return "", nil, ctx.Err()
	}
	resolver := api.Plugin{Name: "Stillwind modules", Setup: func(build api.PluginBuild) {
		build.OnResolve(api.OnResolveOptions{Filter: ".*"}, func(args api.OnResolveArgs) (api.OnResolveResult, error) {
			base := loader.effectiveOrigin(args.Importer)
			if base == "" {
				base = loader.base
			}
			origin, err := canonicalPluginModule(args.Path, base)
			if err != nil && existing["builtin:"+args.Path] {
				origin, err = "builtin:"+args.Path, nil
			}
			if err != nil {
				return api.OnResolveResult{}, err
			}
			namespace := "stillwind"
			if existing[origin] && origin != entry {
				namespace = "stillwind-cached"
			}
			return api.OnResolveResult{Path: origin, Namespace: namespace}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "stillwind-cached"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			encoded, _ := json.Marshal(args.Path)
			code := "const original = globalThis.__stillwindGetModule(" + string(encoded) + "); const bridge = {}; Object.defineProperty(bridge,'__esModule',{value:true}); for(const key of Object.keys(original)) { if(key!=='__esModule') Object.defineProperty(bridge,key,{enumerable:true,get:()=>original[key]}); } module.exports = bridge;"
			return api.OnLoadResult{Contents: &code, Loader: api.LoaderJS}, nil
		})
		build.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: "stillwind"}, func(args api.OnLoadArgs) (api.OnLoadResult, error) {
			graphMu.Lock()
			graph[args.Path] = true
			graphMu.Unlock()
			if builtin, ok := builtinPluginModule(args.Path, loader.builtinNames[args.Path]); ok {
				return api.OnLoadResult{Contents: &builtin, Loader: api.LoaderJS}, nil
			}
			var text string
			kind := api.LoaderJS
			var err error
			if args.Path == entry && source != nil {
				text = *source
			} else {
				text, kind, err = loader.source(ctx, args.Path)
			}
			if err != nil {
				return api.OnLoadResult{}, err
			}
			if args.Path == entry {
				text += legacy
			}
			effective := loader.effectiveOrigin(args.Path)
			text, err = transformPluginModuleSource(text, effective, kind)
			if err != nil {
				return api.OnLoadResult{}, err
			}
			encoded, _ := json.Marshal(args.Path)
			text += "\nimport * as __stillwindSelf from " + string(encoded) + "; globalThis.__stillwindRegisterModule(" + string(encoded) + ", __stillwindSelf);\n"
			if effective != args.Path {
				alias, _ := json.Marshal(effective)
				text += "globalThis.__stillwindRegisterModule(" + string(alias) + ",__stillwindSelf);\n"
			}
			return api.OnLoadResult{Contents: &text, Loader: api.LoaderJS}, nil
		})
	}}
	build, err := api.Context(api.BuildOptions{EntryPoints: []string{entry}, Bundle: true, Write: false, Platform: api.PlatformNeutral, Format: api.FormatESModule, Target: api.ES2020, Supported: map[string]bool{"top-level-await": true}, Plugins: []api.Plugin{resolver}, LogLevel: api.LogLevelSilent})
	if err != nil {
		return "", nil, errors.New("模块构建参数无效")
	}
	defer build.Dispose()
	stop := context.AfterFunc(ctx, build.Cancel)
	defer stop()
	result := build.Rebuild()
	if ctx.Err() != nil {
		return "", nil, ctx.Err()
	}
	if len(result.Errors) > 0 || len(result.OutputFiles) != 1 {
		return "", nil, errors.New("模块构建失败，请检查语法、依赖地址及规模限制")
	}
	if len(result.OutputFiles[0].Contents) > maxPluginModuleBytes {
		return "", nil, errors.New("模块输出超过 8 MiB")
	}
	code, wrapErr := wrapPluginModuleBundle(result.OutputFiles[0].Contents)
	return code, graph, wrapErr
}

func wrapPluginModuleBundle(source []byte) (string, error) {
	ast, err := js.Parse(parse.NewInputBytes(source), js.Options{})
	if err != nil {
		return "", errors.New("模块输出语法无法转换")
	}
	for index, statement := range ast.List {
		if exported, ok := statement.(*js.ExportStmt); ok {
			if exported.Decl != nil || exported.Module != nil {
				return "", errors.New("模块输出含未解析导出")
			}
			var properties []string
			for _, alias := range exported.List {
				if len(alias.Binding) == 0 {
					continue
				}
				key := string(alias.Binding)
				local := alias.Name
				if len(local) == 0 {
					local = alias.Binding
				}
				if strings.HasPrefix(key, "\"") {
					var decoded string
					if json.Unmarshal([]byte(key), &decoded) != nil {
						return "", errors.New("模块导出名无效")
					}
					key = decoded
				}
				encoded, _ := json.Marshal(key)
				properties = append(properties, string(encoded)+":{enumerable:true,get:()=>"+string(local)+"}")
			}
			ast.List[index] = &js.ExprStmt{Value: &js.Var{Data: []byte("Object.defineProperties(__stillwindNamespace,{" + strings.Join(properties, ",") + "})")}}
		}
	}
	var output bytes.Buffer
	ast.JS(&output)
	return "(async function(__stillwindNamespace){\n" + output.String() + "\nreturn Object.preventExtensions(__stillwindNamespace);\n})(Object.create(null))", nil
}

func (host *pluginRuntime) moduleSnapshot() map[string]bool {
	values := make(map[string]bool, len(host.modules.values))
	for name := range host.modules.values {
		values[name] = true
	}
	return values
}

func (host *pluginRuntime) registerModuleTools(base string) error {
	host.modules = newPluginModuleLoader(base)
	vm := host.vm
	for name, global := range map[string]string{"builtin:vue": "Vue", "builtin:yaml": "Plugins.YAML", "builtin:@gui/bridge": "Plugins", "builtin:@gui/utils": "Plugins", "builtin:@gui/stores": "Plugins"} {
		if name == "builtin:vue" {
			host.modules.builtinNames[name] = pluginVueExportNames
			continue
		}
		value, err := vm.RunString(global)
		if err == nil && !goja.IsUndefined(value) && !goja.IsNull(value) {
			host.modules.builtinNames[name] = value.ToObject(vm).Keys()
		}
	}
	if err := vm.Set("__stillwindRegisterModule", func(origin string, value goja.Value) {
		if len(host.modules.values) >= maxPluginModules {
			panic(vm.NewTypeError("模块实例超过 128 个"))
		}
		host.modules.values[origin] = value
		host.modules.generation++
		if host.modules.promises[origin] == nil {
			promise, resolve, _ := vm.NewPromise()
			_ = resolve(value)
			host.modules.promises[origin] = vm.ToValue(promise)
		}
	}); err != nil {
		return err
	}
	if err := vm.Set("__stillwindGetModule", func(origin string) goja.Value {
		value := host.modules.values[origin]
		if value == nil {
			panic(vm.NewTypeError("模块未初始化"))
		}
		return value
	}); err != nil {
		return err
	}
	if err := vm.Set("__stillwindImportMeta", func(origin string) map[string]any {
		return map[string]any{"url": origin, "resolve": func(specifier string) (string, error) { return canonicalPluginModule(specifier, origin) }}
	}); err != nil {
		return err
	}
	if err := vm.Set("__stillwindImport", host.importModule); err != nil {
		return err
	}
	encoded, _ := json.Marshal(base)
	_, err := vm.RunString(`Plugins.importModule = async specifier => globalThis.__stillwindImport(` + string(encoded) + `, specifier); Plugins.registerModule = (name, value) => globalThis.__stillwindRegisterModule("builtin:" + name, value);`)
	return err
}

var pluginVueExportNames = []string{"createApp", "createSSRApp", "h", "render", "ref", "shallowRef", "reactive", "shallowReactive", "readonly", "shallowReadonly", "computed", "watch", "watchEffect", "watchPostEffect", "watchSyncEffect", "nextTick", "onMounted", "onBeforeMount", "onUpdated", "onBeforeUpdate", "onUnmounted", "onBeforeUnmount", "onActivated", "onDeactivated", "onErrorCaptured", "provide", "inject", "defineComponent", "defineAsyncComponent", "getCurrentInstance", "toRef", "toRefs", "unref", "toValue", "isRef", "isReactive", "isReadonly", "isProxy", "toRaw", "markRaw", "proxyRefs", "effectScope", "getCurrentScope", "onScopeDispose", "triggerRef", "customRef", "Fragment", "Teleport", "Transition", "TransitionGroup", "KeepAlive", "Suspense", "Text", "Comment", "compile", "version"}

func transformPluginTaskScript(source, origin string) (string, error) {
	wrapped := "(async function(){\n" + strings.TrimPrefix(source, "\ufeff") + "\n})()"
	text, err := transformPluginModuleSource(wrapped, origin, api.LoaderJS)
	if err != nil {
		return "", err
	}
	return text, nil
}

func (host *pluginRuntime) importModule(base, specifier string, _ ...goja.Value) goja.Value {
	vm := host.vm
	origin, err := canonicalPluginModule(specifier, base)
	if err != nil && host.modules.values["builtin:"+specifier] != nil {
		origin, err = "builtin:"+specifier, nil
	}
	if err != nil {
		promise, _, reject := vm.NewPromise()
		_ = reject(vm.NewGoError(err))
		return vm.ToValue(promise)
	}
	if cached := host.modules.promises[origin]; cached != nil {
		return cached
	}
	promise, resolve, reject := vm.NewPromise()
	result := vm.ToValue(promise)
	host.modules.promises[origin] = result
	if len(host.modules.promises) > maxPluginModules {
		_ = reject(vm.NewGoError(errors.New("模块实例超过 128 个")))
		return result
	}
	ctx := host.ctx
	if ctx == nil {
		ctx = host.resourceCtx
	}
	ctx, cancel := context.WithCancel(ctx)
	stopLifetime := context.AfterFunc(host.resourceCtx, cancel)
	existing := host.moduleSnapshot()
	if host.pending.Add(1) > 32 {
		host.pending.Add(-1)
		cancel()
		stopLifetime()
		_ = reject(vm.NewGoError(errors.New("模块并发操作超过 32 个")))
		return result
	}
	scope := host.eventScope
	if scope != nil && host.ctx == scope.ctx {
		scope.retain()
	} else {
		scope = nil
	}
	request := &pluginModuleRequest{host: host, ctx: ctx, origin: origin, base: base, cancel: cancel, stopLifetime: stopLifetime, scope: scope, resolve: resolve, reject: reject}
	request.compile(existing, host.modules.generation)
	return result
}

type pluginModuleRequest struct {
	host            *pluginRuntime
	ctx             context.Context
	origin, base    string
	cancel          context.CancelFunc
	stopLifetime    func() bool
	scope           *pluginEventScope
	resolve, reject func(any) error
	finishOnce      sync.Once
	code            string
	graph           map[string]bool
	generation      uint64
	buildErr        error
	attempts        int
}

func (request *pluginModuleRequest) finish() {
	request.finishOnce.Do(func() {
		request.host.pending.Add(-1)
		request.cancel()
		request.stopLifetime()
		if request.scope != nil {
			request.scope.release()
		}
	})
}
func (request *pluginModuleRequest) fail(err error) {
	_ = request.reject(request.host.vm.NewGoError(err))
	request.finish()
}

func (request *pluginModuleRequest) compile(existing map[string]bool, generation uint64) {
	host := request.host
	request.attempts++
	request.generation = generation
	go func() {
		request.code, request.graph, request.buildErr = host.modules.buildGraph(request.ctx, request.origin, nil, "", existing)
		select {
		case host.jobs <- request.evaluate:
			host.wakeEvents()
		case <-host.resourceCtx.Done():
			request.finish()
		}
	}()
}

func (request *pluginModuleRequest) evaluate() {
	host := request.host
	if request.ctx.Err() != nil {
		request.fail(request.ctx.Err())
		return
	}
	if request.buildErr != nil {
		request.fail(request.buildErr)
		return
	}
	if !host.canEvaluateModule(request.base) {
		host.modules.queued = append(host.modules.queued, request.evaluate)
		return
	}
	if value := host.modules.values[request.origin]; value != nil {
		_ = request.resolve(value)
		request.finish()
		return
	}
	if request.generation != host.modules.generation {
		if request.attempts >= maxPluginModules {
			request.fail(errors.New("模块图持续变化，请减少并发导入"))
			return
		}
		request.compile(host.moduleSnapshot(), host.modules.generation)
		return
	}
	value, err := host.vm.RunScript("module.js", request.code)
	if err != nil {
		request.fail(errors.New("模块初始化失败"))
		return
	}
	_ = request.resolve(value)
	if err := host.observeModuleEvaluation(request.graph, value, request.finish); err != nil {
		request.fail(err)
	}
}

func (host *pluginRuntime) canEvaluateModule(base string) bool {
	if len(host.modules.evaluations) == 0 {
		return true
	}
	for _, evaluation := range host.modules.evaluations {
		if evaluation.origins[base] {
			return true
		}
	}
	return false
}

func (host *pluginRuntime) observeModuleEvaluation(origins map[string]bool, value goja.Value, complete func()) error {
	evaluation := &pluginModuleEvaluation{origins: origins}
	host.modules.evaluations = append(host.modules.evaluations, evaluation)
	finish := func() {
		for index, candidate := range host.modules.evaluations {
			if candidate == evaluation {
				host.modules.evaluations = append(host.modules.evaluations[:index], host.modules.evaluations[index+1:]...)
				break
			}
		}
		complete()
		queued := host.modules.queued
		host.modules.queued = nil
		for _, job := range queued {
			job()
		}
		host.wakeEvents()
	}
	object := value.ToObject(host.vm)
	then, ok := goja.AssertFunction(object.Get("then"))
	if !ok {
		finish()
		return nil
	}
	callback := host.vm.ToValue(func(call goja.FunctionCall) goja.Value { finish(); return call.Argument(0) })
	if _, err := then(value, callback, callback); err != nil {
		finish()
		return errors.New("模块初始化Promise无效")
	}
	return nil
}

func (host *pluginRuntime) loadPluginModule(ctx context.Context, path string, script []byte, plugin *installedPlugin) (goja.Value, error) {
	origin := pluginModuleOrigin(path, plugin)
	text := strings.TrimPrefix(string(script), "\ufeff")
	host.modules.mu.Lock()
	if host.modules.sources[origin] == nil {
		entry := &pluginModuleSource{ready: make(chan struct{}), text: text, loader: api.LoaderJS}
		close(entry.ready)
		host.modules.sources[origin] = entry
		host.modules.bytes += len(text)
	}
	host.modules.mu.Unlock()
	code, graph, err := host.modules.buildGraph(ctx, origin, &text, legacyPluginHookExport(plugin), host.moduleSnapshot())
	if err != nil {
		return nil, err
	}
	value, err := host.vm.RunScript(path, code)
	if err != nil {
		return nil, scriptExecutionError(ctx, "模块")
	}
	if err := host.observeModuleEvaluation(graph, value, func() {}); err != nil {
		return nil, err
	}
	return host.await(value)
}

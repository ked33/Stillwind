package main

import (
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
	"strconv"
	"strings"
	"sync"
)

type pluginConfiguration struct {
	Key         string `json:"key"`
	Value       any    `json:"value"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Component   string `json:"component"`
	Options     []any  `json:"options"`
}

type installedPlugin struct {
	Name          string
	File          string
	Source        string
	Version       string
	CatalogID     string
	CatalogHash   string
	Disabled      bool
	OnGenerate    bool
	OnSubscribe   bool
	Description   string
	Tags          []string
	Configuration []pluginConfiguration
	Settings      map[string]any
	Triggers      []string
	Menus         map[string]string
	Context       map[string]map[string]string
	Status        int
	CatalogSource string
	ModuleBase    string
}

func (plugin installedPlugin) configurationValues() map[string]any {
	values := make(map[string]any)
	for _, setting := range plugin.Configuration {
		values[setting.Key] = setting.Value
	}
	for key, value := range plugin.Settings {
		values[key] = value
	}
	return values
}

func (plugin installedPlugin) metadata() map[string]any {
	values := plugin.configurationValues()
	id := plugin.CatalogID
	if id == "" {
		id = plugin.File
	}
	path := plugin.File
	if store, err := openPluginLibrary(); err == nil {
		if full, err := store.scriptPath(plugin); err == nil {
			path = full
		}
	}
	values["id"], values["name"], values["version"] = id, plugin.Name, plugin.Version
	values["description"], values["tags"], values["path"], values["url"] = plugin.Description, plugin.Tags, path, plugin.Source
	values["disabled"], values["status"] = plugin.Disabled, plugin.Status
	values["configuration"], values["settings"], values["triggers"] = plugin.Configuration, plugin.configurationValues(), plugin.Triggers
	values["menus"], values["context"] = plugin.Menus, plugin.Context
	return values
}

type pluginLibrary struct {
	manifest string
	plugins  []installedPlugin
}

var pluginManifestMu sync.Mutex

func readPluginManifest(path string) ([]installedPlugin, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var plugins []installedPlugin
	err = json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&plugins)
	return plugins, err
}

// Keep only the disk transaction under this mutex. Plugin Hooks own the VM
// mutex and can save Status, so running JavaScript here would invert the locks.
func (store *pluginLibrary) commitManifest(edit func([]installedPlugin) ([]installedPlugin, error)) error {
	pluginManifestMu.Lock()
	defer pluginManifestMu.Unlock()
	fresh, err := readPluginManifest(store.manifest)
	if err != nil {
		return err
	}
	fresh, err = edit(fresh)
	if err != nil {
		return err
	}
	if err := writeJSON(store.manifest, fresh); err != nil {
		return err
	}
	store.plugins = fresh
	return nil
}

func findPluginFile(plugins []installedPlugin, file string) (int, error) {
	for index := range plugins {
		if plugins[index].File == file {
			return index, nil
		}
	}
	return 0, errors.New("插件已卸载或列表已变化，请刷新列表")
}

func openPluginLibrary() (pluginLibrary, error) {
	path, err := libraryPath()
	if err != nil {
		return pluginLibrary{}, err
	}
	store := pluginLibrary{manifest: filepath.Join(filepath.Dir(path), "plugins", "manifest.json")}
	pluginManifestMu.Lock()
	store.plugins, err = readPluginManifest(store.manifest)
	pluginManifestMu.Unlock()
	return store, err
}

func (store pluginLibrary) summary() string {
	if len(store.plugins) == 0 {
		return "暂无 JavaScript 插件"
	}
	var text strings.Builder
	for index, plugin := range store.plugins {
		state := "已启用"
		if plugin.Disabled {
			state = "已停用"
		}
		if plugin.OnGenerate {
			state += " · onGenerate"
		}
		if plugin.OnSubscribe {
			state += " · onSubscribe"
		}
		if len(plugin.Triggers) > 0 {
			state += " · " + strings.Join(plugin.Triggers, ", ")
		}
		if len(plugin.Configuration) > 0 || len(plugin.Settings) > 0 {
			state += " · 有配置"
		}
		fmt.Fprintf(&text, "%d. %s · %s\n", index+1, plugin.Name, state)
	}
	return strings.TrimSpace(text.String())
}

func (store pluginLibrary) scriptPath(plugin installedPlugin) (string, error) {
	if !filepath.IsLocal(plugin.File) || filepath.Base(plugin.File) != plugin.File || !strings.HasPrefix(plugin.File, "plugin-") || filepath.Ext(plugin.File) != ".js" {
		return "", errors.New("插件文件名无效")
	}
	return filepath.Join(filepath.Dir(store.manifest), plugin.File), nil
}

func (store *pluginLibrary) install(ctx context.Context, path, name string) error {
	return store.installWithCatalog(ctx, path, name, pluginCatalogItem{})
}

func (store *pluginLibrary) installWithCatalog(ctx context.Context, path, name string, entry pluginCatalogItem) error {
	path = strings.TrimSpace(path)
	if len(store.plugins) >= 100 {
		return errors.New("已安装插件达 100 个")
	}
	moduleBase := path
	data, filename, err := readPluginSource(ctx, path, func(final string) { moduleBase = final })
	if err != nil {
		return err
	}
	if entry.ID != "" && !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), entry.Hash) {
		return errors.New("插件内容与索引 SHA-256 不符")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filename
	}
	dir := filepath.Dir(store.manifest)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	output, err := os.CreateTemp(dir, "plugin-*.js")
	if err != nil {
		return err
	}
	_, writeErr := output.Write(data)
	if err := errors.Join(writeErr, output.Close()); err != nil {
		os.Remove(output.Name())
		return err
	}
	plugin := installedPlugin{Name: name, File: filepath.Base(output.Name()), Source: path, Version: entry.Version, CatalogID: entry.ID, CatalogHash: entry.Hash, Description: entry.Description, Tags: entry.Tags, Configuration: entry.Configuration, Menus: entry.Menus, Context: entry.Context}
	plugin.ModuleBase = moduleBase
	plugin.applyCatalogTriggers(entry.Triggers)
	if _, err := store.invokePlugin(ctx, &plugin, "onInstall", []any{}, true); err != nil {
		os.Remove(output.Name())
		forgetPluginRuntime(output.Name())
		return err
	}
	if err := store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
		if len(fresh) >= 100 {
			return nil, errors.New("已安装插件达 100 个")
		}
		for _, existing := range fresh {
			if existing.File == plugin.File || plugin.CatalogID != "" && existing.CatalogID == plugin.CatalogID {
				return nil, errors.New("此插件已安装")
			}
		}
		return append(fresh, plugin), nil
	}); err != nil {
		os.Remove(output.Name())
		forgetPluginRuntime(output.Name())
		return err
	}
	return nil
}

func (store *pluginLibrary) change(number string, remove bool) error {
	return store.changeContext(context.Background(), number, remove)
}

func (store *pluginLibrary) changeContext(ctx context.Context, number string, remove bool) error {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return err
	}
	if !remove {
		hook := "onDisabled"
		if store.plugins[index].Disabled {
			hook = "onEnabled"
		}
		old := store.plugins[index].Disabled
		store.plugins[index].Disabled = !store.plugins[index].Disabled
		if _, err := store.invokePlugin(ctx, &store.plugins[index], hook, []any{}, true); err != nil {
			store.plugins[index].Disabled = old
			return err
		}
		if hook == "onDisabled" {
			if _, err := store.invokePlugin(ctx, &store.plugins[index], "onDispose", []any{}, true); err != nil {
				store.plugins[index].Disabled = old
				return err
			}
			path, _ := store.scriptPath(store.plugins[index])
			forgetPluginRuntime(path)
		}
		file, disabled := store.plugins[index].File, store.plugins[index].Disabled
		if err := store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
			index, err := findPluginFile(fresh, file)
			if err != nil {
				return nil, err
			}
			fresh[index].Disabled = disabled
			return fresh, nil
		}); err != nil {
			store.plugins[index].Disabled = old
			return err
		}
		return nil
	}
	path, err := store.scriptPath(store.plugins[index])
	if err != nil {
		return err
	}
	if !store.plugins[index].Disabled {
		if _, err := store.invokePlugin(ctx, &store.plugins[index], "onDisabled", []any{}, true); err != nil {
			return err
		}
	}
	for _, hook := range []string{"onDispose", "onUninstall"} {
		if _, err := store.invokePlugin(ctx, &store.plugins[index], hook, []any{}, true); err != nil {
			return err
		}
	}
	file := store.plugins[index].File
	if err := store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
		index, err := findPluginFile(fresh, file)
		if err != nil {
			return nil, err
		}
		return append(fresh[:index], fresh[index+1:]...), nil
	}); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("插件已卸载，清理脚本文件失败：%w", err)
	}
	forgetPluginRuntime(path)
	return nil
}

func (store pluginLibrary) run(ctx context.Context, number string) (string, error) {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return "", err
	}
	return store.trigger(ctx, store.plugins[index], "onRun")
}

func (store pluginLibrary) trigger(ctx context.Context, plugin installedPlugin, hook string) (string, error) {
	if plugin.Disabled {
		return "", errors.New("插件已停用")
	}
	output, err := store.invokePlugin(ctx, &plugin, hook, []any{}, false)
	if err != nil {
		return "", err
	}
	return summarizeScriptResult(plugin.Name+" 已完成", output), nil
}

func (store pluginLibrary) invokePlugin(ctx context.Context, plugin *installedPlugin, hook string, args []any, allowMissing bool) ([]byte, error) {
	path, err := store.scriptPath(*plugin)
	if err != nil {
		return nil, err
	}
	previousStatus := plugin.Status
	ctx = context.WithValue(ctx, pluginInvocationKey{}, &pluginInvocation{plugin: plugin, args: args, allowMissing: allowMissing})
	output, err := runJavaScript(ctx, path, hook, "null", false, true)
	if err != nil {
		return nil, err
	}
	if hook == "onRun" || hook == "onTask" || pluginLifecycleHooks[hook] {
		var status int
		if len(output) > 0 && json.Unmarshal(output, &status) == nil {
			plugin.Status = status
		}
	}
	for index := range store.plugins {
		if store.plugins[index].File == plugin.File && previousStatus != plugin.Status {
			store.plugins[index].Status = plugin.Status
			if err := store.saveStatus(plugin.File, plugin.Status); err != nil {
				return nil, err
			}
			break
		}
	}
	return output, nil
}

func (store pluginLibrary) saveStatus(file string, status int) error {
	return store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
		if index, err := findPluginFile(fresh, file); err == nil {
			fresh[index].Status = status
		}
		return fresh, nil
	})
}

func pluginIndex(number string, count int) (int, error) {
	index, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || index < 1 || index > count {
		return 0, errors.New("请输入列表中的插件编号")
	}
	return index - 1, nil
}

func readPluginSource(ctx context.Context, source string, captureBase ...func(string)) ([]byte, string, error) {
	link, err := url.Parse(source)
	var reader io.ReadCloser
	var name string
	if err == nil && (link.Scheme == "https" || link.Scheme == "http") && link.Hostname() != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return nil, "", errors.New("无法建立插件下载请求")
		}
		resp, err := profileClient.Do(req)
		if err != nil {
			return nil, "", errors.New("插件下载失败")
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, "", fmt.Errorf("插件服务器返回 HTTP %d", resp.StatusCode)
		}
		reader, name = resp.Body, filepath.Base(link.Path)
		for _, capture := range captureBase {
			capture(resp.Request.URL.String())
		}
	} else {
		if !filepath.IsAbs(source) {
			return nil, "", errors.New("请输入 JavaScript 文件的绝对路径或 HTTP(S) URL")
		}
		file, err := os.Open(source)
		if err != nil {
			return nil, "", err
		}
		reader, name = file, filepath.Base(source)
		for _, capture := range captureBase {
			capture(source)
		}
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxScriptBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) == 0 || len(data) > maxScriptBytes {
		return nil, "", errors.New("插件为空或超过 1 MiB")
	}
	if err := validatePluginScript(data); err != nil {
		return nil, "", err
	}
	if name == "" || name == "." || name == string(filepath.Separator) || name == "/" {
		name = "JavaScript 插件"
	}
	return data, name, nil
}

func (store pluginLibrary) refresh(ctx context.Context, number string) error {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return err
	}
	return store.refreshPlugin(ctx, store.plugins[index])
}

func (store pluginLibrary) refreshPlugin(ctx context.Context, plugin installedPlugin) error {
	if plugin.Source == "" {
		return errors.New("此插件未登记更新来源，请重新安装")
	}
	moduleBase := plugin.Source
	data, _, err := readPluginSource(ctx, plugin.Source, func(final string) { moduleBase = final })
	if err != nil {
		return err
	}
	if plugin.CatalogID != "" && !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), plugin.CatalogHash) {
		return errors.New("插件内容已变更，请在插件中心确认新版本")
	}
	path, err := store.scriptPath(plugin)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".plugin-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if _, err := store.invokePlugin(ctx, &plugin, "onDispose", []any{}, true); err != nil {
		return err
	}
	defer forgetPluginRuntime(path)
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
		index, err := findPluginFile(fresh, plugin.File)
		if err != nil {
			return nil, err
		}
		fresh[index].ModuleBase = moduleBase
		return fresh, nil
	})
}

func (store pluginLibrary) refreshAll(ctx context.Context) (string, error) {
	var updated, failed, skipped int
	for _, plugin := range store.plugins {
		if ctx.Err() != nil {
			break
		}
		if plugin.Source == "" {
			skipped++
			continue
		}
		if err := store.refreshPlugin(ctx, plugin); err != nil {
			failed++
		} else {
			updated++
		}
	}
	summary := fmt.Sprintf("插件更新成功 %d 个，失败 %d 个，未登记来源 %d 个", updated, failed, skipped)
	if ctx.Err() != nil {
		summary += " · 已停止剩余更新"
	}
	return summary, nil
}

func (store *pluginLibrary) configureHooks(number, hooks string) error {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return err
	}
	var generate, subscribe bool
	var triggers []string
	for _, hook := range strings.Fields(hooks) {
		switch hook {
		case "onGenerate":
			generate = true
		case "onSubscribe":
			subscribe = true
		default:
			if !pluginLifecycleHooks[hook] {
				return errors.New("插件触发器无效，请使用受支持的应用或核心事件")
			}
			triggers = append(triggers, hook)
		}
	}
	file := store.plugins[index].File
	return store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
		index, err := findPluginFile(fresh, file)
		if err != nil {
			return nil, err
		}
		fresh[index].OnGenerate, fresh[index].OnSubscribe, fresh[index].Triggers = generate, subscribe, triggers
		return fresh, nil
	})
}

var pluginLifecycleHooks = map[string]bool{
	"onStartup": true, "onShutdown": true, "onReady": true, "onReload": true,
	"onCoreStarted": true, "onCoreStopped": true, "onBeforeCoreStart": true, "onBeforeCoreStop": true,
	"onTrayUpdate": true,
}

var pluginCatalogTriggerNames = map[string]string{
	"on::generate": "onGenerate", "on::subscribe": "onSubscribe",
	"on::startup": "onStartup", "on::shutdown": "onShutdown", "on::ready": "onReady", "on::reload": "onReload",
	"on::core::started": "onCoreStarted", "on::core::stopped": "onCoreStopped",
	"on::before::core::start": "onBeforeCoreStart", "on::before::core::stop": "onBeforeCoreStop",
	"on::tray::update": "onTrayUpdate",
}

func (plugin *installedPlugin) applyCatalogTriggers(triggers []string) {
	plugin.Triggers = nil
	plugin.OnGenerate, plugin.OnSubscribe = false, false
	for _, trigger := range triggers {
		if mapped := pluginCatalogTriggerNames[trigger]; mapped != "" {
			trigger = mapped
		}
		switch trigger {
		case "onGenerate":
			plugin.OnGenerate = true
		case "onSubscribe":
			plugin.OnSubscribe = true
		default:
			if pluginLifecycleHooks[trigger] {
				plugin.Triggers = append(plugin.Triggers, trigger)
			}
		}
	}
}

func (store *pluginLibrary) configureSettings(ctx context.Context, number, raw string) error {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return err
	}
	if len(raw) > maxScriptBytes {
		return errors.New("插件设置超过 1 MiB")
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil || settings == nil {
		return errors.New("插件设置需要 JSON 对象")
	}
	plugin := &store.plugins[index]
	oldSettings, oldValues := plugin.Settings, plugin.configurationValues()
	plugin.Settings = settings
	if _, err := store.invokePlugin(ctx, plugin, "onConfigure", []any{plugin.configurationValues(), oldValues}, true); err != nil {
		plugin.Settings = oldSettings
		return err
	}
	file := plugin.File
	if err := store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
		index, err := findPluginFile(fresh, file)
		if err != nil {
			return nil, err
		}
		fresh[index].Settings = settings
		return fresh, nil
	}); err != nil {
		plugin.Settings = oldSettings
		return err
	}
	return nil
}

func (store pluginLibrary) settingsSummary(number string) (string, error) {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(store.plugins[index].configurationValues(), "", "  ")
	return string(data), err
}

func (store *pluginLibrary) move(number string, delta int) error {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return err
	}
	file := store.plugins[index].File
	return store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
		index, err := findPluginFile(fresh, file)
		if err != nil {
			return nil, err
		}
		target := index + delta
		if target < 0 || target >= len(fresh) {
			return nil, errors.New("插件已到列表边界")
		}
		fresh[index], fresh[target] = fresh[target], fresh[index]
		return fresh, nil
	})
}

func (store pluginLibrary) invokeLifecycle(ctx context.Context, hook string) error {
	if !pluginLifecycleHooks[hook] || hook == "onBeforeCoreStart" || hook == "onTrayUpdate" {
		return errors.New("应用插件事件无效")
	}
	var failures []error
	for index := range store.plugins {
		plugin := &store.plugins[index]
		if plugin.Disabled {
			continue
		}
		enabled := false
		for _, selected := range plugin.Triggers {
			if selected == hook {
				enabled = true
				break
			}
		}
		if !enabled {
			continue
		}
		if _, err := store.invokePlugin(ctx, plugin, hook, []any{}, false); err != nil {
			failures = append(failures, fmt.Errorf("%s · %s：%w", plugin.Name, hook, err))
		}
	}
	return errors.Join(failures...)
}

func invokePluginLifecycle(ctx context.Context, hook string) error {
	store, err := openPluginLibrary()
	if err != nil {
		return err
	}
	return store.invokeLifecycle(ctx, hook)
}

func disposePluginRuntimes(ctx context.Context) error {
	store, err := openPluginLibrary()
	if err != nil {
		return err
	}
	var failures []error
	for index := range store.plugins {
		plugin := &store.plugins[index]
		path, err := store.scriptPath(*plugin)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		pluginRuntimes.Lock()
		loaded := pluginRuntimes.items[filepath.Clean(path)] != nil
		pluginRuntimes.Unlock()
		if loaded {
			if _, err := store.invokePlugin(ctx, plugin, "onDispose", []any{}, true); err != nil {
				failures = append(failures, err)
			}
			forgetPluginRuntime(path)
		}
	}
	return errors.Join(failures...)
}

func (store pluginLibrary) transformBeforeCoreStart(ctx context.Context, config map[string]any, profile any) (map[string]any, error) {
	for index := range store.plugins {
		plugin := &store.plugins[index]
		if plugin.Disabled {
			continue
		}
		enabled := false
		for _, selected := range plugin.Triggers {
			if selected == "onBeforeCoreStart" {
				enabled = true
				break
			}
		}
		if !enabled {
			continue
		}
		output, err := store.invokePlugin(ctx, plugin, "onBeforeCoreStart", []any{config, profile}, false)
		if err != nil {
			return nil, fmt.Errorf("%s · onBeforeCoreStart：%w", plugin.Name, err)
		}
		var transformed map[string]any
		if err := json.Unmarshal(output, &transformed); err != nil || len(transformed) == 0 {
			return nil, errors.New("onBeforeCoreStart 必须返回非空配置对象")
		}
		config = transformed
	}
	return config, nil
}

func (store pluginLibrary) transformTray(ctx context.Context, tray map[string]any, menus []map[string]any) (map[string]any, []map[string]any, error) {
	for index := range store.plugins {
		plugin := &store.plugins[index]
		if plugin.Disabled {
			continue
		}
		enabled := false
		for _, selected := range plugin.Triggers {
			if selected == "onTrayUpdate" {
				enabled = true
				break
			}
		}
		if !enabled {
			continue
		}
		output, err := store.invokePlugin(ctx, plugin, "onTrayUpdate", []any{tray, menus}, false)
		if err != nil {
			return nil, nil, fmt.Errorf("%s · onTrayUpdate：%w", plugin.Name, err)
		}
		var result struct {
			Tray  map[string]any   `json:"tray"`
			Menus []map[string]any `json:"menus"`
		}
		if err := json.Unmarshal(output, &result); err != nil || result.Tray == nil || result.Menus == nil {
			return nil, nil, errors.New("onTrayUpdate 必须返回 tray 和 menus")
		}
		tray, menus = result.Tray, result.Menus
	}
	return tray, menus, nil
}

func (store pluginLibrary) runMenu(ctx context.Context, number, menu string, args []any) (string, error) {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return "", err
	}
	plugin := &store.plugins[index]
	if plugin.Disabled {
		return "", errors.New("插件已停用")
	}
	hook := plugin.Menus[menu]
	if !pluginIdentifier.MatchString(hook) {
		return "", errors.New("未找到插件菜单")
	}
	output, err := store.invokePlugin(ctx, plugin, hook, args, false)
	if err != nil {
		return "", err
	}
	return summarizeScriptResult(plugin.Name+" 已完成", output), nil
}

func (store pluginLibrary) runContextMenu(ctx context.Context, number, scope, menu string, args []any) (string, error) {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return "", err
	}
	plugin := &store.plugins[index]
	if plugin.Disabled {
		return "", errors.New("插件已停用")
	}
	hook := plugin.Context[scope][menu]
	if !pluginIdentifier.MatchString(hook) {
		return "", errors.New("未找到插件上下文菜单")
	}
	output, err := store.invokePlugin(ctx, plugin, hook, args, false)
	if err != nil {
		return "", err
	}
	return summarizeScriptResult(plugin.Name+" 已完成", output), nil
}

func (store pluginLibrary) transformProfile(ctx context.Context, data []byte, subscription bool) ([]byte, bool, error) {
	hook := "onGenerate"
	transform := generateProfile
	if subscription {
		hook, transform = "onSubscribe", processSubscription
	}
	changed := false
	for index := range store.plugins {
		plugin := &store.plugins[index]
		enabled := plugin.OnGenerate
		if subscription {
			enabled = plugin.OnSubscribe
		}
		if plugin.Disabled || !enabled {
			continue
		}
		path, err := store.scriptPath(*plugin)
		if err != nil {
			return nil, false, err
		}
		pluginCtx := context.WithValue(ctx, pluginInvocationKey{}, &pluginInvocation{plugin: plugin})
		previousStatus := plugin.Status
		data, err = transform(pluginCtx, path, data)
		if err != nil {
			return nil, false, fmt.Errorf("%s · %s：%w", plugin.Name, hook, err)
		}
		if previousStatus != plugin.Status {
			if err := store.saveStatus(plugin.File, plugin.Status); err != nil {
				return nil, false, err
			}
		}
		changed = true
	}
	return data, changed, nil
}

func runScheduledPlugin(ctx context.Context, file string) (string, error) {
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	for _, plugin := range store.plugins {
		if plugin.File != file {
			continue
		}
		return store.trigger(ctx, plugin, "onTask")
	}
	return "", errors.New("计划任务引用的插件已卸载")
}

const defaultPluginCatalogURL = "https://raw.githubusercontent.com/GUI-for-Cores/Plugin-Hub/main/plugins/generic.json"

type pluginCatalogItem struct {
	ID, Name, Version, URL, Description, Hash string
	Tags                                      []string
	Deprecated                                bool
	Configuration                             []pluginConfiguration
	Triggers                                  []string
	Menus                                     map[string]string
	Context                                   map[string]map[string]string
}

func pluginCatalogPath() (string, error) {
	path, err := libraryPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "plugin-catalogs.json"), nil
}

func readPluginCatalogs() (map[string][]pluginCatalogItem, error) {
	catalogs := make(map[string][]pluginCatalogItem)
	path, err := pluginCatalogPath()
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return catalogs, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if err := json.NewDecoder(io.LimitReader(file, 16<<20)).Decode(&catalogs); err != nil {
		return nil, err
	}
	if catalogs == nil {
		return nil, errors.New("插件中心缓存无效")
	}
	return catalogs, nil
}

func catalogHTTPS(raw string) bool {
	link, err := url.Parse(raw)
	return err == nil && link.Scheme == "https" && link.Hostname() != "" && link.User == nil
}

func refreshPluginCatalog(ctx context.Context, source string) (string, error) {
	if !catalogHTTPS(source) {
		return "", errors.New("插件中心源需要 HTTPS URL")
	}
	catalogs, err := readPluginCatalogs()
	if err != nil {
		return "", err
	}
	if _, exists := catalogs[source]; !exists && len(catalogs) >= 8 {
		return "", errors.New("插件中心最多保留 8 个源")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return "", errors.New("插件中心请求无效")
	}
	if req.URL.Hostname() == "api.github.com" {
		req.Header.Set("Accept", "application/vnd.github.raw+json")
	}
	resp, err := profileClient.Do(req)
	if err != nil {
		return "", errors.New("插件中心下载失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !catalogHTTPS(resp.Request.URL.String()) {
		return "", fmt.Errorf("插件中心下载失败（HTTP %d）", resp.StatusCode)
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var entries []pluginCatalogItem
	if err != nil || len(data) > limit || json.Unmarshal(data, &entries) != nil || entries == nil {
		return "", errors.New("插件中心索引无效")
	}
	old := make(map[string]pluginCatalogItem)
	for _, entry := range catalogs[source] {
		old[entry.ID] = entry
	}
	seen := make(map[string]struct{})
	var added, updated int
	for _, entry := range entries {
		if entry.ID == "" || entry.Name == "" {
			return "", errors.New("插件中心索引缺少 ID 或名称")
		}
		if _, duplicate := seen[entry.ID]; duplicate {
			return "", errors.New("插件中心索引含重复 ID")
		}
		seen[entry.ID] = struct{}{}
		if prior, ok := old[entry.ID]; !ok {
			added++
		} else if prior.Version != entry.Version || prior.Hash != entry.Hash || prior.Deprecated != entry.Deprecated {
			updated++
		}
		delete(old, entry.ID)
	}
	path, err := pluginCatalogPath()
	if err != nil {
		return "", err
	}
	catalogs[source] = entries
	if err := writeJSON(path, catalogs); err != nil {
		return "", err
	}
	return fmt.Sprintf("索引共 %d 项，新增 %d 项，移除 %d 项，更新 %d 项", len(entries), added, len(old), updated), nil
}

func searchPluginCatalog(source, query string) (string, error) {
	catalogs, err := readPluginCatalogs()
	if err != nil {
		return "", err
	}
	items, ok := catalogs[source]
	if !ok {
		return "", errors.New("请先更新这个插件源")
	}
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	installed := make(map[string]installedPlugin)
	for _, plugin := range store.plugins {
		installed[plugin.CatalogID] = plugin
	}
	query = strings.ToLower(strings.TrimSpace(query))
	var output strings.Builder
	count := 0
	for _, item := range items {
		if !strings.Contains(strings.ToLower(item.ID+" "+item.Name+" "+item.Description+" "+strings.Join(item.Tags, " ")), query) {
			continue
		}
		count++
		if count > 60 {
			continue
		}
		state := ""
		if item.Deprecated {
			state += " · 已废弃"
		}
		if plugin, ok := installed[item.ID]; ok {
			state += " · 已安装 " + plugin.Version
			if plugin.Version != item.Version {
				state += " · 版本不同"
			}
		}
		fmt.Fprintf(&output, "%s · %s · %s%s\n", item.ID, item.Name, item.Version, state)
	}
	if count == 0 {
		return "没有匹配的插件", nil
	}
	if count > 60 {
		fmt.Fprintf(&output, "共 %d 项，请缩小搜索范围", count)
	}
	return output.String(), nil
}

func (store *pluginLibrary) installCatalogPlugin(ctx context.Context, source, id string) error {
	catalogs, err := readPluginCatalogs()
	if err != nil {
		return err
	}
	for _, item := range catalogs[source] {
		if item.ID != strings.TrimSpace(id) {
			continue
		}
		if item.Deprecated || !catalogHTTPS(item.URL) || len(item.Hash) != 64 {
			return errors.New("此条目已废弃或缺少可校验的 HTTPS 下载地址")
		}
		for _, plugin := range store.plugins {
			if plugin.CatalogID == item.ID {
				return errors.New("此插件已安装")
			}
		}
		if err := store.installWithCatalog(ctx, item.URL, item.Name, item); err != nil {
			return err
		}
		return store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
			for index := range fresh {
				if fresh[index].CatalogID == item.ID {
					fresh[index].CatalogSource = source
					return fresh, nil
				}
			}
			return nil, errors.New("安装的插件已移除")
		})
	}
	return errors.New("未在所选插件源找到此条目")
}

func (store *pluginLibrary) updateCatalogPlugin(ctx context.Context, source, id string) error {
	catalogs, err := readPluginCatalogs()
	if err != nil {
		return err
	}
	var selected *pluginCatalogItem
	for index := range catalogs[source] {
		if catalogs[source][index].ID == strings.TrimSpace(id) {
			selected = &catalogs[source][index]
			break
		}
	}
	if selected == nil || selected.Deprecated || !catalogHTTPS(selected.URL) || len(selected.Hash) != 64 {
		return errors.New("未找到可校验的新插件版本")
	}
	for index := range store.plugins {
		plugin := &store.plugins[index]
		if plugin.CatalogID != selected.ID {
			continue
		}
		moduleBase := selected.URL
		data, _, err := readPluginSource(ctx, selected.URL, func(final string) { moduleBase = final })
		if err != nil {
			return err
		}
		if !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(data)), selected.Hash) {
			return errors.New("插件内容与索引 SHA-256 不符")
		}
		path, err := store.scriptPath(*plugin)
		if err != nil {
			return err
		}
		oldPlugin := *plugin
		oldData, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if _, err := store.invokePlugin(ctx, plugin, "onDispose", []any{}, true); err != nil {
			return err
		}
		defer forgetPluginRuntime(path)
		if err := writePluginFile(path, data); err != nil {
			return err
		}
		plugin.Name, plugin.Version, plugin.Source, plugin.CatalogHash = selected.Name, selected.Version, selected.URL, selected.Hash
		plugin.Description, plugin.Tags, plugin.Configuration = selected.Description, selected.Tags, selected.Configuration
		plugin.Menus, plugin.Context = selected.Menus, selected.Context
		file := plugin.File
		if err := store.commitManifest(func(fresh []installedPlugin) ([]installedPlugin, error) {
			index, err := findPluginFile(fresh, file)
			if err != nil {
				return nil, err
			}
			fresh[index].Name, fresh[index].Version, fresh[index].Source, fresh[index].CatalogHash = selected.Name, selected.Version, selected.URL, selected.Hash
			fresh[index].Description, fresh[index].Tags, fresh[index].Configuration = selected.Description, selected.Tags, selected.Configuration
			fresh[index].Menus, fresh[index].Context = selected.Menus, selected.Context
			fresh[index].CatalogSource = source
			fresh[index].ModuleBase = moduleBase
			return fresh, nil
		}); err != nil {
			*plugin = oldPlugin
			return errors.Join(err, writePluginFile(path, oldData))
		}
		return nil
	}
	return errors.New("此插件尚未安装")
}

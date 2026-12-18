package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dop251/goja"
)

func (store pluginLibrary) sourceText(number string) (string, error) {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return "", err
	}
	path, err := store.scriptPath(store.plugins[index])
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(data) > maxScriptBytes {
		return "", errors.New("插件源码超过 1 MiB")
	}
	return string(data), nil
}

func (store pluginLibrary) editSource(ctx context.Context, number, source string) error {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return err
	}
	if len(source) > maxScriptBytes {
		return errors.New("插件源码超过 1 MiB")
	}
	if err := validatePluginScript([]byte(source)); err != nil {
		return err
	}
	plugin := store.plugins[index]
	path, err := store.scriptPath(plugin)
	if err != nil {
		return err
	}
	if _, err := store.invokePlugin(ctx, &plugin, "onDispose", []any{}, true); err != nil {
		return err
	}
	forgetPluginRuntime(path)
	return writePluginFile(path, []byte(source))
}

func (store pluginLibrary) previewSource(ctx context.Context, number, source, hook string, args []any) (string, error) {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return "", err
	}
	if len(source) > maxScriptBytes || !pluginIdentifier.MatchString(hook) {
		return "", errors.New("预览源码或事件无效")
	}
	if err := validatePluginScript([]byte(source)); err != nil {
		return "", err
	}
	plugin := store.plugins[index]
	path, err := store.scriptPath(plugin)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".plugin-preview-*.js")
	if err != nil {
		return "", err
	}
	previewPath := file.Name()
	defer os.Remove(previewPath)
	if _, err := file.WriteString(source); err != nil {
		file.Close()
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	defer forgetPluginRuntime(previewPath)
	ctx = context.WithValue(ctx, pluginInvocationKey{}, &pluginInvocation{plugin: &plugin, args: args})
	data, err := runJavaScript(ctx, previewPath, hook, "null", false, true)
	if err != nil {
		return "", err
	}
	return summarizeScriptResult("预览完成", data), nil
}

func (host *pluginRuntime) serializeMenuCallbacks(value goja.Value, path string, depth int) (goja.Value, error) {
	if depth > 20 {
		return nil, errors.New("插件菜单嵌套超过 20 层")
	}
	if callback, ok := goja.AssertFunction(value); ok {
		id := host.menuCallbackKeys[path]
		if id == "" {
			if len(host.menuCallbacks) >= 1024 {
				return nil, errors.New("插件菜单回调超过 1024 个")
			}
			host.nextMenuCallback++
			id = strconv.FormatUint(host.nextMenuCallback, 36)
			host.menuCallbackKeys[path] = id
		}
		host.menuCallbacks[id] = callback
		return host.vm.ToValue("plugin-callback:" + host.pluginFile + ":" + id), nil
	}
	object, ok := value.(*goja.Object)
	if !ok {
		return value, nil
	}
	output := host.vm.NewObject()
	if object.ClassName() == "Array" {
		output = host.vm.NewArray()
	}
	for _, key := range object.Keys() {
		field, err := host.serializeMenuCallbacks(object.Get(key), path+"."+key, depth+1)
		if err != nil {
			return nil, err
		}
		if err := output.Set(key, field); err != nil {
			return nil, err
		}
	}
	return output, nil
}

func runPluginMenuCallback(ctx context.Context, file, id string, args []any) (string, error) {
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	index, err := findPluginFile(store.plugins, file)
	if err != nil {
		return "", err
	}
	plugin := store.plugins[index]
	if plugin.Disabled {
		return "", errors.New("插件已停用")
	}
	path, err := store.scriptPath(plugin)
	if err != nil {
		return "", err
	}
	pluginRuntimes.Lock()
	host := pluginRuntimes.items[filepath.Clean(path)]
	pluginRuntimes.Unlock()
	if host == nil {
		return "", errors.New("插件菜单已过期，请刷新托盘")
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	callback := host.menuCallbacks[id]
	if callback == nil || host.closed.Load() {
		return "", errors.New("插件菜单回调已过期")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(host.resourceCtx, cancel)
	defer stop()
	var output []byte
	var callbackErr error
	host.runEventLocked(ctx, func() {
		_ = host.vm.Set("__stillwindMetadata", plugin.metadata())
		values := make([]goja.Value, len(args))
		for index, value := range args {
			values[index] = host.vm.ToValue(value)
		}
		result, err := callback(goja.Undefined(), values...)
		if err == nil {
			result, err = host.await(result)
		}
		if err != nil {
			callbackErr = errors.New("插件菜单回调执行失败")
			return
		}
		_ = host.vm.Set("__stillwindMenuResult", result)
		encoded, err := host.vm.RunString("JSON.stringify(__stillwindMenuResult)")
		if err != nil {
			callbackErr = err
			return
		}
		if !goja.IsUndefined(encoded) {
			output = []byte(encoded.String())
			if len(output) > maxProfileBytes {
				callbackErr = errors.New("插件菜单输出超过 8 MiB")
			}
		}
	})
	if callbackErr != nil {
		return "", callbackErr
	}
	return summarizeScriptResult(plugin.Name+" 已完成", output), nil
}

func refreshSelectedPlugins(ctx context.Context, files []string) (string, error) {
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	selected := make(map[string]bool)
	for _, file := range files {
		selected[file] = true
	}
	catalogs, err := readPluginCatalogs()
	if err != nil {
		return "", err
	}
	var updated, failed, skipped int
	refreshed := make(map[string]bool)
	for _, plugin := range store.plugins {
		if len(selected) > 0 && !selected[plugin.File] && !selected[plugin.CatalogID] {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if plugin.Source == "" {
			skipped++
			continue
		}
		if plugin.CatalogID != "" {
			source := plugin.CatalogSource
			if source == "" {
				for candidate, entries := range catalogs {
					for _, entry := range entries {
						if entry.ID == plugin.CatalogID {
							source = candidate
							break
						}
					}
					if source != "" {
						break
					}
				}
			}
			if source == "" {
				failed++
				continue
			}
			if !refreshed[source] {
				if _, err := refreshPluginCatalog(ctx, source); err != nil {
					failed++
					continue
				}
				refreshed[source] = true
			}
			fresh, err := openPluginLibrary()
			if err == nil {
				err = fresh.updateCatalogPlugin(ctx, source, plugin.CatalogID)
			}
			if err != nil {
				failed++
			} else {
				updated++
			}
		} else if err := store.refreshPlugin(ctx, plugin); err != nil {
			failed++
		} else {
			updated++
		}
	}
	message := fmt.Sprintf("插件更新成功 %d 个，失败 %d 个，未登记来源 %d 个", updated, failed, skipped)
	if ctx.Err() != nil {
		message += " · 已停止剩余更新"
	}
	return strings.TrimSpace(message), nil
}

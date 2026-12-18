package main

import (
	"context"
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
)

type installedPlugin struct {
	Name     string
	File     string
	Source   string
	Disabled bool
	OnGenerate bool
	OnSubscribe bool
}

type pluginLibrary struct {
	manifest string
	plugins  []installedPlugin
}

func openPluginLibrary() (pluginLibrary, error) {
	path, err := libraryPath()
	if err != nil {
		return pluginLibrary{}, err
	}
	store := pluginLibrary{manifest: filepath.Join(filepath.Dir(path), "plugins", "manifest.json")}
	file, err := os.Open(store.manifest)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return store, err
	}
	defer file.Close()
	err = json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&store.plugins)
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
	path = strings.TrimSpace(path)
	if len(store.plugins) >= 100 {
		return errors.New("已安装插件达 100 个")
	}
	data, filename, err := readPluginSource(ctx, path)
	if err != nil {
		return err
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
	store.plugins = append(store.plugins, installedPlugin{Name: name, File: filepath.Base(output.Name()), Source: path})
	if err := writeJSON(store.manifest, store.plugins); err != nil {
		os.Remove(output.Name())
		return err
	}
	return nil
}

func (store *pluginLibrary) change(number string, remove bool) error {
	index, err := pluginIndex(number, len(store.plugins))
	if err != nil {
		return err
	}
	if !remove {
		store.plugins[index].Disabled = !store.plugins[index].Disabled
		return writeJSON(store.manifest, store.plugins)
	}
	path, err := store.scriptPath(store.plugins[index])
	if err != nil {
		return err
	}
	store.plugins = append(store.plugins[:index], store.plugins[index+1:]...)
	if err := writeJSON(store.manifest, store.plugins); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("插件已卸载，清理脚本文件失败：%w", err)
	}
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
	path, err := store.scriptPath(plugin)
	if err != nil {
		return "", err
	}
	output, err := runJavaScript(ctx, path, hook, "null", false, true)
	if err != nil {
		return "", err
	}
	return summarizeScriptResult(plugin.Name+" 已完成", output), nil
}

func pluginIndex(number string, count int) (int, error) {
	index, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || index < 1 || index > count {
		return 0, errors.New("请输入列表中的插件编号")
	}
	return index - 1, nil
}

func readPluginSource(ctx context.Context, source string) ([]byte, string, error) {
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
	} else {
		if !filepath.IsAbs(source) {
			return nil, "", errors.New("请输入 JavaScript 文件的绝对路径或 HTTP(S) URL")
		}
		file, err := os.Open(source)
		if err != nil {
			return nil, "", err
		}
		reader, name = file, filepath.Base(source)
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
	data, _, err := readPluginSource(ctx, plugin.Source)
	if err != nil {
		return err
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
	return os.Rename(file.Name(), path)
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
	for _, hook := range strings.Fields(hooks) {
		switch hook {
		case "onGenerate":
			generate = true
		case "onSubscribe":
			subscribe = true
		default:
			return errors.New("触发器仅支持 onGenerate 和 onSubscribe，以空格分隔")
		}
	}
	store.plugins[index].OnGenerate = generate
	store.plugins[index].OnSubscribe = subscribe
	return writeJSON(store.manifest, store.plugins)
}

func (store pluginLibrary) transformProfile(ctx context.Context, data []byte, subscription bool) ([]byte, bool, error) {
	hook := "onGenerate"
	transform := generateProfile
	if subscription {
		hook, transform = "onSubscribe", processSubscription
	}
	changed := false
	for _, plugin := range store.plugins {
		enabled := plugin.OnGenerate
		if subscription {
			enabled = plugin.OnSubscribe
		}
		if plugin.Disabled || !enabled {
			continue
		}
		path, err := store.scriptPath(plugin)
		if err != nil {
			return nil, false, err
		}
		data, err = transform(ctx, path, data)
		if err != nil {
			return nil, false, fmt.Errorf("%s · %s：%w", plugin.Name, hook, err)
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

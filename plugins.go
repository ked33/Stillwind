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
)

type installedPlugin struct {
	Name     string
	File     string
	Source   string
	Version string
	CatalogID string
	CatalogHash string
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
	return store.installWithCatalog(ctx, path, name, pluginCatalogItem{})
}

func (store *pluginLibrary) installWithCatalog(ctx context.Context, path, name string, entry pluginCatalogItem) error {
	path = strings.TrimSpace(path)
	if len(store.plugins) >= 100 {
		return errors.New("已安装插件达 100 个")
	}
	data, filename, err := readPluginSource(ctx, path)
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
	store.plugins = append(store.plugins, installedPlugin{Name: name, File: filepath.Base(output.Name()), Source: path, Version: entry.Version, CatalogID: entry.ID, CatalogHash: entry.Hash})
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

const defaultPluginCatalogURL = "https://raw.githubusercontent.com/GUI-for-Cores/Plugin-Hub/main/plugins/generic.json"

type pluginCatalogItem struct {
	ID, Name, Version, URL, Description, Hash string
	Tags []string
	Deprecated bool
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
		return store.installWithCatalog(ctx, item.URL, item.Name, item)
	}
	return errors.New("未在所选插件源找到此条目")
}

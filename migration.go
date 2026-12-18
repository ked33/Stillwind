package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

type legacyMigrationProfile struct {
	Profile       savedProfile
	Data          []byte // Converted link lists and GUI profiles need a new file.
	GenerateCode  []byte
	SubscribeCode []byte
}

type legacyMigrationPlugin struct {
	ID       string
	Plugin   installedPlugin
	Data     []byte
	Metadata map[string]any
}

type legacyMigrationTask struct {
	Task     scheduledTask
	Code     []byte
	PluginID string
}

type legacyMigrationPlan struct {
	Source   string
	Profiles []legacyMigrationProfile
	Rules    []ruleSet
	Plugins  []legacyMigrationPlugin
	Tasks    []legacyMigrationTask
	Warnings []string
	Original map[string][]byte
}

// Preview reads only the selected file or known manifests in the selected directory.
// It performs no download, plugin execution, writes, or recursive directory scan.
func previewLegacyMigration(path string) (legacyMigrationPlan, error) {
	plan := legacyMigrationPlan{Original: make(map[string][]byte)}
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) {
		return plan, errors.New("请选择旧数据目录或最终 YAML 的绝对路径")
	}
	info, err := os.Stat(path)
	if err != nil {
		return plan, err
	}
	plan.Source = filepath.Clean(path)
	if !info.IsDir() {
		if err := plan.addProfile(path, filepath.Base(path), "", subscriptionOptions{}, subscriptionStats{}, false); err != nil {
			return plan, err
		}
		return plan, nil
	}
	// Accept either the data directory or the installation directory explicitly chosen.
	base := path
	if stat, err := os.Stat(filepath.Join(path, "data")); err == nil && stat.IsDir() {
		base = filepath.Join(path, "data")
	}
	plan.Source = base
	for _, relative := range []string{filepath.Join("mihomo", "config.yaml"), "config.yaml"} {
		candidate := filepath.Join(base, relative)
		if _, err := os.Stat(candidate); err == nil {
			if err := plan.addProfile(candidate, "旧版最终配置", "", subscriptionOptions{}, subscriptionStats{}, false); err != nil {
				plan.Warnings = append(plan.Warnings, "最终配置无法读取或解析，未登记")
			}
		}
	}
	for _, name := range []string{"profiles.yaml", "subscribes.yaml", "rulesets.yaml", "plugins.yaml", "scheduledtasks.yaml", "user.yaml", "settings.yaml"} {
		data, err := readProfileBytes(filepath.Join(base, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return plan, fmt.Errorf("读取 %s 失败", name)
		}
		plan.Original[name] = data
		if name == "profiles.yaml" || name == "settings.yaml" || name == "user.yaml" {
			if name != "profiles.yaml" {
				plan.Warnings = append(plan.Warnings, name+" 保留原文；应用设置需在原生设置中重新确认")
			}
			continue
		}
		var rows []map[string]any
		if err := yaml.Unmarshal(data, &rows); err != nil || len(rows) > 1000 {
			return plan, fmt.Errorf("%s 必须为不超过 1000 项的 YAML 列表", name)
		}
		for i, row := range rows {
			switch name {
			case "subscribes.yaml":
				plan.previewSubscription(base, row, i)
			case "rulesets.yaml":
				plan.previewRuleSet(base, row, i)
			case "plugins.yaml":
				plan.previewPlugin(base, row, i)
			case "scheduledtasks.yaml":
				plan.previewTask(row, i)
			}
		}
	}
	if data := plan.Original["profiles.yaml"]; len(data) != 0 {
		var rows []map[string]any
		if err := yaml.Unmarshal(data, &rows); err != nil || len(rows) > 1000 {
			return plan, errors.New("旧 profiles.yaml 不是有效配置列表")
		}
		for i, row := range rows {
			generated, err := generateLegacyGUIProfile(base, row, plan.Original)
			if err != nil {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("GUI 配置 %d 无法完整还原：%v；保留原文，请导出最终 YAML", i+1, err))
				continue
			}
			entry := legacyMigrationProfile{Profile: savedProfile{Name: legacyString(row, "name")}, Data: generated}
			if script, ok := row["scriptConfig"].(map[string]any); ok {
				entry.GenerateCode = []byte(legacyString(script, "code"))
			}
			if len(entry.GenerateCode) != 0 {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("GUI 配置 %d 的生成脚本保存但未执行，刷新前确认旧宿主 API 兼容", i+1))
			}
			plan.Profiles = append(plan.Profiles, entry)
		}
	}
	if len(plan.Profiles)+len(plan.Rules)+len(plan.Plugins)+len(plan.Tasks) == 0 && len(plan.Original) == 0 {
		return plan, errors.New("所选目录未发现已知旧版清单或最终配置")
	}
	plan.Warnings = append(plan.Warnings, "登记的原始 YAML 和本地规则仍依赖旧目录，保留全部字段及相对引用；备份只包含 Stillwind 数据目录")
	return plan, nil
}

func legacyString(row map[string]any, key string) string {
	value, _ := row[key].(string)
	return value
}

func legacyBool(row map[string]any, key string) bool {
	value, _ := row[key].(bool)
	return value
}

func legacyInt(row map[string]any, key string) int64 {
	switch value := row[key].(type) {
	case int:
		return int64(value)
	case int64:
		return value
	case uint64:
		if value <= 1<<63-1 {
			return int64(value)
		}
	case float64:
		return int64(value)
	}
	return 0
}

func legacyPath(base, value string) string {
	if value == "" || filepath.IsAbs(value) {
		return value
	}
	value = filepath.FromSlash(value)
	if strings.HasPrefix(value, "data"+string(filepath.Separator)) && strings.EqualFold(filepath.Base(base), "data") {
		return filepath.Join(filepath.Dir(base), value)
	}
	return filepath.Join(base, value)
}

func (plan *legacyMigrationPlan) addProfile(path, name, source string, options subscriptionOptions, stats subscriptionStats, paused bool) error {
	for _, old := range plan.Profiles {
		if old.Profile.Path == path {
			return nil
		}
	}
	data, err := readProfileBytes(path)
	if err != nil {
		return err
	}
	var generated []byte
	if err := validateProfileYAML(data); err != nil {
		generated, err = convertShareLinks(string(data))
		if err != nil {
			return errors.New("不是有效的最终 YAML 或可转换节点列表")
		}
	}
	plan.Profiles = append(plan.Profiles, legacyMigrationProfile{Profile: savedProfile{Name: name, Path: path, Source: source, Options: options, Stats: stats, SubscriptionPaused: paused}, Data: generated})
	return nil
}

func (plan *legacyMigrationPlan) previewSubscription(base string, row map[string]any, index int) {
	path := legacyPath(base, legacyString(row, "path"))
	source := legacyString(row, "url")
	kind := legacyString(row, "type")
	if kind == "File" {
		path = legacyPath(base, source)
		source = path
	}
	if kind == "Manual" {
		source = path
	}
	options := subscriptionOptions{Method: legacyString(row, "requestMethod"), Timeout: int(legacyInt(row, "requestTimeout"))}
	mode := legacyString(row, "requestProxyMode")
	options.Direct = mode == "none"
	if mode == "custom" {
		options.ProxyURL = legacyString(row, "customProxy")
	}
	if headers, ok := row["header"].(map[string]any); ok {
		if request, ok := headers["request"].(map[string]any); ok {
			options.Headers = make(map[string]string)
			for key, value := range request {
				if text, ok := value.(string); ok {
					options.Headers[key] = text
				}
			}
		}
		if response, ok := headers["response"].(map[string]any); ok {
			options.UsageOverride = legacyString(response, "Subscription-Userinfo")
		}
	}
	stats := subscriptionStats{Upload: uint64(max(0, legacyInt(row, "upload"))), Download: uint64(max(0, legacyInt(row, "download"))), Total: uint64(max(0, legacyInt(row, "total"))), Expire: legacyInt(row, "expire"), Updated: legacyInt(row, "updateTime") / 1000, Website: legacyString(row, "website")}
	if list, ok := row["proxies"].([]any); ok {
		stats.Nodes = len(list)
	}
	if path == "" || plan.addProfile(path, legacyString(row, "name"), source, options, stats, legacyBool(row, "disabled")) != nil {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("订阅 %d 缺少有效本地缓存，未导入；原始来源已保留", index+1))
	}
	if len(plan.Profiles) != 0 && plan.Profiles[len(plan.Profiles)-1].Profile.Path == path {
		plan.Profiles[len(plan.Profiles)-1].SubscribeCode = []byte(legacyString(row, "script"))
	}
	for _, key := range []string{"include", "exclude", "includeProtocol", "excludeProtocol", "proxyPrefix", "script"} {
		if legacyString(row, key) != "" {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("订阅 %d 的 %s 仅保留原文，刷新前需重新配置", index+1, key))
		}
	}
	if legacyBool(row, "inSecure") || mode == "kernel" {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("订阅 %d 的 TLS/核心代理选项需重新确认", index+1))
	}
}

func (plan *legacyMigrationPlan) previewRuleSet(base string, row map[string]any, index int) {
	source := legacyString(row, "url")
	if legacyString(row, "type") == "File" {
		source = legacyPath(base, source)
	}
	if legacyString(row, "type") == "Manual" {
		source = legacyPath(base, legacyString(row, "path"))
	}
	set, err := newRuleSet(legacyString(row, "name"), source, legacyString(row, "behavior"), legacyString(row, "format"))
	if err != nil {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("规则集 %d 无法直接映射，原文保留", index+1))
		return
	}
	set.Disabled = legacyBool(row, "disabled")
	plan.Rules = append(plan.Rules, set)
}

func (plan *legacyMigrationPlan) previewPlugin(base string, row map[string]any, index int) {
	path := legacyPath(base, legacyString(row, "path"))
	if path == "" && legacyString(row, "type") == "File" {
		path = legacyPath(base, legacyString(row, "url"))
	}
	data, err := readProfileBytes(path)
	if err != nil || len(data) > 1<<20 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("插件 %d 缺少本地脚本或超过 1 MiB，未导入", index+1))
		return
	}
	plugin := installedPlugin{Name: legacyString(row, "name"), Source: legacyString(row, "url"), Version: legacyString(row, "version"), CatalogID: legacyString(row, "id"), Description: legacyString(row, "description"), Disabled: true}
	decodeField := func(key string, destination any) {
		if row[key] == nil {
			return
		}
		data, err := json.Marshal(row[key])
		if err != nil || json.Unmarshal(data, destination) != nil {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("插件 %d 的 %s 无法映射，保留原文", index+1, key))
		}
	}
	decodeField("configuration", &plugin.Configuration)
	decodeField("settings", &plugin.Settings)
	decodeField("tags", &plugin.Tags)
	decodeField("menus", &plugin.Menus)
	decodeField("context", &plugin.Context)
	if plugin.Settings == nil {
		plugin.Settings = make(map[string]any)
	}
	for _, field := range plugin.Configuration {
		if field.Key != "" {
			if _, present := plugin.Settings[field.Key]; !present {
				plugin.Settings[field.Key] = field.Value
			}
		}
	}
	if triggers, ok := row["triggers"].([]any); ok {
		var selected []string
		for _, trigger := range triggers {
			if text, ok := trigger.(string); ok {
				selected = append(selected, text)
			}
		}
		plugin.applyCatalogTriggers(selected)
	}
	plan.Plugins = append(plan.Plugins, legacyMigrationPlugin{ID: legacyString(row, "id"), Plugin: plugin, Data: data, Metadata: row})
	plan.Warnings = append(plan.Warnings, fmt.Sprintf("插件 %d 默认停用，配置与菜单原文保留，启用前确认宿主兼容", index+1))
}

func (plan *legacyMigrationPlan) previewTask(row map[string]any, index int) {
	expression := legacyString(row, "cron")
	if err := validateTaskCron(expression); err != nil {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("任务 %d Cron 无法映射，原文保留", index+1))
		return
	}
	entry := legacyMigrationTask{Task: scheduledTask{Expression: expression, Disabled: true}}
	switch legacyString(row, "type") {
	case "update::all::subscription":
		entry.Task.RefreshSubscriptions = true
	case "update::all::ruleset":
		entry.Task.RefreshRuleSets = true
	case "run::script":
		entry.Code = []byte(legacyString(row, "script"))
		if len(entry.Code) == 0 {
			return
		}
	case "run::plugin":
		ids, _ := row["plugins"].([]any)
		if len(ids) != 1 {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("任务 %d 需要重新指定插件范围", index+1))
			return
		}
		entry.PluginID, _ = ids[0].(string)
	default:
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("任务 %d 需要重新指定资源范围，未扩大为全量任务", index+1))
		return
	}
	plan.Tasks = append(plan.Tasks, entry)
	plan.Warnings = append(plan.Warnings, fmt.Sprintf("任务 %d 默认停用；通知与运行历史仅保留原文", index+1))
}

func (plan legacyMigrationPlan) summary() string {
	text := fmt.Sprintf("可登记配置 %d、规则集 %d、插件 %d、任务 %d。预览未改动文件。", len(plan.Profiles), len(plan.Rules), len(plan.Plugins), len(plan.Tasks))
	if len(plan.Warnings) != 0 {
		text += "\n" + strings.Join(plan.Warnings, "\n")
	}
	return text
}

// Import preserves existing stores and never overwrites files in the old directory.
// Call while the UI is idle, then reload profile/plugin/task lists and the scheduler.
func (plan legacyMigrationPlan) importInto(library *profileLibrary) (string, error) {
	if library == nil {
		return "", errors.New("配置库未加载")
	}
	base, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "migration-*")
	if err != nil {
		return "", err
	}
	for name, data := range plan.Original {
		if filepath.Base(name) != name {
			return "", errors.New("迁移清单文件名无效")
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			return "", err
		}
	}
	updated := profileLibrary{Selected: library.Selected, Profiles: append([]savedProfile(nil), library.Profiles...)}
	for _, entry := range plan.Profiles {
		profile := entry.Profile
		if len(entry.Data) != 0 {
			profile.Path, err = writeProfile(dir, entry.Data)
			if err != nil {
				return "", err
			}
		} else {
			data, err := readProfileBytes(profile.Path)
			if err != nil || validateProfileYAML(data) != nil {
				return "", errors.New("预览后的源配置已失效，请重新预览")
			}
		}
		for _, script := range []struct {
			code   []byte
			target *string
		}{{entry.GenerateCode, &profile.Script}, {entry.SubscribeCode, &profile.SubscribeScript}} {
			if len(script.code) == 0 {
				continue
			}
			digest := sha256.Sum256(script.code)
			*script.target = filepath.Join(dir, fmt.Sprintf("script-%x.js", digest[:12]))
			if err := os.WriteFile(*script.target, script.code, 0600); err != nil {
				return "", err
			}
		}
		duplicate := false
		for _, old := range updated.Profiles {
			duplicate = duplicate || old.Path == profile.Path
		}
		if !duplicate {
			updated.Profiles = append(updated.Profiles, profile)
		}
	}
	sets, err := readRuleSets()
	if err != nil {
		return "", err
	}
	for _, incoming := range plan.Rules {
		duplicate := false
		for _, old := range sets {
			duplicate = duplicate || old.Name == incoming.Name
		}
		if !duplicate {
			sets = append(sets, incoming)
		}
	}
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	if len(store.plugins)+len(plan.Plugins) > 100 {
		return "", errors.New("迁移后插件超过 100 项")
	}
	pluginIDs := make(map[string]installedPlugin)
	for _, entry := range plan.Plugins {
		digest := sha256.Sum256(append([]byte(entry.ID), entry.Data...))
		plugin := entry.Plugin
		plugin.File = fmt.Sprintf("plugin-migrated-%x.js", digest[:12])
		pluginIDs[entry.ID] = plugin
		duplicate := false
		for _, old := range store.plugins {
			duplicate = duplicate || old.File == plugin.File
		}
		if duplicate {
			continue
		}
		path, err := store.scriptPath(plugin)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return "", err
		}
		if err := writeNewOrMatchingFile(path, entry.Data); err != nil {
			return "", err
		}
		if err := writeJSON(filepath.Join(dir, plugin.File+".legacy.json"), entry.Metadata); err != nil {
			return "", err
		}
		store.plugins = append(store.plugins, plugin)
	}
	path, err := taskFile()
	if err != nil {
		return "", err
	}
	var tasks []scheduledTask
	if data, err := readProfileBytes(path); err == nil {
		if err := json.Unmarshal(data, &tasks); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, entry := range plan.Tasks {
		task := entry.Task
		if len(entry.Code) != 0 {
			digest := sha256.Sum256(entry.Code)
			task.Path = filepath.Join(dir, fmt.Sprintf("task-%x.js", digest[:12]))
			if err := os.WriteFile(task.Path, entry.Code, 0600); err != nil {
				return "", err
			}
		}
		if entry.PluginID != "" {
			plugin, ok := pluginIDs[entry.PluginID]
			if !ok {
				continue
			}
			task.PluginFile, task.PluginName = plugin.File, plugin.Name
		}
		tasks = append(tasks, task)
	}
	if len(tasks) > 100 {
		return "", errors.New("迁移后任务超过 100 项")
	}
	// Each manifest uses atomic replacement; roll back earlier manifest writes if
	// a later store fails. Created scripts remain inert without their manifest.
	rulesPath, err := ruleSetPath()
	if err != nil {
		return "", err
	}
	profilesPath, err := libraryPath()
	if err != nil {
		return "", err
	}
	if err := replaceOwnedManifests(map[string]any{rulesPath: sets, store.manifest: store.plugins, path: tasks, profilesPath: updated}); err != nil {
		return "", err
	}
	*library = updated
	return "迁移完成；旧配置与原始清单已保留。插件和任务已停用，刷新列表后按需启用。", nil
}

func replaceOwnedManifests(files map[string]any) error {
	paths := make([]string, 0, len(files))
	old := make(map[string][]byte)
	for path := range files {
		paths = append(paths, path)
		data, err := readProfileBytes(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if !json.Valid(data) {
				return errors.New("现有数据清单 JSON 无效，未替换")
			}
			old[path] = data
		}
	}
	sort.Strings(paths)
	for i, path := range paths {
		if err := writeJSON(path, files[path]); err != nil {
			for j := i - 1; j >= 0; j-- {
				if original, exists := old[paths[j]]; exists {
					err = errors.Join(err, writeJSON(paths[j], json.RawMessage(original)))
				} else {
					err = errors.Join(err, os.Remove(paths[j]))
				}
			}
			return err
		}
	}
	return nil
}

func writeNewOrMatchingFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		previous, err := readProfileBytes(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(previous, data) {
			return errors.New("目标已有不同内容，未覆盖")
		}
		return nil
	}
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Close())
}

func legacyRows(value any) []map[string]any {
	items, _ := value.([]any)
	rows := make([]map[string]any, 0, len(items))
	for _, value := range items {
		if row, ok := value.(map[string]any); ok {
			rows = append(rows, row)
		}
	}
	return rows
}

func mergeLegacyMaps(destination, source map[string]any) {
	for key, incoming := range source {
		if object, ok := incoming.(map[string]any); ok {
			current, ok := destination[key].(map[string]any)
			if !ok {
				current = make(map[string]any)
				destination[key] = current
			}
			mergeLegacyMaps(current, object)
		} else {
			destination[key] = incoming
		}
	}
}

func generateLegacyGUIProfile(base string, row map[string]any, original map[string][]byte) ([]byte, error) {
	config := make(map[string]any)
	for _, field := range []string{"generalConfig", "advancedConfig"} {
		if values, ok := row[field].(map[string]any); ok {
			mergeLegacyMaps(config, values)
		}
	}
	for field, target := range map[string]string{"tunConfig": "tun", "dnsConfig": "dns", "sniffer": "sniffer"} {
		if values, ok := row[field].(map[string]any); ok {
			copy := make(map[string]any)
			mergeLegacyMaps(copy, values)
			config[target] = copy
		}
	}
	if dns, ok := config["dns"].(map[string]any); ok {
		if hosts, ok := dns["hosts"].(map[string]any); ok {
			for key, value := range hosts {
				if text, ok := value.(string); ok && strings.Contains(text, ",") {
					hosts[key] = strings.Split(text, ",")
				}
			}
			config["hosts"] = hosts
			delete(dns, "hosts")
		}
		if policy, ok := dns["nameserver-policy"].(map[string]any); ok {
			for key, value := range policy {
				if text, ok := value.(string); ok && strings.Contains(text, ",") {
					policy[key] = strings.Split(text, ",")
				}
			}
		}
		for _, key := range []string{"listen", "default-nameserver", "nameserver", "fallback", "direct-nameserver", "proxy-server-nameserver"} {
			if text, ok := dns[key].(string); ok && text == "" {
				delete(dns, key)
			}
			if list, ok := dns[key].([]any); ok && len(list) == 0 {
				delete(dns, key)
				if key == "fallback" {
					delete(dns, "fallback-filter")
				}
			}
		}
	}
	if sniffer, ok := config["sniffer"].(map[string]any); ok {
		if sniff, ok := sniffer["sniff"].(map[string]any); ok {
			for key, value := range sniff {
				if protocol, ok := value.(map[string]any); ok {
					if !legacyBool(protocol, "enable") {
						delete(sniff, key)
					} else {
						delete(protocol, "enable")
					}
				}
			}
		}
	}
	var subscriptions, ruleSets []map[string]any
	if data := original["subscribes.yaml"]; len(data) != 0 {
		if err := yaml.Unmarshal(data, &subscriptions); err != nil {
			return nil, errors.New("订阅清单无效")
		}
	}
	if data := original["rulesets.yaml"]; len(data) != 0 {
		if err := yaml.Unmarshal(data, &ruleSets); err != nil {
			return nil, errors.New("规则清单无效")
		}
	}
	subByID, setByID := make(map[string]map[string]any), make(map[string]map[string]any)
	for _, sub := range subscriptions {
		subByID[legacyString(sub, "id")] = sub
	}
	for _, set := range ruleSets {
		setByID[legacyString(set, "id")] = set
		setByID[legacyString(set, "name")] = set
	}
	groups := legacyRows(row["proxyGroupsConfig"])
	groupNames := make(map[string]string)
	for _, group := range groups {
		groupNames[legacyString(group, "id")] = legacyString(group, "name")
	}
	proxyProviders, ruleProviders := make(map[string]any), make(map[string]any)
	generatedGroups := []map[string]any{}
	proxies := []map[string]any{}
	nodeNames := make(map[string]bool)
	for _, group := range groups {
		generated := make(map[string]any)
		for key, value := range group {
			if key != "id" && key != "proxies" {
				generated[key] = value
			}
		}
		var names []string
		for _, reference := range legacyRows(group["proxies"]) {
			name := legacyString(reference, "name")
			if target := groupNames[legacyString(reference, "id")]; target != "" {
				name = target
			} else if sub := subByID[legacyString(reference, "type")]; sub != nil {
				path := legacyPath(base, legacyString(sub, "path"))
				data, err := readProfileBytes(path)
				if err != nil {
					return nil, errors.New("策略组引用的节点缓存缺失")
				}
				var payload map[string]any
				if err := yaml.Unmarshal(data, &payload); err != nil {
					return nil, errors.New("节点缓存无效")
				}
				found := false
				for _, proxy := range legacyRows(payload["proxies"]) {
					if legacyString(proxy, "name") == name {
						found = true
						if !nodeNames[name] {
							proxies = append(proxies, proxy)
							nodeNames[name] = true
						}
						break
					}
				}
				if !found {
					return nil, errors.New("策略组引用的节点不存在")
				}
			} else if name != "DIRECT" && name != "REJECT" && name != "REJECT-DROP" && name != "PASS" && name != "COMPATIBLE" {
				return nil, errors.New("策略组存在无法解析的节点引用")
			}
			names = append(names, name)
		}
		if len(names) != 0 {
			generated["proxies"] = names
		}
		uses, _ := group["use"].([]any)
		for _, value := range uses {
			id, _ := value.(string)
			sub := subByID[id]
			if sub == nil {
				return nil, errors.New("策略组引用的 Provider 不存在")
			}
			path := legacyPath(base, legacyString(sub, "path"))
			if path == "" {
				return nil, errors.New("Provider 缺少缓存路径")
			}
			if data, err := readProfileBytes(path); err != nil || validateProfileYAML(data) != nil {
				return nil, errors.New("Provider 缓存缺失或无法解析")
			}
			proxyProviders[id] = map[string]any{"type": "file", "path": path}
		}
		generatedGroups = append(generatedGroups, generated)
	}
	appendRuleProvider := func(id string) (string, error) {
		set := setByID[id]
		if set == nil {
			return "", errors.New("分流或 DNS 引用的规则集不存在")
		}
		name := legacyString(set, "name")
		path := legacyPath(base, legacyString(set, "path"))
		if path == "" && legacyString(set, "type") == "File" {
			path = legacyPath(base, legacyString(set, "url"))
		}
		if path == "" {
			return "", errors.New("规则集缺少缓存路径")
		}
		ruleProviders[name] = map[string]any{"type": "file", "path": path, "behavior": legacyString(set, "behavior"), "format": legacyString(set, "format")}
		return name, nil
	}
	rules := []string{}
	for _, rule := range legacyRows(row["rulesConfig"]) {
		kind := legacyString(rule, "type")
		if !legacyBool(rule, "enable") || kind == "InsertionPoint" {
			continue
		}
		if kind == "inline" {
			rules = append(rules, legacyString(rule, "payload"))
			continue
		}
		payload, policy := legacyString(rule, "payload"), legacyString(rule, "proxy")
		if target := groupNames[policy]; target != "" {
			policy = target
		}
		if kind == "LOGIC" {
			kind, payload = payload, ""
		}
		if kind == "RULE-SET" {
			switch legacyString(rule, "ruleset-type") {
			case "file":
				name, err := appendRuleProvider(payload)
				if err != nil {
					return nil, err
				}
				payload = name
			case "http":
				name := legacyString(rule, "ruleset-name")
				proxy := groupNames[legacyString(rule, "ruleset-proxy")]
				if proxy == "" {
					proxy = "DIRECT"
				}
				ruleProviders[name] = map[string]any{"type": "http", "url": payload, "behavior": legacyString(rule, "ruleset-behavior"), "format": legacyString(rule, "ruleset-format"), "interval": legacyInt(rule, "ruleset-interval"), "proxy": proxy}
				payload = name
			case "inline":
				name := legacyString(rule, "ruleset-name")
				var list []string
				if err := yaml.Unmarshal([]byte(payload), &list); err != nil {
					return nil, errors.New("内联规则集内容无效")
				}
				ruleProviders[name] = map[string]any{"type": "inline", "behavior": legacyString(rule, "ruleset-behavior"), "payload": list}
				payload = name
			default:
				return nil, errors.New("未知规则集来源")
			}
		}
		text := kind
		if payload != "" && kind != "MATCH" {
			text += "," + payload
		}
		text += "," + policy
		if legacyBool(rule, "no-resolve") {
			text += ",no-resolve"
		}
		rules = append(rules, text)
	}
	if dns, ok := config["dns"].(map[string]any); ok {
		var references []string
		if filter, ok := dns["fake-ip-filter"].([]any); ok {
			for _, item := range filter {
				if text, ok := item.(string); ok && strings.HasPrefix(text, "rule-set:") {
					references = append(references, strings.TrimPrefix(text, "rule-set:"))
				}
			}
		}
		if policy, ok := dns["nameserver-policy"].(map[string]any); ok {
			for key := range policy {
				if strings.HasPrefix(key, "rule-set:") {
					references = append(references, strings.Split(strings.TrimPrefix(key, "rule-set:"), ",")...)
				}
			}
		}
		for _, id := range references {
			if _, err := appendRuleProvider(id); err != nil {
				return nil, err
			}
		}
	}
	config["proxies"], config["proxy-groups"], config["rules"] = proxies, generatedGroups, rules
	if len(proxyProviders) != 0 {
		config["proxy-providers"] = proxyProviders
	}
	if len(ruleProviders) != 0 {
		config["rule-providers"] = ruleProviders
	}
	if mixin, ok := row["mixinConfig"].(map[string]any); ok && legacyString(mixin, "config") != "" {
		var values map[string]any
		if err := yaml.Unmarshal([]byte(legacyString(mixin, "config")), &values); err != nil {
			return nil, errors.New("混入配置无效")
		}
		if legacyString(mixin, "priority") == "gui" {
			mergeLegacyMaps(values, config)
			config = values
		} else {
			mergeLegacyMaps(config, values)
		}
	}
	data, err := yaml.Marshal(config)
	if err != nil {
		return nil, err
	}
	if len(data) > maxProfileBytes {
		return nil, errors.New("生成配置超过 8 MiB")
	}
	return data, validateProfileYAML(data)
}

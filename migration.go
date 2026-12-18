package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type legacyMigrationProfile struct {
	Profile       savedProfile
	Data          []byte // Converted link lists and GUI profiles need a new file.
	GenerateCode  []byte
	SubscribeCode []byte
	OriginDir     string
}

type legacyMigrationPlugin struct {
	ID        string
	Plugin    installedPlugin
	Data      []byte
	Metadata  map[string]any
	OriginDir string
}

type legacyMigrationTask struct {
	Task     scheduledTask
	Code     []byte
	PluginID string
}

type legacyMigrationPlan struct {
	Source           string
	Profiles         []legacyMigrationProfile
	Rules            []ruleSet
	Plugins          []legacyMigrationPlugin
	Tasks            []legacyMigrationTask
	Warnings         []string
	Original         map[string][]byte
	Assets           map[string][]byte
	AssetDirectories map[string]bool
	SelectedID       string
	Settings         map[string]any
}

// Preview reads only the selected file or known manifests in the selected directory.
// It performs no download, plugin execution, writes, or recursive directory scan.
func previewLegacyMigration(path string) (legacyMigrationPlan, error) {
	plan := legacyMigrationPlan{Original: make(map[string][]byte), Assets: make(map[string][]byte), AssetDirectories: make(map[string]bool)}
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
		if err := plan.collectProfileAssets(plan.Profiles[0].Data, filepath.Dir(path)); err != nil {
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
				plan.Warnings = append(plan.Warnings, name+"保留原文；可映射设置只写入尚不存在的原生设置文件，不覆盖已配置项")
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
			entry := legacyMigrationProfile{Profile: savedProfile{ID: legacyString(row, "id"), Name: legacyString(row, "name")}, Data: generated, OriginDir: filepath.Join(base, "mihomo")}
			if script, ok := row["scriptConfig"].(map[string]any); ok {
				entry.GenerateCode = []byte(legacyString(script, "code"))
			}
			if len(entry.GenerateCode) != 0 {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("GUI 配置 %d 的生成脚本导入时有界执行，失败时不写入数据清单", i+1))
			}
			for _, old := range plan.Profiles {
				if entry.Profile.ID != "" && old.Profile.ID == entry.Profile.ID {
					entry.Profile.Source, entry.Profile.Options, entry.Profile.Stats, entry.Profile.SubscriptionPaused = old.Profile.Source, old.Profile.Options, old.Profile.Stats, old.Profile.SubscriptionPaused
					entry.SubscribeCode = old.SubscribeCode
				}
			}
			plan.Profiles = append(plan.Profiles, entry)
		}
		// GUI profile order is authoritative. A subscription-restored profile shares
		// the subscription ID and carries its refresh source/options into the GUI entry.
		var ordered []legacyMigrationProfile
		used := make(map[string]bool)
		for _, row := range rows {
			for _, entry := range plan.Profiles {
				if entry.Profile.ID != "" && entry.Profile.ID == legacyString(row, "id") && len(entry.Data) > 0 {
					ordered = append(ordered, entry)
					used[entry.Profile.ID] = true
					break
				}
			}
		}
		for _, entry := range plan.Profiles {
			if entry.Profile.ID == "" || !used[entry.Profile.ID] {
				ordered = append(ordered, entry)
			}
		}
		plan.Profiles = ordered
	}
	for _, entry := range plan.Profiles {
		if err := plan.collectProfileAssets(entry.Data, entry.OriginDir); err != nil {
			return plan, err
		}
	}
	if data := plan.Original["user.yaml"]; len(data) > 0 {
		var settings map[string]any
		if yaml.Unmarshal(data, &settings) == nil {
			plan.Settings = settings
			if kernel, ok := settings["kernel"].(map[string]any); ok {
				plan.SelectedID = legacyString(kernel, "profile")
			}
			if values, ok := settings["pluginSettings"].(map[string]any); ok {
				for i := range plan.Plugins {
					if prefs, ok := values[plan.Plugins[i].ID].(map[string]any); ok {
						for key, value := range prefs {
							plan.Plugins[i].Plugin.Settings[key] = value
						}
					}
				}
			}
		}
	}
	if len(plan.Profiles)+len(plan.Rules)+len(plan.Plugins)+len(plan.Tasks) == 0 && len(plan.Original) == 0 {
		return plan, errors.New("所选目录未发现已知旧版清单或最终配置")
	}
	plan.Warnings = append(plan.Warnings, "配置和已引用缓存会复制到Stillwind目录，重写路径时保留内容与字段；远程订阅来源仍按原链接刷新")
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
	generated := append([]byte(nil), data...)
	if err := validateProfileYAML(data); err != nil {
		generated, err = convertShareLinks(string(data))
		if err != nil {
			return errors.New("不是有效的最终 YAML 或可转换节点列表")
		}
	}
	plan.Profiles = append(plan.Profiles, legacyMigrationProfile{Profile: savedProfile{Name: name, Path: path, Source: source, Options: options, Stats: stats, SubscriptionPaused: paused}, Data: generated, OriginDir: filepath.Dir(path)})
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
	stats := subscriptionStats{Upload: uint64(max(0, legacyInt(row, "upload"))), Download: uint64(max(0, legacyInt(row, "download"))), Total: uint64(max(0, legacyInt(row, "total"))), Expire: legacyInt(row, "expire") / 1000, Updated: legacyInt(row, "updateTime") / 1000, Website: legacyString(row, "website")}
	if list, ok := row["proxies"].([]any); ok {
		stats.Nodes = len(list)
	}
	if path == "" || plan.addProfile(path, legacyString(row, "name"), source, options, stats, legacyBool(row, "disabled")) != nil {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("订阅 %d 缺少有效本地缓存，未导入；原始来源已保留", index+1))
	}
	if len(plan.Profiles) != 0 && plan.Profiles[len(plan.Profiles)-1].Profile.Path == path {
		plan.Profiles[len(plan.Profiles)-1].Profile.ID = legacyString(row, "id")
		plan.Profiles[len(plan.Profiles)-1].SubscribeCode = legacySubscriptionScript(row)
		if legacyString(row, "type") == "Manual" {
			plan.Profiles[len(plan.Profiles)-1].SubscribeCode = nil
		}
	}
	if legacyString(row, "script") != "" {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("订阅%d脚本通过兼容适配器保留节点变换；返回的subscription元数据变更保留原文，需重新确认", index+1))
	}
	if legacyBool(row, "inSecure") || mode == "kernel" {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("订阅 %d 的 TLS/核心代理选项需重新确认", index+1))
	}
}

func legacySubscriptionScript(row map[string]any) []byte {
	options := map[string]any{}
	for _, key := range []string{"include", "exclude", "includeProtocol", "excludeProtocol", "proxyPrefix"} {
		options[key] = legacyString(row, key)
	}
	encoded, _ := json.Marshal(options)
	metadata, _ := json.Marshal(row)
	source := legacyString(row, "script")
	if source == "" && legacyString(row, "include") == "" && legacyString(row, "exclude") == "" && legacyString(row, "includeProtocol") == "" && legacyString(row, "excludeProtocol") == "" && legacyString(row, "proxyPrefix") == "" {
		return nil
	}
	return []byte(`const __legacyOptions=` + string(encoded) + `;const __legacySubscription=` + string(metadata) + `;
const onSubscribe = async (proxies, incoming) => {
 const smart = value => {if(!value)return null;try{return new RegExp(value)}catch(_){return new RegExp(value.replace(/[.*+?^${}()|[\]\\]/g,'\\$&'))}};
 const include=smart(__legacyOptions.include),exclude=smart(__legacyOptions.exclude),protocol=smart(__legacyOptions.includeProtocol),excludedProtocol=smart(__legacyOptions.excludeProtocol);
 proxies=proxies.filter(p=>(!include||include.test(p.name))&&(!exclude||!exclude.test(p.name))&&(!protocol||protocol.test(p.type))&&(!excludedProtocol||!excludedProtocol.test(p.type)));
 if(__legacyOptions.proxyPrefix)proxies=proxies.map(p=>({...p,name:p.name.startsWith(__legacyOptions.proxyPrefix)?p.name:__legacyOptions.proxyPrefix+p.name}));
 const subscription={...__legacySubscription,...(incoming||{})};
 const result=await (async function(proxies,subscription){
` + source + `
 if(typeof onSubscribe==='function')return await onSubscribe(proxies,subscription);return proxies;
 })(proxies,subscription);
 if(Array.isArray(result))return result;if(result&&Array.isArray(result.proxies))return result.proxies;throw Error('旧onSubscribe需要返回节点数组或{proxies,subscription}');
};`)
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
	plan.Plugins = append(plan.Plugins, legacyMigrationPlugin{ID: legacyString(row, "id"), Plugin: plugin, Data: data, Metadata: row, OriginDir: filepath.Dir(path)})
	plan.Warnings = append(plan.Warnings, fmt.Sprintf("插件 %d 默认停用，配置与菜单已映射，启用前确认宿主兼容", index+1))
}

func (plan *legacyMigrationPlan) previewTask(row map[string]any, index int) {
	expression := legacyString(row, "cron")
	if err := validateTaskCron(expression); err != nil {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("任务 %d Cron 无法映射，原文保留", index+1))
		return
	}
	entry := legacyMigrationTask{Task: scheduledTask{ID: legacyString(row, "id"), Name: legacyString(row, "name"), Notify: legacyBool(row, "notification"), Expression: expression, Disabled: true}}
	switch legacyString(row, "type") {
	case "update::all::subscription":
		entry.Task.RefreshSubscriptions = true
	case "update::all::ruleset":
		entry.Task.RefreshRuleSets = true
	case "update::all::plugin":
		entry.Task.RefreshPlugins = true
	case "update::subscription":
		for _, id := range legacyStringList(row["subscriptions"]) {
			entry.Task.SubscriptionSources = append(entry.Task.SubscriptionSources, id)
		}
	case "update::ruleset":
		for _, id := range legacyStringList(row["rulesets"]) {
			name := plan.ruleNameForLegacyID(id)
			if name == "" {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf("任务%d引用缺失规则集，未导入", index+1))
				return
			}
			entry.Task.RuleSetNames = append(entry.Task.RuleSetNames, name)
		}
	case "update::plugin":
		entry.Task.RefreshPlugins = true
		entry.Task.PluginFiles = legacyStringList(row["plugins"])
	case "run::script":
		entry.Code = []byte(legacyString(row, "script"))
		if len(entry.Code) == 0 {
			return
		}
	case "run::plugin":
		ids, _ := row["plugins"].([]any)
		if len(ids) > 1 {
			entry.Task.RunPlugins = true
			entry.Task.PluginFiles = legacyStringList(row["plugins"])
			break
		}
		if len(ids) != 1 {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("任务%d没有插件引用，未导入", index+1))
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
		if profile.Source != "" && filepath.IsAbs(profile.Source) {
			if err := plan.ensureAsset(profile.Source); err != nil {
				return "", err
			}
			source := plan.assetDestination(profile.Source, dir)
			if err := os.MkdirAll(filepath.Dir(source), 0700); err != nil {
				return "", err
			}
			if err := writeNewOrMatchingFile(source, plan.Assets[profile.Source]); err != nil {
				return "", err
			}
			profile.Source = source
		}
		var generatePath string
		if len(entry.GenerateCode) > 0 {
			digest := sha256.Sum256(entry.GenerateCode)
			generatePath = filepath.Join(dir, fmt.Sprintf("generate-%x.js", digest[:12]))
			if err := writeNewOrMatchingFile(generatePath, entry.GenerateCode); err != nil {
				return "", err
			}
		}
		if len(entry.Data) != 0 {
			data := entry.Data
			if generatePath != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				generated, err := generateProfile(ctx, generatePath, data)
				cancel()
				if err != nil {
					return "", fmt.Errorf("旧配置生成脚本执行失败：%w", err)
				}
				data = generated
			}
			data, relocateErr := plan.relocateProfileAssets(data, entry.OriginDir, dir)
			if relocateErr != nil {
				return "", relocateErr
			}
			profile.Path, err = writeProfile(dir, data)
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
	if plan.SelectedID != "" {
		for index, profile := range updated.Profiles {
			if profile.ID == plan.SelectedID {
				updated.Selected = index
				break
			}
		}
	}
	sets, err := readRuleSets()
	if err != nil {
		return "", err
	}
	for _, incoming := range plan.Rules {
		if filepath.IsAbs(incoming.Source) {
			source := incoming.Source
			if err := plan.ensureAsset(source); err != nil {
				return "", err
			}
			incoming.Source = plan.assetDestination(source, dir)
			if err := os.MkdirAll(filepath.Dir(incoming.Source), 0700); err != nil {
				return "", err
			}
			if err := writePluginFile(incoming.Source, plan.Assets[source]); err != nil {
				return "", err
			}
		}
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
		if entry.OriginDir != "" {
			targetDir := filepath.Dir(path)
			err := filepath.WalkDir(entry.OriginDir, func(source string, item fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if source == entry.OriginDir || item.IsDir() {
					if item.IsDir() && strings.HasPrefix(item.Name(), ".") {
						return filepath.SkipDir
					}
					return nil
				}
				if item.Type()&os.ModeSymlink != 0 {
					return errors.New("插件模块目录包含软链接")
				}
				extension := strings.ToLower(filepath.Ext(source))
				if extension != ".js" && extension != ".mjs" && extension != ".cjs" && extension != ".json" {
					return nil
				}
				relative, err := filepath.Rel(entry.OriginDir, source)
				if err != nil || !filepath.IsLocal(relative) {
					return errors.New("插件模块路径越界")
				}
				if relative == "manifest.json" || filepath.Clean(source) == filepath.Clean(filepath.Join(entry.OriginDir, filepath.Base(entry.Plugin.Source))) {
					return nil
				}
				if err := plan.ensureAsset(source); err != nil {
					return err
				}
				destination := filepath.Join(targetDir, relative)
				if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
					return err
				}
				return writeNewOrMatchingFile(destination, plan.Assets[source])
			})
			if err != nil {
				return "", err
			}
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
	assignProfileIDs(&updated)
	manifests := map[string]any{rulesPath: sets, store.manifest: store.plugins, path: tasks, profilesPath: updated}
	if len(plan.Settings) > 0 {
		native, desktop, connection, launch := plan.mappedSettings()
		for name, value := range map[string]any{"native-settings.json": native, "desktop-settings.json": desktop, "connection-settings.json": connection, "core-launch.json": launch} {
			target := filepath.Join(base, name)
			if _, err := os.Stat(target); errors.Is(err, os.ErrNotExist) {
				manifests[target] = value
			}
		}
	}
	if err := replaceOwnedManifests(manifests); err != nil {
		return "", err
	}
	*library = updated
	return "迁移完成；旧配置与原始清单已保留。插件和任务已停用，刷新列表后按需启用。", nil
}

func (plan legacyMigrationPlan) mappedSettings() (nativeSettings, desktopSettings, connectionSettings, coreLaunchSettings) {
	s := plan.Settings
	native := defaultNativeSettings()
	native.Appearance = legacyString(s, "theme")
	if native.Appearance == "auto" || native.Appearance == "" {
		native.Appearance = "system"
	}
	native.Language = normalizeNativeLocaleCode(legacyString(s, "lang"))
	if native.Language == "" {
		native.Language = "zh-CN"
	}
	native.Font = legacyString(s, "fontFamily")
	native.UserAgent = legacyString(s, "userAgent")
	native.RequestDirect = legacyString(s, "requestProxyMode") == "none"
	if legacyString(s, "requestProxyMode") == "custom" {
		native.RequestProxyURL = legacyString(s, "customProxy")
	}
	if legacyBool(s, "githubDownloadAcceleration") {
		native.DownloadMirror = legacyString(s, "githubDownloadMirror")
	}
	if legacyString(s, "color") == "custom" {
		native.PrimaryColor = legacyString(s, "primaryColor")
		native.SecondaryColor = legacyString(s, "secondaryColor")
	}
	if raw, err := json.Marshal(native); err == nil {
		if valid, err := parseNativeSettings(string(raw)); err == nil {
			native = valid
		} else {
			native = defaultNativeSettings()
		}
	}
	desktop := desktopSettings{CloseToTray: !legacyBool(s, "exitOnClose"), StartMinimized: legacyString(s, "windowStartState") == "minimised", StartupDelay: int(legacyInt(s, "startupDelay")), ExcludeCapture: legacyBool(s, "contentProtection"), Frame: desktopFrame{Width: float64(legacyInt(s, "width")), Height: float64(legacyInt(s, "height"))}}
	if raw, err := json.Marshal(desktop); err == nil {
		if valid, err := parseDesktopSettings(string(raw)); err == nil {
			desktop = valid
		} else {
			desktop = desktopSettings{}
		}
	}
	connection := connectionSettings{StartCore: legacyBool(s, "autoStartKernel"), KeepCore: !legacyBool(s, "closeKernelOnExit"), RestartOnProfileChange: legacyBool(s, "autoRestartKernel"), SystemProxy: legacyBool(s, "autoSetSystemProxy"), ProxyKind: "mixed", ProxyBypass: legacyString(s, "proxyBypassList")}
	launch := coreLaunchSettings{Channel: "stable", CPU: "compatible"}
	if kernel, ok := s["kernel"].(map[string]any); ok {
		branch := legacyString(kernel, "branch")
		if branch == "alpha" {
			launch.Channel = "alpha"
		} else {
			branch = "main"
		}
		if values, ok := kernel[branch].(map[string]any); ok {
			launch.Args = legacyStringList(values["args"])
			if env, ok := values["env"].(map[string]any); ok {
				launch.Env = make(map[string]string)
				for key, value := range env {
					launch.Env[key] = fmt.Sprint(value)
				}
			}
		}
	}
	if raw, err := json.Marshal(launch); err == nil {
		if valid, err := parseCoreLaunchSettings(string(raw)); err == nil {
			launch = valid
		} else {
			launch = coreLaunchSettings{Channel: "stable", CPU: "compatible"}
		}
	}
	return native, desktop, connection, launch
}

func replaceOwnedManifests(files map[string]any) error {
	pluginManifestMu.Lock()
	defer pluginManifestMu.Unlock()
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

func legacyStringList(value any) []string {
	var result []string
	if list, ok := value.([]string); ok {
		return append(result, list...)
	}
	for _, value := range func() []any { list, _ := value.([]any); return list }() {
		if text, ok := value.(string); ok {
			result = append(result, text)
		}
	}
	return result
}

func (plan legacyMigrationPlan) ruleNameForLegacyID(id string) string {
	var rows []map[string]any
	if yaml.Unmarshal(plan.Original["rulesets.yaml"], &rows) != nil {
		return ""
	}
	for _, row := range rows {
		if legacyString(row, "id") == id || legacyString(row, "name") == id {
			return legacyString(row, "name")
		}
	}
	return ""
}

func (plan *legacyMigrationPlan) ensureAsset(path string) error {
	path = filepath.Clean(path)
	if plan.Assets == nil {
		plan.Assets = make(map[string][]byte)
	}
	if plan.AssetDirectories == nil {
		plan.AssetDirectories = make(map[string]bool)
	}
	if _, exists := plan.Assets[path]; exists {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return errors.New("配置引用的本地缓存或证书缺失，未进行有损迁移")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("配置引用软链接，需要先导出完整配置")
	}
	if info.IsDir() {
		plan.AssetDirectories[path] = true
		return filepath.WalkDir(path, func(candidate string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if candidate == path {
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return errors.New("静态资源目录含软链接")
			}
			if entry.IsDir() {
				plan.AssetDirectories[candidate] = true
				return nil
			}
			return plan.ensureAsset(candidate)
		})
	}
	if !info.Mode().IsRegular() || info.Size() > backupFileLimit {
		return errors.New("配置引用文件不是普通文件或超过64MiB")
	}
	var total int64
	for _, data := range plan.Assets {
		total += int64(len(data))
	}
	if int64(info.Size()) > backupTotalLimit-total || len(plan.Assets) >= backupEntryLimit {
		return errors.New("迁移缓存超过规模限制")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, backupFileLimit+1))
	if err != nil {
		return err
	}
	if len(data) > backupFileLimit {
		return errors.New("迁移缓存读取超过64MiB")
	}
	plan.Assets[path] = data
	return nil
}

func legacyConfigAssetPath(key, value, origin string) (string, bool) {
	if value == "" || strings.Contains(value, "\n") || strings.Contains(value, "-----BEGIN") {
		return "", false
	}
	if strings.Contains(value, "://") {
		return "", false
	}
	if key == "path" && strings.HasPrefix(value, "/") && !filepath.IsAbs(value) {
		return "", false
	}
	if origin == "" {
		return "", false
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value), true
	}
	return filepath.Join(origin, filepath.FromSlash(value)), true
}

func walkLegacyAssetPaths(value any, origin string, visit func(string, string) (string, error)) error {
	switch node := value.(type) {
	case map[string]any:
		for key, child := range node {
			if text, ok := child.(string); ok && (key == "path" || key == "certificate" || key == "private-key" || key == "external-ui") {
				if key == "path" {
					kind, _ := node["type"].(string)
					if kind != "file" && kind != "http" && kind != "inline" && node["behavior"] == nil {
						continue
					}
				}
				if source, ok := legacyConfigAssetPath(key, text, origin); ok {
					replacement, err := visit(key, source)
					if err != nil {
						return err
					}
					node[key] = replacement
				}
			} else if err := walkLegacyAssetPaths(child, origin, visit); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range node {
			if err := walkLegacyAssetPaths(child, origin, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func (plan *legacyMigrationPlan) collectProfileAssets(data []byte, origin string) error {
	if len(data) == 0 {
		return nil
	}
	var config map[string]any
	if err := yaml.Unmarshal(data, &config); err != nil {
		return err
	}
	return walkLegacyAssetPaths(config, origin, func(key, path string) (string, error) {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && key == "path" {
			return path, nil
		}
		if err := plan.ensureAsset(path); err != nil {
			return "", err
		}
		return path, nil
	})
}

func (plan legacyMigrationPlan) assetDestination(source, directory string) string {
	digest := sha256.Sum256([]byte(filepath.Clean(source)))
	ext := filepath.Ext(source)
	if len(ext) > 20 {
		ext = ""
	}
	if plan.AssetDirectories[source] {
		ext = ""
	}
	return filepath.Join(directory, "assets", fmt.Sprintf("%x%s", digest[:16], ext))
}

func (plan legacyMigrationPlan) relocateProfileAssets(data []byte, origin, directory string) ([]byte, error) {
	var config map[string]any
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, err
	}
	changed := false
	err := walkLegacyAssetPaths(config, origin, func(_ string, source string) (string, error) {
		destination := plan.assetDestination(source, directory)
		if payload, ok := plan.Assets[source]; ok {
			if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
				return "", err
			}
			if err := writeNewOrMatchingFile(destination, payload); err != nil {
				return "", err
			}
		} else if plan.AssetDirectories[source] {
			if err := os.MkdirAll(destination, 0700); err != nil {
				return "", err
			}
			for candidate, payload := range plan.Assets {
				if pathInside(source, candidate) {
					relative, err := filepath.Rel(source, candidate)
					if err != nil {
						return "", err
					}
					target := filepath.Join(destination, relative)
					if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
						return "", err
					}
					if err := writeNewOrMatchingFile(target, payload); err != nil {
						return "", err
					}
				}
			}
		} else {
			if _, err := os.Stat(source); err == nil {
				return "", errors.New("预览后新增引用文件，请重新预览")
			}
		}
		changed = true
		return destination, nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return append([]byte(nil), data...), nil
	}
	return yaml.Marshal(config)
}

func generateLegacyGUIProfile(base string, row map[string]any, original map[string][]byte) ([]byte, error) {
	clone, err := yaml.Marshal(row)
	if err != nil {
		return nil, err
	}
	var independent map[string]any
	if err := yaml.Unmarshal(clone, &independent); err != nil {
		return nil, err
	}
	row = independent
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
	if tun, ok := config["tun"].(map[string]any); ok {
		for _, key := range []string{"route-address", "route-exclude-address"} {
			if values, ok := tun[key].([]any); ok && len(values) == 0 {
				delete(tun, key)
			}
		}
		if tun["dns-mode"] == "" {
			delete(tun, "dns-mode")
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
	nodePayloads := make(map[string][]map[string]any)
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
				cached, loaded := nodePayloads[path]
				if !loaded {
					data, err := readProfileBytes(path)
					if err != nil {
						return nil, errors.New("策略组引用的节点缓存缺失")
					}
					var payload map[string]any
					if err := yaml.Unmarshal(data, &payload); err != nil {
						return nil, errors.New("节点缓存无效")
					}
					cached = legacyRows(payload["proxies"])
					nodePayloads[path] = cached
				}
				found := false
				for _, proxy := range cached {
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
		if uses, ok := generated["use"].([]any); ok && len(uses) == 0 {
			delete(generated, "use")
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
	for _, group := range generatedGroups {
		if group["name"] == "GLOBAL" {
			names, ok := group["proxies"].([]string)
			if ok {
				indices := make(map[string]int)
				for i, g := range generatedGroups {
					indices[legacyString(g, "name")] = i
				}
				sort.SliceStable(names, func(i, j int) bool {
					left, leftOk := indices[names[i]]
					right, rightOk := indices[names[j]]
					if !leftOk {
						left = -1
					}
					if !rightOk {
						right = -1
					}
					return left < right
				})
				group["proxies"] = names
			}
		}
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
		if (kind == "GEOIP" || kind == "GEOSITE") && config["geodata-mode"] != true {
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
		if legacyBool(rule, "no-resolve") && (kind == "GEOIP" || kind == "IP-CIDR" || kind == "IP-CIDR6" || kind == "SCRIPT" || kind == "RULE-SET" || kind == "IP-ASN") {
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

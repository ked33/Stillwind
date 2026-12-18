package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLegacyMigrationPreviewPreservesProviderDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	text := "mode: rule\nproxy-providers:\n  source:\n    type: file\n    path: providers/source.yaml\ncustom-field: retained\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := previewLegacyMigration(path)
	if err != nil || len(plan.Profiles) != 1 || plan.Profiles[0].Profile.Path != path || string(plan.Profiles[0].Data) != text {
		t.Fatalf("preview lost original context: %#v, %v", plan, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("preview wrote files")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != text {
		t.Fatal("source changed")
	}
}

func TestLegacyMigrationCopiesProviderAssetsAndPreservesRuleOrder(t *testing.T) {
	source := t.TempDir()
	target := t.TempDir()
	previous := configuredDataDir.Load()
	defer configuredDataDir.Store(previous)
	configureDataDir(target)
	if err := os.MkdirAll(filepath.Join(source, "providers"), 0700); err != nil {
		t.Fatal(err)
	}
	provider := []byte("proxies: [{name: node, type: trojan, server: example.com, port: 443, password: fixture}]\n")
	if err := os.WriteFile(filepath.Join(source, "providers", "source.yaml"), provider, 0600); err != nil {
		t.Fatal(err)
	}
	profile := []byte("mode: rule\nproxy-providers:\n  source: {type: file, path: providers/source.yaml}\nproxy-groups: [{name: route, type: select, use: [source]}]\nrules: ['DOMAIN,example.com,route','MATCH,DIRECT']\ncustom-preserved: {nested: [a,b]}\n")
	path := filepath.Join(source, "config.yaml")
	if err := os.WriteFile(path, profile, 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := previewLegacyMigration(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Assets) != 1 {
		t.Fatal("provider dependency missing from preview")
	}
	var library profileLibrary
	if _, err := plan.importInto(&library); err != nil {
		t.Fatal(err)
	}
	generated, err := readProfileBytes(library.current())
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	if yaml.Unmarshal(profile, &before) != nil || yaml.Unmarshal(generated, &after) != nil {
		t.Fatal("invalid profile")
	}
	providers := after["proxy-providers"].(map[string]any)
	relocated := providers["source"].(map[string]any)["path"].(string)
	if !pathInside(target, relocated) {
		t.Fatal("migration still depends on source directory")
	}
	actual, err := os.ReadFile(relocated)
	if err != nil || !reflect.DeepEqual(provider, actual) {
		t.Fatal("provider payload changed")
	}
	if !reflect.DeepEqual(before["rules"], after["rules"]) || !reflect.DeepEqual(before["custom-preserved"], after["custom-preserved"]) {
		t.Fatal("rule order or unknown field lost")
	}
	unchanged, err := os.ReadFile(path)
	if err != nil || !reflect.DeepEqual(profile, unchanged) {
		t.Fatal("source profile changed")
	}
}

func TestLegacyMigrationGUIOrderSelectionScriptsAndTaskScope(t *testing.T) {
	source := t.TempDir()
	target := t.TempDir()
	previous := configuredDataDir.Load()
	defer configuredDataDir.Store(previous)
	configureDataDir(target)
	files := map[string]string{
		"profiles.yaml":       "- id: second\n  name: Second\n  generalConfig: {mode: rule}\n  rulesConfig: [{enable: true, type: MATCH, proxy: DIRECT}]\n  scriptConfig: {code: 'const onGenerate = config => ({...config, marker: \"generated\"});'}\n- id: first\n  name: First\n  generalConfig: {mode: direct}\n",
		"user.yaml":           "theme: dark\nlang: zh\nexitOnClose: true\ncloseKernelOnExit: true\nkernel: {profile: first, branch: main}\n",
		"scheduledtasks.yaml": "- id: task\n  name: selected subscriptions\n  type: update::subscription\n  subscriptions: [first]\n  cron: '0 * * * * *'\n  notification: true\n",
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(source, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := previewLegacyMigration(source)
	if err != nil {
		t.Fatal(err)
	}
	var library profileLibrary
	if _, err := plan.importInto(&library); err != nil {
		t.Fatal(err)
	}
	if len(library.Profiles) != 2 || library.Profiles[0].ID != "second" || library.Profiles[1].ID != "first" || library.Selected != 1 {
		t.Fatal("GUI order/selection/ID changed")
	}
	data, err := readProfileBytes(library.Profiles[0].Path)
	if err != nil || !strings.Contains(string(data), "marker: generated") {
		t.Fatal("onGenerate script was not applied")
	}
	var tasks []scheduledTask
	data, err = os.ReadFile(filepath.Join(target, "scheduled-tasks.json"))
	if err != nil || json.Unmarshal(data, &tasks) != nil || len(tasks) != 1 {
		t.Fatal("tasks missing")
	}
	if tasks[0].ID != "task" || !tasks[0].Notify || !tasks[0].Disabled || !reflect.DeepEqual(tasks[0].SubscriptionSources, []string{"first"}) || tasks[0].RefreshSubscriptions {
		t.Fatal("task scope expanded or metadata lost")
	}
	data, err = os.ReadFile(filepath.Join(target, "native-settings.json"))
	if err != nil || !strings.Contains(string(data), "dark") {
		t.Fatal("safe app settings not mapped")
	}
}

func TestLegacySubscriptionStatsMillisecondsAndScriptRetention(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "subscription.yaml"), []byte("proxies: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := yaml.Unmarshal([]byte("id: subscription\nname: Subscription\ntype: Http\nurl: https://example.com/source\npath: subscription.yaml\nexpire: 1700000000000\nupdateTime: 1700000010000\nscript: 'const onSubscribe = proxies => proxies;'\n"), &row); err != nil {
		t.Fatal(err)
	}
	plan := legacyMigrationPlan{}
	plan.previewSubscription(dir, row, 0)
	if len(plan.Profiles) != 1 || plan.Profiles[0].Profile.ID != "subscription" || plan.Profiles[0].Profile.Stats.Expire != 1700000000 || plan.Profiles[0].Profile.Stats.Updated != 1700000010 || len(plan.Profiles[0].SubscribeCode) == 0 {
		t.Fatal("subscription metadata changed")
	}
}

func TestLegacyMigrationReportsUnsupportedDataAndResourceScope(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"profiles.yaml":       "- id: old\n  name: GUI profile\n  generalConfig:\n    mode: rule\n",
		"subscribes.yaml":     "- name: missing\n  type: Http\n  url: https://example.com/private-subscription\n  path: nonexistent.yaml\n  include: special\n",
		"scheduledtasks.yaml": "- type: update::subscription\n  cron: '0 * * * * *'\n  subscriptions: [one]\n- type: update::all::ruleset\n  cron: '0 * * * * *'\n",
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := previewLegacyMigration(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Tasks) != 2 || !plan.Tasks[0].Task.Disabled || !plan.Tasks[1].Task.RefreshRuleSets || len(plan.Tasks[0].Task.SubscriptionSources) != 1 || plan.Tasks[0].Task.SubscriptionSources[0] != "one" {
		t.Fatal("resource scope expanded or task enabled")
	}
	if len(plan.Original) != 3 || len(plan.Warnings) < 3 || strings.Contains(plan.summary(), "private-subscription") {
		t.Fatal("missing loss report or exposed subscription")
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 3 {
		t.Fatal("preview changed directory")
	}
}

func TestLegacyMigrationImportPreservesExistingProfileAndSource(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "source.yaml")
	if err := os.WriteFile(path, []byte("mode: direct\n"), 0600); err != nil {
		t.Fatal(err)
	}
	plan, err := previewLegacyMigration(path)
	if err != nil {
		t.Fatal(err)
	}
	library := profileLibrary{Profiles: []savedProfile{{Name: "existing", Path: "existing.yaml"}}}
	if _, err := plan.importInto(&library); err != nil {
		t.Fatal(err)
	}
	if len(library.Profiles) != 2 || library.Profiles[0].Name != "existing" || library.Profiles[1].Path == path {
		t.Fatal("existing profile or source context changed")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "mode: direct\n" {
		t.Fatal("source overwritten")
	}
}

func TestLegacyGUIProfileMigrationResolvesGroupsNodesRulesAndMixin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nodes.yaml")
	if err := os.WriteFile(path, []byte("proxies:\n  - name: node\n    type: trojan\n    server: example.com\n    port: 443\n    password: pw\n"), 0600); err != nil {
		t.Fatal(err)
	}
	original := map[string][]byte{"subscribes.yaml": []byte("- id: sub\n  name: source\n  path: nodes.yaml\n")}
	var profile map[string]any
	text := "name: GUI\ngeneralConfig:\n  mode: rule\n  mixed-port: 7890\ndnsConfig:\n  hosts:\n    example.com: 1.1.1.1,2.2.2.2\nproxyGroupsConfig:\n  - id: group\n    name: selected\n    type: select\n    proxies:\n      - id: node-id\n        type: sub\n        name: node\n    use: [sub]\nrulesConfig:\n  - type: DOMAIN\n    payload: example.com\n    proxy: group\n    enable: true\nmixinConfig:\n  priority: mixin\n  config: 'custom-field: preserved'\n"
	if err := yaml.Unmarshal([]byte(text), &profile); err != nil {
		t.Fatal(err)
	}
	data, err := generateLegacyGUIProfile(dir, profile, original)
	if err != nil {
		t.Fatal(err)
	}
	var generated map[string]any
	if err := yaml.Unmarshal(data, &generated); err != nil {
		t.Fatal(err)
	}
	if generated["custom-field"] != "preserved" || len(legacyRows(generated["proxies"])) != 1 {
		t.Fatal("lost mixin or referenced node")
	}
	providers, _ := generated["proxy-providers"].(map[string]any)
	provider, _ := providers["sub"].(map[string]any)
	if provider["path"] != path || !strings.Contains(string(data), "DOMAIN,example.com,selected") {
		t.Fatalf("lost provider context or group resolution: %s", data)
	}
}

func TestLegacyPluginMigrationPreservesSettingsAndContext(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plugin.js"), []byte("const onRun = () => null;"), 0600); err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	text := "id: old-plugin\nname: migrated\npath: plugin.js\nconfiguration:\n  - key: enabled\n    title: Enabled\n    value: true\n    component: Switch\ntriggers: ['on::generate', 'on::startup']\nmenus:\n  Run: onRun\ncontext:\n  profiles:\n    Apply: onRun\n"
	if err := yaml.Unmarshal([]byte(text), &row); err != nil {
		t.Fatal(err)
	}
	plan := legacyMigrationPlan{}
	plan.previewPlugin(dir, row, 0)
	if len(plan.Plugins) != 1 {
		t.Fatal("plugin not migrated")
	}
	plugin := plan.Plugins[0].Plugin
	if !plugin.Disabled || plugin.CatalogID != "old-plugin" || plugin.Settings["enabled"] != true || plugin.Menus["Run"] != "onRun" || plugin.Context["profiles"]["Apply"] != "onRun" || !plugin.OnGenerate || len(plugin.Triggers) != 1 || plugin.Triggers[0] != "onStartup" {
		t.Fatalf("plugin metadata/settings lost: %#v", plugin)
	}
}

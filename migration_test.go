package main

import (
	"os"
	"path/filepath"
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
	if err != nil || len(plan.Profiles) != 1 || plan.Profiles[0].Profile.Path != path || len(plan.Profiles[0].Data) != 0 {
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
	if len(plan.Tasks) != 1 || !plan.Tasks[0].Task.Disabled || !plan.Tasks[0].Task.RefreshRuleSets {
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
	if len(library.Profiles) != 2 || library.Profiles[0].Name != "existing" || library.Profiles[1].Path != path {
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

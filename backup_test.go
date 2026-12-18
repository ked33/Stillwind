package main

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDataBackupRestoresIntoNewDirectoryAndRewritesPaths(t *testing.T) {
	previousSettings, previousLocale := nativeSettingsState.Load(), nativeLocaleState.Load()
	defer nativeSettingsState.Store(previousSettings)
	defer nativeLocaleState.Store(previousLocale)
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	base, err := stillwindDataDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "profiles"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "profiles", "source.yaml")
	if err := os.WriteFile(path, []byte("mode: direct\n"), 0600); err != nil {
		t.Fatal(err)
	}
	library := profileLibrary{Profiles: []savedProfile{{Name: "saved", Path: path}}}
	if err := library.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "locales"), 0700); err != nil {
		t.Fatal(err)
	}
	locale := nativeLocale{Code: "ja", Name: "日本語", Strings: map[string]string{"导入配置": "設定を読み込む"}}
	if err := writeJSON(filepath.Join(base, "locales", "ja.json"), locale); err != nil {
		t.Fatal(err)
	}
	settings := defaultNativeSettings()
	settings.Language = "ja"
	if err := writeJSON(filepath.Join(base, "native-settings.json"), settings); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(base, "core-launch.json"), coreLaunchSettings{Channel: "alpha", CPU: "v2"}); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(dir, "backup.zip")
	if _, err := createDataBackup(archivePath); err != nil {
		t.Fatal(err)
	}
	restored, err := restoreDataBackup(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(restored, "profile-library.json"))
	if err != nil || !strings.Contains(string(data), filepath.Base(restored)) {
		t.Fatalf("paths not rewritten: %s, %v", data, err)
	}
	if _, err := applyRestoredDataBackup(restored); err != nil {
		t.Fatal(err)
	}
	settings, err = readNativeSettings()
	if err != nil || settings.Language != "ja" {
		t.Fatal("native settings/locale not restored")
	}
	launch, err := readCoreLaunchSettings()
	if err != nil || launch.Channel != "alpha" || launch.CPU != "v2" {
		t.Fatal("core launch settings not restored")
	}
	updated, err := readLibrary()
	if err != nil || !pathInside(restored, updated.current()) {
		t.Fatal("restored profile not applied")
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != "mode: direct\n" {
		t.Fatal("original configuration overwritten")
	}
}

func TestDataBackupRelocatesYAMLProviderPathsAndLeavesPluginJSONBytes(t *testing.T) {
	dir := t.TempDir()
	previous := configuredDataDir.Load()
	defer configuredDataDir.Store(previous)
	base := filepath.Join(dir, "data")
	configureDataDir(base)
	if err := os.MkdirAll(filepath.Join(base, "providers"), 0700); err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(base, "providers", "source.yaml")
	if err := os.WriteFile(provider, []byte("proxies: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "profile.yaml")
	quoted, _ := json.Marshal(provider)
	if err := os.WriteFile(path, []byte("proxy-providers:\n  source: {type: file, path: "+string(quoted)+"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	module := []byte("{\n  \"value\": 1\n}\n")
	if err := os.WriteFile(filepath.Join(base, "plugins", "module.json"), module, 0600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "backup.zip")
	if _, err := createDataBackup(archive); err != nil {
		t.Fatal(err)
	}
	restored, err := restoreDataBackup(archive)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := os.ReadFile(filepath.Join(restored, "profile.yaml"))
	if err != nil || !strings.Contains(string(profile), filepath.Base(restored)) {
		t.Fatal("absolute YAML provider path retained old root")
	}
	actual, err := os.ReadFile(filepath.Join(restored, "plugins", "module.json"))
	if err != nil || string(actual) != string(module) {
		t.Fatal("module JSON formatting was rewritten")
	}
}

func TestDataBackupRejectsTraversalAndDoesNotOverwriteArchive(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "bad.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	archive := zip.NewWriter(file)
	entry, err := archive.Create("../escape.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("mode: direct")); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreDataBackup(path); err == nil {
		t.Fatal("accepted archive traversal")
	}
	if _, err := createDataBackup(path); err == nil {
		t.Fatal("overwrote existing archive")
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.yaml")); !os.IsNotExist(err) {
		t.Fatal("wrote outside restore directory")
	}
}

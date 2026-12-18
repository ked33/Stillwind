package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const backupFileLimit = 64 << 20
const backupTotalLimit = 256 << 20
const backupEntryLimit = 10000
const backupManifestName = "stillwind-backup.json"

type dataBackupManifest struct {
	Version          int
	OriginalRoot     string
	ExternalProfiles int
}

func pathInside(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func createDataBackup(destination string) (string, error) {
	base, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(base)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("数据目录不是普通目录")
	}
	if !filepath.IsAbs(destination) || pathInside(base, destination) {
		return "", errors.New("备份文件须为数据目录之外的绝对路径")
	}
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	archive := zip.NewWriter(file)
	completed := false
	defer func() {
		if !completed {
			file.Close()
			os.Remove(destination)
		}
	}()
	manifest := dataBackupManifest{Version: 1, OriginalRoot: base}
	if library, err := readLibrary(); err == nil {
		for _, profile := range library.Profiles {
			if !pathInside(base, profile.Path) {
				manifest.ExternalProfiles++
			}
		}
	}
	entry, err := archive.Create(backupManifestName)
	if err != nil {
		return "", err
	}
	if err := json.NewEncoder(entry).Encode(manifest); err != nil {
		return "", err
	}
	var total int64
	var entries int
	err = filepath.WalkDir(base, func(path string, item fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == base {
			return nil
		}
		if item.Type()&os.ModeSymlink != 0 {
			return errors.New("数据目录包含软链接，无法安全备份")
		}
		if item.IsDir() {
			return nil
		}
		info, err := item.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return errors.New("数据目录包含非普通文件")
		}
		entries++
		if entries > backupEntryLimit || info.Size() > backupFileLimit || info.Size() > backupTotalLimit-total {
			return errors.New("备份超过 10000 个文件、单文件 64 MiB 或总量 256 MiB")
		}
		relative, err := filepath.Rel(base, path)
		if err != nil || !filepath.IsLocal(relative) {
			return errors.New("备份路径越界")
		}
		if relative == backupManifestName {
			return errors.New("数据目录包含保留的备份清单名称")
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return err
		}
		header.Name, header.Method = filepath.ToSlash(relative), zip.Deflate
		writer, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}
		reader, err := os.Open(path)
		if err != nil {
			return err
		}
		size, copyErr := io.Copy(writer, io.LimitReader(reader, backupFileLimit+1))
		if err := errors.Join(copyErr, reader.Close()); err != nil {
			return err
		}
		if size > backupFileLimit || size > backupTotalLimit-total {
			return errors.New("备份期间文件增长超过限制")
		}
		total += size
		return nil
	})
	if err := errors.Join(err, archive.Close(), file.Sync(), file.Close()); err != nil {
		return "", err
	}
	completed = true
	return fmt.Sprintf("备份完成：%d 个文件。%d 个外部配置只保存路径，请单独保留源文件。", entries, manifest.ExternalProfiles), nil
}

func validateBackupEntry(entry *zip.File) (string, error) {
	name := entry.Name
	if strings.Contains(name, "\\") || strings.Contains(name, ":") || strings.ContainsRune(name, '\x00') || strings.HasPrefix(name, "/") {
		return "", errors.New("备份包含非法路径")
	}
	relative := filepath.FromSlash(strings.TrimSuffix(name, "/"))
	if relative == "" || !filepath.IsLocal(relative) || filepath.Clean(relative) != relative {
		return "", errors.New("备份包含越界或不规范路径")
	}
	for _, component := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
		if strings.TrimRight(component, ". ") != component {
			return "", errors.New("备份包含 Windows 不规范文件名")
		}
		stem := strings.ToUpper(strings.SplitN(component, ".", 2)[0])
		if stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" || len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9' {
			return "", errors.New("备份包含 Windows 保留文件名")
		}
	}
	if entry.Mode()&os.ModeSymlink != 0 || !entry.FileInfo().IsDir() && !entry.Mode().IsRegular() {
		return "", errors.New("备份包含软链接或非普通文件")
	}
	if entry.UncompressedSize64 > backupFileLimit {
		return "", errors.New("备份单文件超过 64 MiB")
	}
	return relative, nil
}

// restoreDataBackup extracts into a fresh directory and returns it. Existing data
// and source configurations remain untouched until applyRestoredDataBackup is called.
func restoreDataBackup(archivePath string) (string, error) {
	if !filepath.IsAbs(archivePath) {
		return "", errors.New("请输入备份文件的绝对路径")
	}
	info, err := os.Stat(archivePath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 300<<20 {
		return "", errors.New("备份文件不是普通文件或超过 300 MiB")
	}
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		return "", err
	}
	defer archive.Close()
	if len(archive.File) > backupEntryLimit+1 {
		return "", errors.New("备份文件数量超过 10000")
	}
	seen := make(map[string]bool)
	var manifest dataBackupManifest
	var total uint64
	for _, entry := range archive.File {
		name, err := validateBackupEntry(entry)
		if err != nil {
			return "", err
		}
		folded := strings.ToLower(name)
		if seen[folded] {
			return "", errors.New("备份包含重复路径")
		}
		seen[folded] = true
		if entry.UncompressedSize64 > backupTotalLimit-total {
			return "", errors.New("备份解压总量超过 256 MiB")
		}
		total += entry.UncompressedSize64
		if name == backupManifestName {
			reader, err := entry.Open()
			if err != nil {
				return "", err
			}
			err = json.NewDecoder(io.LimitReader(reader, 64<<10)).Decode(&manifest)
			if err := errors.Join(err, reader.Close()); err != nil {
				return "", errors.New("备份清单无效")
			}
		}
	}
	if manifest.Version != 1 || !filepath.IsAbs(manifest.OriginalRoot) {
		return "", errors.New("不是支持的 Stillwind 数据备份")
	}
	base, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "restore-*")
	if err != nil {
		return "", err
	}
	// Do not recursively delete untrusted paths on failure. A fresh restore directory
	// is left for inspection, and never becomes active after a failed extraction.
	for _, entry := range archive.File {
		name, _ := validateBackupEntry(entry)
		output := filepath.Join(dir, name)
		if !pathInside(dir, output) {
			return "", errors.New("恢复路径越界")
		}
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(output, 0700); err != nil {
				return "", err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(output), 0700); err != nil {
			return "", err
		}
		file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return "", err
		}
		reader, err := entry.Open()
		if err != nil {
			file.Close()
			return "", err
		}
		size, copyErr := io.Copy(file, io.LimitReader(reader, backupFileLimit+1))
		if err := errors.Join(copyErr, reader.Close(), file.Close()); err != nil {
			return "", err
		}
		if size > backupFileLimit || uint64(size) != entry.UncompressedSize64 {
			return "", errors.New("备份大小或内容校验失败")
		}
	}
	// Rewrite JSON paths rooted in the backed-up directory, keeping external paths.
	err = filepath.WalkDir(dir, func(path string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if item.IsDir() || filepath.Ext(path) != ".json" || filepath.Base(path) == backupManifestName {
			return nil
		}
		relative, _ := filepath.Rel(dir, path)
		known := filepath.Dir(relative) == "." || relative == filepath.Join("plugins", "manifest.json")
		if !known {
			return nil
		}
		data, err := readProfileBytes(path)
		if err != nil {
			return err
		}
		var value any
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return errors.New("备份 JSON 数据无效")
		}
		return writeJSON(path, rewriteBackupPaths(value, manifest.OriginalRoot, dir))
	})
	if err != nil {
		return "", err
	}
	err = filepath.WalkDir(dir, func(path string, item fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if item.IsDir() || filepath.Ext(path) != ".yaml" && filepath.Ext(path) != ".yml" {
			return nil
		}
		data, err := readProfileBytes(path)
		if err != nil {
			return err
		}
		var value any
		if yaml.Unmarshal(data, &value) != nil {
			return nil
		}
		before, err := yaml.Marshal(value)
		if err != nil {
			return err
		}
		value = rewriteBackupPaths(value, manifest.OriginalRoot, dir)
		after, err := yaml.Marshal(value)
		if err != nil {
			return err
		}
		if bytes.Equal(before, after) {
			return nil
		}
		return writePluginFile(path, after)
	})
	if err != nil {
		return "", err
	}
	return dir, nil
}

func rewriteBackupPaths(value any, original, restored string) any {
	switch node := value.(type) {
	case string:
		if filepath.IsAbs(node) && pathInside(original, node) {
			relative, err := filepath.Rel(original, node)
			if err == nil {
				return filepath.Join(restored, relative)
			}
		}
	case []any:
		for i, child := range node {
			node[i] = rewriteBackupPaths(child, original, restored)
		}
	case map[string]any:
		for key, child := range node {
			node[key] = rewriteBackupPaths(child, original, restored)
		}
	}
	return value
}

// The caller must stop core and schedulers first. Only Stillwind's known manifests
// are applied; YAML remains in the fresh restore directory and is never overwritten.
func applyRestoredDataBackup(directory string) (string, error) {
	base, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	if filepath.Dir(directory) != base || !strings.HasPrefix(filepath.Base(directory), "restore-") {
		return "", errors.New("请选择本次解压得到的恢复目录")
	}
	var manifest dataBackupManifest
	data, err := readProfileBytes(filepath.Join(directory, backupManifestName))
	if err != nil || json.Unmarshal(data, &manifest) != nil || manifest.Version != 1 {
		return "", errors.New("恢复目录没有有效清单")
	}
	files := make(map[string]any)
	for _, name := range []string{"profile-library.json", "rule-sets.json", "scheduled-tasks.json", "connection-settings.json", "desktop-settings.json", "native-settings.json", "core-launch.json", "download-settings.json", filepath.Join("plugins", "manifest.json")} {
		data, err := readProfileBytes(filepath.Join(directory, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		var value any
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return "", errors.New("恢复清单 JSON 无效")
		}
		if name == "native-settings.json" {
			parsed, err := parseNativeSettings(string(data))
			if err != nil {
				return "", err
			}
			value = parsed
		}
		if name == "core-launch.json" {
			parsed, err := parseCoreLaunchSettings(string(data))
			if err != nil {
				return "", err
			}
			value = parsed
		}
		files[name] = value
	}
	localeFiles, err := os.ReadDir(filepath.Join(directory, "locales"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, entry := range localeFiles {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || filepath.Ext(entry.Name()) != ".json" {
			return "", errors.New("语言包目录含非普通 JSON 文件")
		}
		data, err := readProfileBytes(filepath.Join(directory, "locales", entry.Name()))
		if err != nil {
			return "", err
		}
		locale, err := parseNativeLocale(data)
		if err != nil {
			return "", err
		}
		if locale.Code+".json" != entry.Name() || locale.Code == "en" || locale.Code == "zh-CN" {
			return "", errors.New("备份语言包文件名与 Code 不符或覆盖内置语言")
		}
		files[filepath.Join("locales", locale.Code+".json")] = locale
	}
	if settings, ok := files["native-settings.json"].(nativeSettings); ok && settings.Language != "en" && settings.Language != "zh-CN" {
		if _, included := files[filepath.Join("locales", settings.Language+".json")]; !included {
			return "", errors.New("备份缺少当前设置引用的第三方语言包")
		}
	}
	pluginNames := make(map[string]string)
	moduleDir := filepath.Join(directory, "plugins")
	if info, err := os.Stat(moduleDir); err == nil && info.IsDir() {
		err = filepath.WalkDir(moduleDir, func(source string, item fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if item.IsDir() {
				return nil
			}
			if item.Type()&os.ModeSymlink != 0 {
				return errors.New("恢复插件模块包含软链接")
			}
			extension := strings.ToLower(filepath.Ext(source))
			if extension != ".js" && extension != ".mjs" && extension != ".cjs" && extension != ".json" {
				return nil
			}
			relative, err := filepath.Rel(moduleDir, source)
			if err != nil || !filepath.IsLocal(relative) {
				return errors.New("恢复模块路径越界")
			}
			if relative == "manifest.json" {
				return nil
			}
			data, err := readProfileBytes(source)
			if err != nil {
				return err
			}
			destination := filepath.Join(base, "plugins", relative)
			if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
				return err
			}
			return writeNewOrMatchingFile(destination, data)
		})
		if err != nil {
			return "", err
		}
	}
	if values, ok := files[filepath.Join("plugins", "manifest.json")].([]any); ok {
		for _, value := range values {
			plugin, ok := value.(map[string]any)
			if !ok {
				return "", errors.New("备份插件清单无效")
			}
			name, _ := plugin["File"].(string)
			if !filepath.IsLocal(name) || filepath.Base(name) != name || filepath.Ext(name) != ".js" {
				return "", errors.New("备份插件路径无效")
			}
			data, err := readProfileBytes(filepath.Join(directory, "plugins", name))
			if err != nil {
				return "", err
			}
			digest := sha256.Sum256(append([]byte(directory+"\x00"+name), data...))
			replacement := fmt.Sprintf("plugin-restored-%x.js", digest[:12])
			pluginNames[name], plugin["File"] = replacement, replacement
			plugin["Disabled"] = true
			if err := os.MkdirAll(filepath.Join(base, "plugins"), 0700); err != nil {
				return "", err
			}
			path := filepath.Join(base, "plugins", replacement)
			if err := writeNewOrMatchingFile(path, data); err != nil {
				return "", err
			}
		}
	}
	if tasks, ok := files["scheduled-tasks.json"].([]any); ok {
		for _, value := range tasks {
			if task, ok := value.(map[string]any); ok {
				if name, ok := task["PluginFile"].(string); ok && name != "" {
					replacement, ok := pluginNames[name]
					if !ok {
						return "", errors.New("备份任务引用了缺失的插件")
					}
					task["PluginFile"] = replacement
				}
				task["Disabled"] = true
			}
		}
	}
	manifests := make(map[string]any)
	for name, value := range files {
		manifests[filepath.Join(base, name)] = value
	}
	if err := replaceOwnedManifests(manifests); err != nil {
		return "", err
	}
	return fmt.Sprintf("已恢复 %d 份数据清单；插件和计划任务默认停用。%d 个外部配置仍依赖原文件。", len(files), manifest.ExternalProfiles), nil
}

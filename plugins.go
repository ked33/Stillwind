package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type installedPlugin struct {
	Name     string
	File     string
	Disabled bool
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

func (store *pluginLibrary) install(path, name string) error {
	path = strings.TrimSpace(path)
	if !filepath.IsAbs(path) {
		return errors.New("请输入本地插件 JavaScript 文件的绝对路径")
	}
	if len(store.plugins) >= 100 {
		return errors.New("已安装插件达 100 个")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(path)
	}
	input, err := os.Open(path)
	if err != nil {
		return err
	}
	defer input.Close()
	data, err := io.ReadAll(io.LimitReader(input, maxScriptBytes+1))
	if err != nil {
		return err
	}
	if len(data) == 0 || len(data) > maxScriptBytes {
		return errors.New("插件为空或超过 1 MiB")
	}
	if err := validatePluginScript(data); err != nil {
		return err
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
	store.plugins = append(store.plugins, installedPlugin{Name: name, File: filepath.Base(output.Name())})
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
	plugin := store.plugins[index]
	if plugin.Disabled {
		return "", errors.New("插件已停用")
	}
	path, err := store.scriptPath(plugin)
	if err != nil {
		return "", err
	}
	output, err := runJavaScript(ctx, path, "onRun", "null", false, true)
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

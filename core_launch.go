package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type coreLaunchSettings struct {
	Channel string
	CPU     string
	Args    []string
	Env     map[string]string
}

func coreSettingsPath() (string, error) {
	dir, err := stillwindDataDir()
	return filepath.Join(dir, "core-launch.json"), err
}

func readCoreLaunchSettings() (coreLaunchSettings, error) {
	settings := coreLaunchSettings{Channel: "stable", CPU: "compatible"}
	path, err := coreSettingsPath()
	if err != nil {
		return settings, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	defer file.Close()
	if err := json.NewDecoder(io.LimitReader(file, 64<<10)).Decode(&settings); err != nil {
		return settings, err
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return settings, err
	}
	return parseCoreLaunchSettings(string(data))
}

func parseCoreLaunchSettings(text string) (coreLaunchSettings, error) {
	var settings coreLaunchSettings
	trimmed := strings.TrimSpace(text)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return settings, errors.New("核心运行参数必须是 JSON 对象")
	}
	if len(text) > 64<<10 || json.Unmarshal([]byte(text), &settings) != nil {
		return settings, errors.New("请输入有效核心运行参数 JSON")
	}
	if settings.Channel == "" {
		settings.Channel = "stable"
	}
	if settings.Channel != "stable" && settings.Channel != "alpha" {
		return settings, errors.New("核心通道请选择 stable 或 alpha")
	}
	if settings.CPU == "" {
		settings.CPU = "compatible"
	}
	switch settings.CPU {
	case "compatible", "v1", "v2", "v3":
	default:
		return settings, errors.New("CPU 等级无效")
	}
	if len(settings.Args) > 32 || len(settings.Env) > 32 {
		return settings, errors.New("核心参数或环境变量过多")
	}
	for _, arg := range settings.Args {
		flag := strings.SplitN(strings.TrimLeft(arg, "-"), "=", 2)[0]
		if strings.ContainsRune(arg, 0) || flag == "d" || flag == "f" || flag == "t" || flag == "v" {
			return settings, errors.New("配置路径、校验和版本参数由 Stillwind 管理")
		}
	}
	for name, value := range settings.Env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return settings, errors.New("核心环境变量格式无效")
		}
	}
	return settings, nil
}

func applyCoreLaunchSettings(cmd *exec.Cmd, settings coreLaunchSettings) {
	cmd.Args = append(cmd.Args, settings.Args...)
	cmd.Env = os.Environ()
	for name, value := range settings.Env {
		prefix := strings.ToUpper(name) + "="
		filtered := cmd.Env[:0]
		for _, current := range cmd.Env {
			if !strings.HasPrefix(strings.ToUpper(current), prefix) {
				filtered = append(filtered, current)
			}
		}
		cmd.Env = append(filtered, name+"="+value)
	}
}

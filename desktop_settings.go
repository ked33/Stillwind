package main

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type desktopFrame struct {
	X, Y, Width, Height float64
}

type desktopSettings struct {
	CloseToTray    bool
	StartHidden    bool
	StartMinimized bool
	StartupDelay   int
	AlwaysOnTop    bool
	FullScreen     bool
	ExcludeCapture bool
	Frame          desktopFrame
	Maximized      bool
	HotKeys        map[string]string
}

func desktopSettingsPath() (string, error) {
	dir, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "desktop-settings.json"), nil
}

func readDesktopSettings() (desktopSettings, error) {
	path, err := desktopSettingsPath()
	if err != nil {
		return desktopSettings{}, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return desktopSettings{}, nil
	}
	if err != nil {
		return desktopSettings{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil {
		return desktopSettings{}, err
	}
	return parseDesktopSettings(string(data))
}

func parseDesktopSettings(text string) (desktopSettings, error) {
	var settings desktopSettings
	if len(text) > 64<<10 {
		return settings, errors.New("桌面设置超过 64 KiB")
	}
	text = strings.TrimSpace(text)
	if text == "" || text[0] != '{' {
		return settings, errors.New("桌面设置必须是有效的 JSON 对象")
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&settings); err != nil {
		return desktopSettings{}, errors.New("桌面设置必须是有效的 JSON 对象")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return desktopSettings{}, errors.New("桌面设置只能包含一个 JSON 对象")
	}
	if settings.StartupDelay < 0 || settings.StartupDelay > 300 {
		return desktopSettings{}, errors.New("启动延时应为 0–300 秒")
	}
	f := settings.Frame
	for _, value := range []float64{f.X, f.Y, f.Width, f.Height} {
		if math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) > 100000 {
			return desktopSettings{}, errors.New("窗口位置或尺寸无效")
		}
	}
	if (f.Width != 0 || f.Height != 0) && (f.Width < 320 || f.Height < 240 || f.Width > 16384 || f.Height > 16384) {
		return desktopSettings{}, errors.New("窗口尺寸应为 320×240 至 16384×16384")
	}
	seen := make(map[string]bool)
	for action, key := range settings.HotKeys {
		if !desktopActionAllowed(action) {
			return desktopSettings{}, errors.New("未知的桌面快捷键操作：" + action)
		}
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			delete(settings.HotKeys, action)
			continue
		}
		canonical, ok := normalizeDesktopHotKey(key)
		if !ok {
			return desktopSettings{}, errors.New("快捷键需要修饰键和一个按键，如 ctrl+alt+s")
		}
		if seen[canonical] {
			return desktopSettings{}, errors.New("多个操作使用了相同的快捷键")
		}
		seen[canonical] = true
		settings.HotKeys[action] = canonical
	}
	return settings, nil
}

func desktopActionAllowed(action string) bool {
	switch action {
	case "window", "start", "stop", "restart", "tun", "proxy", "rule", "global", "direct", "fullscreen":
		return true
	}
	return false
}

func normalizeDesktopHotKey(key string) (string, bool) {
	parts := strings.Split(key, "+")
	if len(parts) < 2 || len(parts) > 5 {
		return "", false
	}
	modifiers := map[string]bool{}
	for _, part := range parts[:len(parts)-1] {
		part = strings.TrimSpace(part)
		switch part {
		case "ctrl", "alt", "shift", "mod":
		default:
			return "", false
		}
		if modifiers[part] {
			return "", false
		}
		modifiers[part] = true
	}
	if modifiers["ctrl"] && modifiers["mod"] {
		return "", false
	}
	button := strings.TrimSpace(parts[len(parts)-1])
	valid := len(button) == 1 && (button[0] >= 'a' && button[0] <= 'z' || button[0] >= '0' && button[0] <= '9')
	if len(button) > 1 && strings.HasPrefix(button, "f") {
		number, err := strconv.Atoi(button[1:])
		valid = err == nil && number >= 1 && number <= 24
	}
	switch button {
	case "space", "enter", "tab", "escape", "home", "end", "pageup", "pagedown", "up", "down", "left", "right", "insert", "delete":
		valid = true
	}
	if !valid {
		return "", false
	}
	parts = parts[:0]
	for _, name := range []string{"ctrl", "mod", "alt", "shift"} {
		if modifiers[name] {
			parts = append(parts, name)
		}
	}
	return strings.Join(append(parts, button), "+"), true
}

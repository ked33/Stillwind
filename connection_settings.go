package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

type connectionSettings struct {
	StartCore bool
	KeepCore bool
	RestartOnProfileChange bool
	ForceTUN bool
	SystemProxy bool
	ProxyKind string
	ProxyBypass string
}

func connectionSettingsPath() (string, error) {
	dir, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "connection-settings.json"), nil
}

func readConnectionSettings() (connectionSettings, error) {
	var settings connectionSettings
	path, err := connectionSettingsPath()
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
		return connectionSettings{}, err
	}
	return settings, nil
}

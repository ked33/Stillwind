package main

import (
	"context"
	"encoding/json"
	"errors"
	"gopkg.in/yaml.v3"
)

func prepareCoreDocument(ctx context.Context, path string, document *yaml.Node) error {
	store, err := openPluginLibrary()
	if err != nil {
		return err
	}
	active := false
	for _, plugin := range store.plugins {
		if plugin.Disabled {
			continue
		}
		for _, hook := range plugin.Triggers {
			if hook == "onBeforeCoreStart" {
				active = true
			}
		}
	}
	if !active {
		return nil
	}
	var config map[string]any
	if err := document.Decode(&config); err != nil {
		return err
	}
	config, err = store.transformBeforeCoreStart(ctx, config, map[string]any{"path": path})
	if err != nil {
		return err
	}
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	root, err := parseProfileYAML(data)
	if err != nil {
		return errors.New("onBeforeCoreStart 返回的配置无效")
	}
	*document = *root
	return nil
}

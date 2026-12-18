package main

import (
	"errors"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

func openProfileDocument(path string) (*yaml.Node, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
	if err := errors.Join(readErr, file.Close()); err != nil {
		return nil, err
	}
	return parseProfileYAML(data)
}

func tunEnabled(document *yaml.Node) (bool, error) {
	var settings struct {
		TUN struct {
			Enable bool
		}
	}
	if err := document.Decode(&settings); err != nil {
		return false, errors.New("无法读取配置的 TUN 设置")
	}
	return settings.TUN.Enable, nil
}

func withWindowsTUN(document *yaml.Node) ([]byte, error) {
	root := document.Content[0]
	tun := yamlField(root, "tun")
	if tun == nil {
		tun = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendYAMLField(root, "tun", tun)
	}
	if tun.Kind != yaml.MappingNode {
		return nil, errors.New("启用 Windows TUN 需要映射形式的 tun 设置")
	}
	enable := yamlField(tun, "enable")
	if enable == nil {
		appendYAMLField(tun, "enable", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	} else {
		enable.Kind, enable.Tag, enable.Value = yaml.ScalarNode, "!!bool", "true"
		enable.Content, enable.Alias = nil, nil
		enable.Style = 0
	}
	if yamlField(tun, "auto-route") == nil {
		appendYAMLField(tun, "auto-route", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	}
	data, err := yaml.Marshal(document)
	if len(data) > maxProfileBytes {
		return nil, errors.New("生成配置超过 8 MiB")
	}
	return data, err
}

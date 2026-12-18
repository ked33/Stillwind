package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestWindowsTUNProfile(t *testing.T) {
	source := []byte("tun:\n  enable: false\n  auto-route: false\n  stack: mixed\nproxy-providers:\n  existing:\n    path: ./existing.yaml\n")
	document, err := parseProfileYAML(source)
	if err != nil {
		t.Fatal(err)
	}
	if enabled, err := tunEnabled(document); err != nil || enabled {
		t.Fatalf("original TUN state = %t, %v", enabled, err)
	}
	generated, err := withWindowsTUN(document)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		TUN struct {
			Enable bool
			AutoRoute bool `yaml:"auto-route"`
			Stack string
		}
	}
	if err := yaml.Unmarshal(generated, &config); err != nil {
		t.Fatal(err)
	}
	if !config.TUN.Enable || config.TUN.AutoRoute || config.TUN.Stack != "mixed" || !strings.Contains(string(generated), "path: ./existing.yaml") {
		t.Fatalf("unexpected generated config %s", generated)
	}
}

func TestWindowsTUNDefaults(t *testing.T) {
	document, err := parseProfileYAML([]byte("mode: rule"))
	if err != nil {
		t.Fatal(err)
	}
	generated, err := withWindowsTUN(document)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(generated), "enable: true") || !strings.Contains(string(generated), "auto-route: true") {
		t.Fatalf("missing TUN defaults in %s", generated)
	}
}

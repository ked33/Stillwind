package main

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAndroidVPNProfileUsesServiceDescriptor(t *testing.T) {
	document, err := parseProfileYAML([]byte("tun:\n  enable: false\n  device: desktop\n  file-descriptor: 99\n  auto-route: true\n  exclude-package: [old.example]\n  mtu: 1500\n  stack: mixed\nproxy-providers:\n  remote:\n    path: ./remote.yaml\n"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := androidVPNProfile(document, 42)
	if err != nil {
		t.Fatal(err)
	}
	var result struct{ TUN map[string]any }
	if err := yaml.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if result.TUN["file-descriptor"] != 42 || result.TUN["auto-route"] != false || result.TUN["enable"] != true || result.TUN["mtu"] != 1500 || result.TUN["stack"] != "mixed" {
		t.Fatalf("unexpected TUN config %#v", result.TUN)
	}
	for _, key := range []string{"device", "exclude-package"} {
		if _, present := result.TUN[key]; present {
			t.Errorf("Android retained desktop key %q", key)
		}
	}
	if !strings.Contains(string(data), "path: ./remote.yaml") {
		t.Fatal("provider path was lost")
	}
}

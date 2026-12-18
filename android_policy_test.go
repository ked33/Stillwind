package main

import (
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"testing"
)

func TestAndroidRuntimePolicyOverridesOnlyRequestedSettings(t *testing.T) {
	dir := pluginTestData(t)
	if err := os.WriteFile(filepath.Join(dir, "android-vpn-settings.json"), []byte(`{"ipv6":false,"dnsHijacking":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	doc, err := parseProfileYAML([]byte("mode: rule\ndns:\n  nameserver: [https://example.invalid/dns-query]\ntun:\n  stack: mixed\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := applyAndroidRuntimePolicy(doc); err != nil {
		t.Fatal(err)
	}
	var values struct {
		IPv6 bool
		DNS  struct {
			Enable     bool
			Nameserver []string
		}
		TUN map[string]any
	}
	if err := doc.Decode(&values); err != nil {
		t.Fatal(err)
	}
	if values.IPv6 || !values.DNS.Enable || len(values.DNS.Nameserver) != 1 || values.DNS.Nameserver[0] != "https://example.invalid/dns-query" || values.TUN["stack"] != "mixed" {
		t.Fatalf("unexpected values %#v", values)
	}
	data, err := yaml.Marshal(doc)
	if err != nil || len(data) == 0 {
		t.Fatal(err)
	}
}

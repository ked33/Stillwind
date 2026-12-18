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
	options, err := readAndroidTUNOptions(document)
	if err != nil {
		t.Fatal(err)
	}
	data, err := androidVPNProfile(document, 42, options)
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

func TestAndroidTUNOptionsMatchAddressFamily(t *testing.T) {
	for _, tc := range []struct {
		source string
		ipv6 bool
		mtu int
	}{
		{"mode: rule", true, 1500},
		{"ipv6: false\ntun:\n  mtu: 1200", false, 1200},
		{"ipv6: true\ntun:\n  mtu: 1280", true, 1280},
	} {
		document, err := parseProfileYAML([]byte(tc.source))
		if err != nil {
			t.Fatal(err)
		}
		options, err := readAndroidTUNOptions(document)
		if err != nil || options.IPv6 != tc.ipv6 || options.MTU != tc.mtu {
			t.Fatalf("options = %+v, %v for %s", options, err, tc.source)
		}
		data, err := androidVPNProfile(document, 42, options)
		if err != nil || strings.Contains(string(data), "fdfe:dcba:9876::1/126") != tc.ipv6 {
			t.Fatalf("address mismatch: %s, %v", data, err)
		}
	}
	document, err := parseProfileYAML([]byte("ipv6: true\ntun:\n  mtu: 1200"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readAndroidTUNOptions(document); err == nil {
		t.Fatal("accepted IPv6 MTU below 1280")
	}
}

func TestAndroidTUNOptionsPackagePolicy(t *testing.T) {
	doc, err := parseProfileYAML([]byte("tun:\n  include-package: [example.app]\n"))
	if err != nil {
		t.Fatal(err)
	}
	options, err := readAndroidTUNOptions(doc)
	if err != nil || !options.OnlyPackages || len(options.Packages) != 1 || options.Packages[0] != "example.app" {
		t.Fatalf("invalid options %+v, %v", options, err)
	}
	doc, err = parseProfileYAML([]byte("tun:\n  include-package: [example.app]\n  exclude-package: [other.app]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readAndroidTUNOptions(doc); err == nil {
		t.Fatal("accepted allow and deny policies together")
	}
}

func TestAndroidPackageProfileSwitchAndClear(t *testing.T) {
	doc, err := parseProfileYAML([]byte("tun: {mtu: 1500, exclude-package: [old.app]}"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := androidPackageProfile(doc, "include-package", []string{"new.app"})
	if err != nil {
		t.Fatal(err)
	}
	doc, err = parseProfileYAML(data)
	if err != nil {
		t.Fatal(err)
	}
	opts, err := readAndroidTUNOptions(doc)
	if err != nil || opts.MTU != 1500 || !opts.OnlyPackages || len(opts.Packages) != 1 || opts.Packages[0] != "new.app" {
		t.Fatalf("unexpected policy %+v: %v", opts, err)
	}
	if _, err := androidPackageProfile(doc, "include-package", nil); err == nil {
		t.Fatal("empty allow list must not enable all apps")
	}
	data, err = androidPackageProfile(doc, "", nil)
	if err != nil || strings.Contains(string(data), "-package") {
		t.Fatalf("failed to clear policy: %v", err)
	}
}

package main

import (
	"errors"
	"strconv"

	"gopkg.in/yaml.v3"
)

var androidServiceOwnedTUNFields = map[string]struct{}{
	"device": {}, "file-descriptor": {}, "inet4-address": {}, "inet6-address": {},
	"auto-route": {}, "auto-redirect": {}, "auto-detect-interface": {}, "strict-route": {},
	"iproute2-table-index": {}, "iproute2-rule-index": {},
	"auto-redirect-input-mark": {}, "auto-redirect-output-mark": {},
	"route-address": {}, "route-exclude-address": {},
	"route-address-set": {}, "route-exclude-address-set": {},
	"inet4-route-address": {}, "inet6-route-address": {},
	"inet4-route-exclude-address": {}, "inet6-route-exclude-address": {},
	"include-interface": {}, "exclude-interface": {},
	"include-uid": {}, "include-uid-range": {}, "exclude-uid": {}, "exclude-uid-range": {},
	"include-package": {}, "exclude-package": {}, "include-android-user": {},
}

type androidTUNOptions struct {
	IPv6 bool
	MTU  int
}

func readAndroidTUNOptions(document *yaml.Node) (androidTUNOptions, error) {
	settings := struct {
		IPv6 bool
		TUN struct{ MTU int }
	}{IPv6: true}
	if err := document.Decode(&settings); err != nil {
		return androidTUNOptions{}, errors.New("无法读取 Android VPN 的 IPv6 或 MTU 设置")
	}
	if settings.TUN.MTU == 0 {
		settings.TUN.MTU = 1500
	}
	minimum := 576
	if settings.IPv6 {
		minimum = 1280
	}
	if settings.TUN.MTU < minimum || settings.TUN.MTU > 9000 {
		return androidTUNOptions{}, errors.New("Android VPN 的 MTU 超出所选地址族的范围")
	}
	return androidTUNOptions{IPv6: settings.IPv6, MTU: settings.TUN.MTU}, nil
}

// Android's VpnService owns the interface, routes and per-app policy.
// The descriptor is supplied by the service after it establishes the interface.
func androidVPNProfile(document *yaml.Node, descriptor int, options androidTUNOptions) ([]byte, error) {
	if descriptor <= 0 {
		return nil, errors.New("Android VPN 文件描述符无效")
	}
	root := document.Content[0]
	tun := yamlField(root, "tun")
	if tun == nil {
		tun = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendYAMLField(root, "tun", tun)
	}
	if tun.Kind != yaml.MappingNode {
		return nil, errors.New("Android VPN 需要映射形式的 tun 设置")
	}
	fields := tun.Content
	kept := make([]*yaml.Node, 0, len(fields)+10)
	for i := 0; i < len(fields); i += 2 {
		key := fields[i]
		// A merge could reintroduce routing keys from a platform-specific anchor.
		if key.Tag == "!!merge" {
			return nil, errors.New("Android VPN 的 tun 设置需要展开 YAML 合并键")
		}
		if _, owned := androidServiceOwnedTUNFields[key.Value]; owned || key.Value == "enable" || key.Value == "mtu" {
			continue
		}
		kept = append(kept, key, fields[i+1])
	}
	tun.Content = kept
	for _, field := range []struct{ name, tag, value string }{
		{"enable", "!!bool", "true"},
		{"file-descriptor", "!!int", strconv.Itoa(descriptor)},
		{"mtu", "!!int", strconv.Itoa(options.MTU)},
		{"auto-route", "!!bool", "false"},
		{"auto-redirect", "!!bool", "false"},
		{"auto-detect-interface", "!!bool", "false"},
	} {
		appendYAMLField(tun, field.name, &yaml.Node{Kind: yaml.ScalarNode, Tag: field.tag, Value: field.value})
	}
	address := func(cidr string) *yaml.Node {
		return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: cidr},
		}}
	}
	appendYAMLField(tun, "inet4-address", address("172.30.0.1/30"))
	if options.IPv6 {
		appendYAMLField(tun, "inet6-address", address("fdfe:dcba:9876::1/126"))
	} else {
		appendYAMLField(tun, "inet6-address", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"})
	}
	data, err := yaml.Marshal(document)
	if len(data) > maxProfileBytes {
		return nil, errors.New("生成配置超过 8 MiB")
	}
	return data, err
}

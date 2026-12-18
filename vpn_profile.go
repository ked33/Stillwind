package main

import (
	"errors"
	"regexp"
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
	ProxyHost    string
	ProxyPort    int
	IPv6         bool
	MTU          int
	OnlyPackages bool
	Packages     []string
}

var androidPackageName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z][A-Za-z0-9_]*)+$`)

func readAndroidTUNOptions(document *yaml.Node) (androidTUNOptions, error) {
	if tun := yamlField(document.Content[0], "tun"); tun != nil {
		if tun.Kind != yaml.MappingNode {
			return androidTUNOptions{}, errors.New("Android VPN 需要映射形式的 tun 设置")
		}
		for i := 0; i < len(tun.Content); i += 2 {
			if tun.Content[i].Tag == "!!merge" {
				return androidTUNOptions{}, errors.New("Android VPN 的 tun 设置需要展开 YAML 合并键")
			}
		}
	}
	settings := struct {
		IPv6 bool
		TUN  struct {
			MTU     int
			Include []string `yaml:"include-package"`
			Exclude []string `yaml:"exclude-package"`
		}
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
	only := len(settings.TUN.Include) > 0
	if only && len(settings.TUN.Exclude) > 0 {
		return androidTUNOptions{}, errors.New("Android VPN 的应用允许名单和排除名单不能同时使用")
	}
	packages := settings.TUN.Exclude
	if only {
		packages = settings.TUN.Include
	}
	if len(packages) > 128 {
		return androidTUNOptions{}, errors.New("Android VPN 应用名单最多支持 128 项")
	}
	for _, name := range packages {
		if len(name) > 255 || !androidPackageName.MatchString(name) || (only && name == "io.github.ked33.stillwind") {
			return androidTUNOptions{}, errors.New("Android VPN 应用名单含有无效包名或包含 Stillwind")
		}
	}
	return androidTUNOptions{IPv6: settings.IPv6, MTU: settings.TUN.MTU, OnlyPackages: only, Packages: packages}, nil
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

func androidPackageProfile(document *yaml.Node, mode string, packages []string) ([]byte, error) {
	if mode != "" && mode != "include-package" && mode != "exclude-package" {
		return nil, errors.New("未知应用名单类型")
	}
	if mode != "" && len(packages) == 0 {
		return nil, errors.New("请至少填写一个应用包名")
	}
	root := document.Content[0]
	tun := yamlField(root, "tun")
	if tun == nil {
		tun = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendYAMLField(root, "tun", tun)
	}
	if tun.Kind != yaml.MappingNode {
		return nil, errors.New("tun 必须是 YAML 映射")
	}
	fields := tun.Content
	tun.Content = nil
	for i := 0; i < len(fields); i += 2 {
		if fields[i].Value != "include-package" && fields[i].Value != "exclude-package" {
			tun.Content = append(tun.Content, fields[i], fields[i+1])
		}
	}
	if mode != "" {
		var list yaml.Node
		if err := list.Encode(packages); err != nil {
			return nil, err
		}
		appendYAMLField(tun, mode, &list)
	}
	if _, err := readAndroidTUNOptions(document); err != nil {
		return nil, err
	}
	return yaml.Marshal(document)
}

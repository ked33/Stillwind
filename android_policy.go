package main

import (
	"encoding/json"
	"errors"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
)

type androidRuntimePolicy struct {
	IPv6         *bool `json:"ipv6"`
	DNSHijacking *bool `json:"dnsHijacking"`
	SystemProxy  bool  `json:"systemProxy"`
}

func applyAndroidRuntimePolicy(document *yaml.Node) error {
	dir, err := stillwindDataDir()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(dir, "android-vpn-settings.json"))
	if errors.Is(err, os.ErrNotExist) {
		data = []byte(`{}`)
	} else if err != nil {
		return err
	}
	if len(data) > 65536 {
		return errors.New("Android VPN 设置过大")
	}
	var policy androidRuntimePolicy
	if json.Unmarshal(data, &policy) != nil {
		return errors.New("Android VPN 设置无效")
	}
	root := document.Content[0]
	if policy.IPv6 != nil {
		value := &yaml.Node{}
		_ = value.Encode(*policy.IPv6)
		if current := yamlField(root, "ipv6"); current != nil {
			*current = *value
		} else {
			appendYAMLField(root, "ipv6", value)
		}
	}
	if policy.DNSHijacking == nil || *policy.DNSHijacking {
		dns := yamlField(root, "dns")
		if dns == nil {
			dns = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			appendYAMLField(root, "dns", dns)
		}
		if dns.Kind != yaml.MappingNode {
			return errors.New("Android DNS 设置需要对象")
		}
		if enabled := yamlField(dns, "enable"); enabled != nil {
			enabled.Value = "true"
			enabled.Tag = "!!bool"
		} else {
			appendYAMLField(dns, "enable", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
		}
		if yamlField(dns, "nameserver") == nil {
			value := &yaml.Node{}
			_ = value.Encode([]string{"https://1.1.1.1/dns-query", "https://dns.google/dns-query"})
			appendYAMLField(dns, "nameserver", value)
		}
		tun := yamlField(root, "tun")
		if tun == nil {
			tun = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			appendYAMLField(root, "tun", tun)
		}
		if tun.Kind != yaml.MappingNode {
			return errors.New("Android TUN 设置需要对象")
		}
		value := &yaml.Node{}
		_ = value.Encode([]string{"any:53"})
		if current := yamlField(tun, "dns-hijack"); current != nil {
			*current = *value
		} else {
			appendYAMLField(tun, "dns-hijack", value)
		}
	}
	return nil
}

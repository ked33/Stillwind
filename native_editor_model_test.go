package main

import (
	"gopkg.in/yaml.v3"
	"testing"
)

func TestNativeEditorPreservesUnrelatedAndValidatesBeforePatch(t *testing.T) {
	var root yaml.Node
	yaml.Unmarshal([]byte("mode: rule\ncustom: keep\ndns:\n  nameserver: [1.1.1.1]\n"), &root)
	doc := root.Content[0]
	if err := nativeEditorApply(doc, "general", map[string]nativeEditorValue{"mode": {true, "global"}, "port": {true, "65536"}}); err == nil {
		t.Fatal("invalid port accepted")
	}
	if yamlField(doc, "mode").Value != "rule" {
		t.Fatal("partially applied invalid patch")
	}
	if err := nativeEditorApply(doc, "dns", map[string]nativeEditorValue{"dns.enable": {true, "true"}, "dns.nameserver": {true, "1.1.1.1\nhttps://dns.example/dns-query"}}); err != nil {
		t.Fatal(err)
	}
	if yamlField(doc, "custom").Value != "keep" || len(nativeEditorNode(doc, "dns.nameserver").Content) != 2 {
		t.Fatal("unrelated data lost")
	}
}

func TestNativeEditorProviderNodesStayInUseNamespace(t *testing.T) {
	var root yaml.Node
	yaml.Unmarshal([]byte("proxies: [{name: local, type: direct}]\nproxy-providers: {provider: {type: http}}\nproxy-groups: []\n"), &root)
	doc := root.Content[0]
	if err := nativeEditorGroup(doc, "test", "select", "payload-only", "provider", "", "", "", false); err == nil {
		t.Fatal("provider payload accepted as explicit proxy")
	}
	if err := nativeEditorGroup(doc, "test", "select", "local", "provider", "", "", "", false); err != nil {
		t.Fatal(err)
	}
	group := yamlField(doc, "proxy-groups").Content[0]
	if yamlField(group, "use").Content[0].Value != "provider" || yamlField(group, "proxies").Content[0].Value != "local" {
		t.Fatal("lost member namespace")
	}
}

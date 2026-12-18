package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAddRuleProviderPreservesRuleOrder(t *testing.T) {
	set, err := newRuleSet("extra", "https://example.com/rules.mrs", "domain", "mrs")
	if err != nil {
		t.Fatal(err)
	}
	source := []byte("rules:\n- DOMAIN,example.com,DIRECT\n- MATCH,REJECT\nproxy-providers:\n  existing:\n    type: file\n")
	generated, err := addRuleProvider(source, set, "DIRECT")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Rules []string
		Rulesets map[string]map[string]any `yaml:"rule-providers"`
		Proxies map[string]map[string]any `yaml:"proxy-providers"`
	}
	if err := yaml.Unmarshal(generated, &config); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(config.Rules, "|"); got != "DOMAIN,example.com,DIRECT|RULE-SET,extra,DIRECT|MATCH,REJECT" {
		t.Fatalf("unexpected rule order %q", got)
	}
	if config.Rulesets["extra"]["format"] != "mrs" || config.Proxies["existing"]["type"] != "file" {
		t.Fatalf("unexpected providers %#v %#v", config.Rulesets, config.Proxies)
	}
	if _, err := addRuleProvider(generated, set, "DIRECT"); err == nil {
		t.Fatal("accepted a duplicate provider")
	}
}

func TestLocalRulesEmbedCachedPayload(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "local.yaml")
	if err := os.WriteFile(path, []byte("payload:\n- example.com\n"), 0600); err != nil {
		t.Fatal(err)
	}
	set, err := newRuleSet("local", path, "domain", "yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := set.download(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	generated, err := addRuleProvider([]byte("mode: rule"), set, "REJECT")
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"type: inline", "example.com", "RULE-SET,local,REJECT"} {
		if !strings.Contains(string(generated), fragment) {
			t.Errorf("missing %q in %s", fragment, generated)
		}
	}
}

func TestUpdatedRulesMatchGeneratedProvider(t *testing.T) {
	set, err := newRuleSet("extra", "https://example.com/rules.mrs", "domain", "mrs")
	if err != nil {
		t.Fatal(err)
	}
	data, err := addRuleProvider([]byte("rules: [MATCH]\n"), set, "DIRECT")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "profile.yaml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	other := set
	other.Source += "?other"
	if !usesUpdatedRules(path, []ruleSet{set}) || usesUpdatedRules(path, []ruleSet{other}) {
		t.Fatal("expected only the matching cache to trigger restart")
	}
}

func TestRuleCatalogSearchAndImport(t *testing.T) {
	const fixture = `{
		"geoip":"https://example.com/ip/",
		"geosite":"https://example.com/site/",
		"list":[{"name":"cn","type":"geoip","count":10},{"name":"cn","type":"geosite","count":3}]
	}`
	catalog, err := decodeRuleCatalog(strings.NewReader(fixture))
	if err != nil {
		t.Fatal(err)
	}
	if output := catalog.search("GEOSITE"); !strings.Contains(output, "geosite:cn") || strings.Contains(output, "geoip:cn") {
		t.Fatalf("unexpected search result: %q", output)
	}
	set, err := catalog.ruleSet("geoip:cn", "mrs")
	if err != nil {
		t.Fatal(err)
	}
	if set.Behavior != "ipcidr" || set.Source != "https://example.com/ip/cn.mrs" {
		t.Fatalf("unexpected imported rule set: %+v", set)
	}
	invalid := strings.Replace(fixture, "https://example.com/ip/", "file:///tmp/", 1)
	if _, err := decodeRuleCatalog(strings.NewReader(invalid)); err == nil {
		t.Fatal("invalid download base accepted")
	}
}

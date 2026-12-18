package main

import "testing"

func TestRoutingEdits(t *testing.T) {
	doc, err := parseProfileYAML([]byte("rules: [\"MATCH,DIRECT\"]\ndns: {enable: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	line, err := buildRule("IP-CIDR", "2001:db8::1", "REJECT")
	if err != nil || line != "IP-CIDR6,2001:db8::1/128,REJECT" {
		t.Fatal(line, err)
	}
	if err := editRule(root, "", "insert", line); err != nil {
		t.Fatal(err)
	}
	if got := yamlField(root, "rules").Content; len(got) != 2 || got[0].Value != line || got[1].Value != "MATCH,DIRECT" {
		t.Fatal(got)
	}
	if _, err := buildRule("DOMAIN", "x,REJECT", "DIRECT"); err == nil {
		t.Fatal("unexpected delimiter")
	}
	patch, err := parseProfileYAML([]byte("dns: {ipv6: false}"))
	if err != nil {
		t.Fatal(err)
	}
	if err := mergeSettings(root, patch.Content[0], 0); err != nil || len(yamlField(root, "dns").Content) != 4 {
		t.Fatal("missing DNS setting", err)
	}
	if err := upsertGroup(root, "pick", "select", "DIRECT,REJECT", "", ""); err != nil {
		t.Fatal(err)
	}
	if err := upsertGroup(root, "pick", "select", "pick", "", ""); err == nil {
		t.Fatal("accepted self reference")
	}
}

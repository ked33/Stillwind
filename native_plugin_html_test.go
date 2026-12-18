package main

import (
	"strings"
	"testing"
)

func TestNativePluginHTMLRemovesExecutableMarkup(t *testing.T) {
	output, err := sanitizeNativePluginHTML(`<div onclick="danger()"><script>alert(1)</script><img src="jav&#x61;script:alert(2)" onerror="danger()"><a href="https://example.org">ok</a><input v-model="secret" /></div>`, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"script", "onclick", "onerror", "javascript", "v-model"} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("retained executable markup: %s", output)
		}
	}
	if !strings.Contains(output, "https://example.org") || !strings.Contains(output, ">ok<") {
		t.Fatal(output)
	}
}

func TestNativePluginHTMLAllowListsPreserveText(t *testing.T) {
	output, err := sanitizeNativePluginHTML(`<div><b class="label">safe</b><i>text</i></div>`, `{"ALLOWED_TAGS":["b"],"ALLOWED_ATTR":[]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output, "<b") || !strings.Contains(output, "safe") || strings.Contains(output, "<div") || strings.Contains(output, "<i>") {
		t.Fatal(output)
	}
}

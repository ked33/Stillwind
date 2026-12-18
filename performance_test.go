package main

import (
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func BenchmarkMihomoProfileSemanticRoundtrip(b *testing.B) {
	var source strings.Builder
	source.WriteString("mode: rule\nproxies:\n")
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&source, "  - {name: node-%d, type: trojan, server: example.com, port: 443, password: fixture}\n", i)
	}
	data := []byte(source.String())
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		doc, err := parseProfileYAML(data)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := yaml.Marshal(doc); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLegacyGUIConfigurationGeneration(b *testing.B) {
	var raw strings.Builder
	raw.WriteString("name: fixture\ngeneralConfig: {mode: rule}\nrulesConfig:\n")
	for i := 0; i < 1000; i++ {
		fmt.Fprintf(&raw, "  - {enable: true, type: DOMAIN-SUFFIX, payload: domain%d.example, proxy: DIRECT}\n", i)
	}
	var profile map[string]any
	if err := yaml.Unmarshal([]byte(raw.String()), &profile); err != nil {
		b.Fatal(err)
	}
	directory := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := generateLegacyGUIProfile(directory, profile, nil); err != nil {
			b.Fatal(err)
		}
	}
}

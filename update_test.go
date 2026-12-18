package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func TestSelectCoreAssetAvoidsGoVariants(t *testing.T) {
	r := releaseInfo{Assets: []releaseAsset{{Name: "mihomo-windows-amd64-v2-go120-v1.2.3.zip"}, {Name: "mihomo-windows-amd64-v2-v1.2.3.zip"}}}
	a, err := selectCoreAsset(r, "v2")
	if err != nil || a.Name != r.Assets[1].Name {
		t.Fatalf("wrong CPU asset: %+v, %v", a, err)
	}
	if _, err := selectCoreAsset(r, "v9"); err == nil {
		t.Fatal("accepted unknown CPU")
	}
}

func TestReleaseURLAndDigest(t *testing.T) {
	for _, address := range []string{"http://github.com/a/b/releases/download/v1/a.zip", "https://github.com.evil/a/releases/download/v1/a.zip", "https://user@github.com/a/b/releases/download/v1/a.zip"} {
		if validAssetURL(address) {
			t.Fatalf("accepted %s", address)
		}
	}
	if _, err := assetHash(releaseAsset{Digest: "sha256:00"}); err == nil {
		t.Fatal("accepted truncated digest")
	}
}

func TestVersionOrder(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{{"v1.10.0", "1.9.9", true}, {"1.2.3", "1.2.3", false}, {"1.2.3-alpha", "1.2.2", false}, {"2.0.0", "1.99.99", true}} {
		if newerVersion(tc.a, tc.b) != tc.want {
			t.Fatalf("%s > %s", tc.a, tc.b)
		}
	}
}

func TestCoreLaunchSettingsRejectReservedFlagsAndNull(t *testing.T) {
	for _, text := range []string{`null`, `{"Args":["-f=other.yaml"]}`, `{"Args":["--d","elsewhere"]}`, `{"CPU":"v9"}`, `{"Env":{"bad=name":"x"}}`} {
		if _, err := parseCoreLaunchSettings(text); err == nil {
			t.Fatalf("accepted %s", text)
		}
	}
}

func TestImportDeepLinks(t *testing.T) {
	if _, err := parseImportDeepLink("clash://install-config?url=https%3A%2F%2Fexample.com%2Fa.yaml"); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"stillwind://unknown?url=https://example.com", "clash://install-config?url=file:///C:/a.yaml", "clash://install-config?url=https://user:pass@example.com"} {
		if _, err := parseImportDeepLink(text); err == nil {
			t.Fatalf("accepted %s", text)
		}
	}
}

func TestExecutableExtractionRejectsDuplicate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "core.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for _, name := range []string{"mihomo-a.exe", "mihomo-b.exe"} {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		entry.Write([]byte("MZ"))
	}
	writer.Close()
	file.Close()
	if err := extractUpdateFile(path, "mihomo.exe", filepath.Join(dir, "out.exe"), true); err == nil {
		t.Fatal("accepted duplicate executables")
	}
}

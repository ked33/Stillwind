package main

import "testing"

func TestAndroidSelectorRetainsMissingAndSelectedSystemApps(t *testing.T) {
	apps := []nativeAndroidApp{{PackageName: "app.normal", Label: "Normal"}, {PackageName: "app.system", Label: "System", System: true}}
	selected := map[string]bool{"app.system": true, "app.removed": true}
	rows := nativeAndroidAppRows(apps, selected, "", "selected", false, false)
	if len(rows) != 3 || !selected[rows[0].PackageName] || !selected[rows[1].PackageName] {
		t.Fatalf("missing selected applications: %#v", rows)
	}
	filtered := nativeAndroidAppRows(apps, selected, "normal", "", true, true)
	if len(filtered) != 0 {
		t.Fatal("selected-only filter ignored")
	}
	names, err := nativeAndroidPackages("app.a, app.b\napp.a")
	if err != nil || len(names) != 2 {
		t.Fatal(names, err)
	}
	if _, err := nativeAndroidPackages("app.a; bad/path"); err == nil {
		t.Fatal("invalid package accepted")
	}
}

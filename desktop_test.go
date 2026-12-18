package main

import "testing"

func TestDesktopSettingsRejectAmbiguousHotKeys(t *testing.T) {
	for _, text := range []string{
		`{"HotKeys":{"start":"s"}}`,
		`{"HotKeys":{"start":"ctrl+ctrl+s"}}`,
		`{"HotKeys":{"start":"ctrl+alt+s","stop":"alt+ctrl+s"}}`,
		`{"HotKeys":{"unknown":"ctrl+alt+s"}}`,
		`{"StartupDelay":301}`,
		`{"Frame":{"Width":100,"Height":800}}`,
		`{"StartHidden":true} {}`,
		`{"Unknown":true}`,
		`null`,
	} {
		if _, err := parseDesktopSettings(text); err == nil {
			t.Errorf("accepted invalid desktop settings %s", text)
		}
	}
}

func TestDesktopSettingsNormalizeHotKeys(t *testing.T) {
	settings, err := parseDesktopSettings(`{"StartupDelay":5,"Frame":{"Width":900,"Height":700},"HotKeys":{"window":" ALT + CTRL + S ","start":"","stop":"ctrl+f12"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if settings.HotKeys["window"] != "ctrl+alt+s" || settings.HotKeys["stop"] != "ctrl+f12" || len(settings.HotKeys) != 2 {
		t.Fatalf("unexpected normalized bindings: %#v", settings.HotKeys)
	}
	if settings.StartupDelay != 5 || settings.Frame.Width != 900 {
		t.Fatalf("lost settings: %#v", settings)
	}
}

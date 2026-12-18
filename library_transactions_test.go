package main

import "testing"

func TestProfileMergeKeepsConcurrentRenameAndSelection(t *testing.T) {
	before := profileLibrary{Profiles: []savedProfile{{ID: "a", Name: "old", Source: "https://example.invalid/a", Path: "old.yaml"}, {ID: "b", Name: "other", Path: "b.yaml"}}}
	after, _ := cloneProfileLibrary(before)
	after.Profiles[0].Path = "new.yaml"
	latest, _ := cloneProfileLibrary(before)
	latest.Profiles[0].Name = "renamed"
	latest.Selected = 1
	merged, err := mergeProfileLibrary(before, after, latest)
	if err != nil || merged.Profiles[0].Name != "renamed" || merged.Profiles[0].Path != "new.yaml" || merged.Selected != 1 {
		t.Fatalf("merged=%#v err=%v", merged, err)
	}
}

func TestProfileMergeRejectsStaleSubscriptionDownload(t *testing.T) {
	before := profileLibrary{Profiles: []savedProfile{{ID: "a", Source: "https://example.invalid/old", Path: "old.yaml"}}}
	after, _ := cloneProfileLibrary(before)
	after.Profiles[0].Path = "downloaded.yaml"
	latest, _ := cloneProfileLibrary(before)
	latest.Profiles[0].Source = "https://example.invalid/new"
	if _, err := mergeProfileLibrary(before, after, latest); err == nil {
		t.Fatal("accepted stale download")
	}
	latest.Profiles = nil
	if _, err := mergeProfileLibrary(before, after, latest); err == nil {
		t.Fatal("restored deleted profile")
	}
}

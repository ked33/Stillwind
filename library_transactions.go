package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
)

func cloneProfileLibrary(library profileLibrary) (profileLibrary, error) {
	data, err := json.Marshal(library)
	if err != nil {
		return profileLibrary{}, err
	}
	var cloned profileLibrary
	err = json.Unmarshal(data, &cloned)
	return cloned, err
}

// Plugin execution and downloads happen outside the library mutex. Only the
// three-way merge and atomic manifest write hold the short transaction lock.
func mutateProfileLibrary(ctx context.Context, change func(context.Context, *profileLibrary) error) (profileLibrary, error) {
	libraryMu.Lock()
	before, err := readLibrary()
	libraryMu.Unlock()
	if err != nil {
		return before, err
	}
	after, err := cloneProfileLibrary(before)
	if err != nil {
		return before, err
	}
	if err = change(ctx, &after); err != nil {
		return before, err
	}
	if err = ctx.Err(); err != nil {
		return before, err
	}
	assignProfileIDs(&after)
	libraryMu.Lock()
	defer libraryMu.Unlock()
	latest, err := readLibrary()
	if err != nil {
		return before, err
	}
	merged, err := mergeProfileLibrary(before, after, latest)
	if err != nil {
		return latest, err
	}
	if err = merged.save(); err != nil {
		return latest, err
	}
	return merged, nil
}

func selectedProfileID(library profileLibrary) string {
	if library.Selected < 0 || library.Selected >= len(library.Profiles) {
		return ""
	}
	return library.Profiles[library.Selected].ID
}

func mergeProfileLibrary(before, after, latest profileLibrary) (profileLibrary, error) {
	baseline := make(map[string]savedProfile)
	desired := make(map[string]savedProfile)
	for _, entry := range before.Profiles {
		baseline[entry.ID] = entry
	}
	for _, entry := range after.Profiles {
		desired[entry.ID] = entry
	}
	merged := profileLibrary{}
	for _, current := range latest.Profiles {
		original, existed := baseline[current.ID]
		replacement, present := desired[current.ID]
		if existed && !present {
			continue
		}
		if existed && present && !reflect.DeepEqual(original, replacement) {
			if (!reflect.DeepEqual(original.Path, replacement.Path) || !reflect.DeepEqual(original.Stats, replacement.Stats)) &&
				(current.Source != original.Source || current.Script != original.Script || current.SubscribeScript != original.SubscribeScript || !reflect.DeepEqual(current.Options, original.Options)) {
				return latest, errors.New("订阅来源或处理设置已变更，请重试当前操作")
			}
			oldValue, newValue, now := reflect.ValueOf(original), reflect.ValueOf(replacement), reflect.ValueOf(&current).Elem()
			for field := 0; field < oldValue.NumField(); field++ {
				oldField, newField, currentField := oldValue.Field(field).Interface(), newValue.Field(field).Interface(), now.Field(field).Interface()
				if reflect.DeepEqual(oldField, newField) {
					continue
				}
				if !reflect.DeepEqual(currentField, oldField) && !reflect.DeepEqual(currentField, newField) {
					return latest, errors.New("配置已被另一个操作修改，请重试")
				}
				now.Field(field).Set(newValue.Field(field))
			}
		}
		merged.Profiles = append(merged.Profiles, current)
	}
	positions := make(map[string]int)
	for index, entry := range merged.Profiles {
		positions[entry.ID] = index
	}
	for _, entry := range after.Profiles {
		if original, had := baseline[entry.ID]; had {
			if _, present := positions[entry.ID]; !present && !reflect.DeepEqual(original, entry) {
				return latest, errors.New("配置已被删除，请重新选择")
			}
			continue
		}
		if _, present := positions[entry.ID]; !present {
			positions[entry.ID] = len(merged.Profiles)
			merged.Profiles = append(merged.Profiles, entry)
		}
	}
	oldOrder, newOrder := []string{}, []string{}
	for _, entry := range before.Profiles {
		if _, ok := desired[entry.ID]; ok {
			oldOrder = append(oldOrder, entry.ID)
		}
	}
	for _, entry := range after.Profiles {
		if _, ok := baseline[entry.ID]; ok {
			newOrder = append(newOrder, entry.ID)
		}
	}
	if !reflect.DeepEqual(oldOrder, newOrder) {
		ordered := make([]savedProfile, 0, len(merged.Profiles))
		used := make(map[string]bool)
		for _, entry := range after.Profiles {
			if index, ok := positions[entry.ID]; ok {
				ordered = append(ordered, merged.Profiles[index])
				used[entry.ID] = true
			}
		}
		for _, entry := range merged.Profiles {
			if !used[entry.ID] {
				ordered = append(ordered, entry)
			}
		}
		merged.Profiles = ordered
	}
	selected := selectedProfileID(latest)
	if selectedProfileID(after) != selectedProfileID(before) {
		selected = selectedProfileID(after)
	}
	for index, entry := range merged.Profiles {
		if entry.ID == selected {
			merged.Selected = index
			break
		}
	}
	return merged, nil
}

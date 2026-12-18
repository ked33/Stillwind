package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

func runSelectedPlugins(ctx context.Context, files []string) (string, error) {
	selection, err := resourceSelection(files)
	if err != nil {
		return "", err
	}
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	found := make(map[string]bool)
	for _, plugin := range store.plugins {
		if selection[plugin.File] {
			found[plugin.File] = true
		}
		if selection[plugin.CatalogID] {
			found[plugin.CatalogID] = true
		}
	}
	for name := range selection {
		if !found[name] {
			return "", errors.New("计划任务引用的插件已卸载")
		}
	}
	var output []string
	for _, plugin := range store.plugins {
		if !selection[plugin.File] && !selection[plugin.CatalogID] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		result, err := store.trigger(ctx, plugin, "onTask")
		if err != nil {
			return "", err
		}
		output = append(output, result)
	}
	return strings.Join(output, "\n"), nil
}

func resourceSelection(values []string) (map[string]bool, error) {
	if len(values) == 0 || len(values) > 100 {
		return nil, errors.New("资源任务需要 1–100 个指定资源")
	}
	selection := make(map[string]bool)
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			return nil, errors.New("指定资源不能为空")
		}
		selection[value] = true
	}
	return selection, nil
}

func refreshSelectedSubscriptions(ctx context.Context, values []string) (string, error) {
	selection, err := resourceSelection(values)
	if err != nil {
		return "", err
	}
	updated, failed, skipped := 0, 0, 0
	_, err = mutateProfileLibrary(ctx, func(ctx context.Context, library *profileLibrary) error {
		found := make(map[string]bool)
		for _, profile := range library.Profiles {
			if selection[profile.ID] {
				found[profile.ID] = true
			}
			if selection[profile.Source] {
				found[profile.Source] = true
			}
		}
		for key := range selection {
			if !found[key] {
				return errors.New("计划任务引用的订阅已删除或来源已变更")
			}
		}
		for index := range library.Profiles {
			profile := &library.Profiles[index]
			if !selection[profile.ID] && !selection[profile.Source] {
				continue
			}
			if !isSubscriptionSource(profile.Source) || profile.SubscriptionPaused {
				skipped++
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			hookCtx := withPluginHookMetadata(ctx, map[string]any{"id": profile.ID, "name": profile.Name, "url": profile.Source, "path": profile.Path})
			var stats subscriptionStats
			path, err := fetchProfile(hookCtx, profile.Source, profile.Script, profile.SubscribeScript, profile.Options, &stats)
			if err != nil {
				failed++
				continue
			}
			profile.Path, profile.Stats = path, stats
			updated++
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	message := fmt.Sprintf("指定订阅更新成功 %d 个，失败 %d 个，跳过 %d 个", updated, failed, skipped)
	if failed > 0 {
		return message, errors.New(message)
	}
	return message, nil
}

func refreshSelectedRuleSets(ctx context.Context, values []string, after func([]ruleSet)) (string, error) {
	selection, err := resourceSelection(values)
	if err != nil {
		return "", err
	}
	sets, err := readRuleSets()
	if err != nil {
		return "", err
	}
	found := make(map[string]bool)
	for _, set := range sets {
		if selection[set.Name] {
			found[set.Name] = true
		}
	}
	for name := range selection {
		if !found[name] {
			return "", errors.New("计划任务引用的规则集已删除")
		}
	}
	updated, failed, skipped := 0, 0, 0
	changed := []ruleSet{}
	for _, set := range sets {
		if !selection[set.Name] {
			continue
		}
		if set.Disabled {
			skipped++
			continue
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := set.download(ctx); err != nil {
			failed++
			continue
		}
		updated++
		changed = append(changed, set)
	}
	if len(changed) > 0 && after != nil {
		after(changed)
	}
	message := fmt.Sprintf("指定规则集更新成功 %d 个，失败 %d 个，跳过 %d 个", updated, failed, skipped)
	if failed > 0 {
		return message, errors.New(message)
	}
	return message, nil
}

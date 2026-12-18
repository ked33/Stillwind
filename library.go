package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var libraryMu sync.Mutex

type savedProfile struct {
	ID                 string
	Name               string
	Path               string
	Source             string
	Script             string
	SubscribeScript    string
	SubscriptionPaused bool
	Options            subscriptionOptions
	Stats              subscriptionStats
}

type profileLibrary struct {
	Profiles []savedProfile
	Selected int
}

func libraryPath() (string, error) {
	base, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "profile-library.json"), nil
}

func readLibrary() (profileLibrary, error) {
	var library profileLibrary
	path, err := libraryPath()
	if err != nil {
		return library, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return library, nil
	}
	if err != nil {
		return library, err
	}
	defer file.Close()
	err = json.NewDecoder(io.LimitReader(file, 8<<20)).Decode(&library)
	if err == nil && (library.Selected < 0 || (len(library.Profiles) > 0 && library.Selected >= len(library.Profiles))) {
		err = errors.New("配置库的当前配置索引无效")
	}
	if err == nil {
		assignProfileIDs(&library)
	}
	return library, err
}

func assignProfileIDs(library *profileLibrary) {
	seen := make(map[string]bool)
	for index := range library.Profiles {
		profile := &library.Profiles[index]
		if profile.ID == "" || seen[profile.ID] {
			digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", profile.Source, profile.Path, index)))
			profile.ID = fmt.Sprintf("profile-%x", digest[:12])
		}
		seen[profile.ID] = true
	}
}

func (library profileLibrary) save() error {
	assignProfileIDs(&library)
	path, err := libraryPath()
	if err != nil {
		return err
	}
	return writeJSON(path, library)
}

func writeJSON(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".stillwind-settings-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(value)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return err
	}
	return replaceAtomicFile(file.Name(), path)
}

func (library profileLibrary) current() string {
	if len(library.Profiles) == 0 {
		return ""
	}
	return library.Profiles[library.Selected].Path
}

func (library profileLibrary) summary() string {
	var text strings.Builder
	for index, profile := range library.Profiles {
		marker := " "
		if index == library.Selected {
			marker = "•"
		}
		fmt.Fprintf(&text, "%s %d. %s", marker, index+1, profile.Name)
		if isSubscriptionSource(profile.Source) {
			if profile.SubscriptionPaused {
				text.WriteString(" [批量刷新已暂停]")
			} else {
				text.WriteString(" [订阅]")
			}
			stats := profile.Stats
			if stats.Updated > 0 {
				fmt.Fprintf(&text, " · %d 节点 · %s", stats.Nodes, time.Unix(stats.Updated, 0).Format(time.DateTime))
				if stats.Total != 0 || stats.Upload != 0 || stats.Download != 0 {
					fmt.Fprintf(&text, " · ↑%d ↓%d / %d MiB", stats.Upload>>20, stats.Download>>20, stats.Total>>20)
				}
				if stats.Expire > 0 {
					fmt.Fprintf(&text, " · 到期 %s", time.Unix(stats.Expire, 0).Format(time.DateOnly))
				}
			}
		}
		text.WriteByte('\n')
	}
	return strings.TrimSpace(text.String())
}

func (library *profileLibrary) selectNumber(number string) error {
	index, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || index < 1 || index > len(library.Profiles) {
		return errors.New("请输入列表中的配置编号")
	}
	library.Selected = index - 1
	return nil
}

func (library *profileLibrary) add(ctx context.Context, source, script, subscribeScript, name string) error {
	return library.addWithOptions(ctx, source, script, subscribeScript, name, subscriptionOptions{})
}

func (library *profileLibrary) addWithOptions(ctx context.Context, source, script, subscribeScript, name string, options subscriptionOptions) error {
	var stats subscriptionStats
	if !isSubscriptionSource(source) {
		options = subscriptionOptions{}
	}
	path, err := fetchProfile(ctx, source, script, subscribeScript, options, &stats)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(path)
	}
	library.Profiles = append(library.Profiles, savedProfile{
		Name: name, Path: path, Source: source, Options: options, Stats: stats, Script: script, SubscribeScript: subscribeScript,
	})
	library.Selected = len(library.Profiles) - 1
	return nil
}

func (library *profileLibrary) refresh(ctx context.Context) error {
	if len(library.Profiles) == 0 {
		return errors.New("请先选中订阅配置")
	}
	profile := &library.Profiles[library.Selected]
	link, err := url.Parse(strings.TrimSpace(profile.Source))
	if err != nil || (link.Scheme != "http" && link.Scheme != "https") {
		return errors.New("当前配置来自本地文件，无需下载更新")
	}
	path, err := fetchProfile(ctx, profile.Source, profile.Script, profile.SubscribeScript, profile.Options, &profile.Stats)
	if err != nil {
		return err
	}
	profile.Path = path
	return nil
}

func (library *profileLibrary) forgetCurrent() error {
	if len(library.Profiles) == 0 {
		return errors.New("请先选中配置")
	}
	index := library.Selected
	copy(library.Profiles[index:], library.Profiles[index+1:])
	library.Profiles[len(library.Profiles)-1] = savedProfile{}
	library.Profiles = library.Profiles[:len(library.Profiles)-1]
	library.Selected = max(0, min(index, len(library.Profiles)-1))
	return nil
}

func (library *profileLibrary) renameCurrent(name string) error {
	if len(library.Profiles) == 0 {
		return errors.New("请先选中配置")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("请输入新的配置名称")
	}
	library.Profiles[library.Selected].Name = name
	return nil
}

func (library *profileLibrary) moveCurrent(offset int) error {
	if len(library.Profiles) == 0 {
		return errors.New("请先选中配置")
	}
	from := library.Selected
	to := from + offset
	if to < 0 || to >= len(library.Profiles) {
		return errors.New("配置已到列表边界")
	}
	library.Profiles[from], library.Profiles[to] = library.Profiles[to], library.Profiles[from]
	library.Selected = to
	return nil
}

func (library *profileLibrary) addClipboard(ctx context.Context, text, script, name string) error {
	if len(text) > maxProfileBytes {
		return errors.New("配置超过 8 MiB")
	}
	data := []byte(text)
	if err := validateProfileYAML(data); err != nil {
		return err
	}
	store, err := openPluginLibrary()
	if err != nil {
		return err
	}
	data, _, err = store.transformProfile(ctx, data, false)
	if err != nil {
		return err
	}
	script = strings.TrimSpace(script)
	if script != "" {
		generated, err := generateProfile(ctx, script, data)
		if err != nil {
			return err
		}
		data = generated
	}
	base, err := stillwindDataDir()
	if err != nil {
		return err
	}
	path, err := writeProfile(filepath.Join(base, "profiles"), data)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = filepath.Base(path)
	}
	library.Profiles = append(library.Profiles, savedProfile{Name: name, Path: path})
	library.Selected = len(library.Profiles) - 1
	return nil
}

func refreshSubscriptions(ctx context.Context) (string, error) {
	var updated, failed int
	_, err := mutateProfileLibrary(ctx, func(ctx context.Context, library *profileLibrary) error {
		for i := range library.Profiles {
			if ctx.Err() != nil {
				break
			}
			entry := &library.Profiles[i]
			link, err := url.Parse(strings.TrimSpace(entry.Source))
			if entry.SubscriptionPaused || err != nil || (link.Scheme != "http" && link.Scheme != "https") {
				continue
			}
			hookCtx := withPluginHookMetadata(ctx, map[string]any{"id": entry.ID, "name": entry.Name, "url": entry.Source, "path": entry.Path})
			path, err := fetchProfile(hookCtx, entry.Source, entry.Script, entry.SubscribeScript, entry.Options, &entry.Stats)
			if err != nil {
				failed++
				continue
			}
			entry.Path = path
			updated++
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	message := fmt.Sprintf("订阅更新成功 %d 个，失败 %d 个", updated, failed)
	if err := ctx.Err(); err != nil {
		message += " · 已停止剩余下载"
	}
	return message, nil
}

func (library *profileLibrary) duplicateCurrent(name string) error {
	source := library.current()
	if source == "" {
		return errors.New("请先选中配置")
	}
	data, err := readProfileBytes(source)
	if err != nil {
		return err
	}
	if err := validateProfileYAML(data); err != nil {
		return err
	}
	copied, err := writeProfile(filepath.Dir(source), data)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = library.Profiles[library.Selected].Name + " 副本"
	}
	library.Profiles = append(library.Profiles, savedProfile{Name: name, Path: copied})
	library.Selected = len(library.Profiles) - 1
	return nil
}

func (library *profileLibrary) replaceCurrentYAML(expectedPath, text string) error {
	if expectedPath == "" {
		return errors.New("请先选中配置")
	}
	if library.current() != expectedPath {
		return errors.New("配置已改变，请刷新列表后重试")
	}
	if len(text) > maxProfileBytes {
		return errors.New("配置超过 8 MiB")
	}
	data := []byte(text)
	if err := validateProfileYAML(data); err != nil {
		return err
	}
	path, err := writeProfile(filepath.Dir(expectedPath), data)
	if err != nil {
		return err
	}
	profile := &library.Profiles[library.Selected]
	profile.Path = path
	if err := library.save(); err != nil {
		profile.Path = expectedPath
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func isSubscriptionSource(source string) bool {
	link, err := url.Parse(strings.TrimSpace(source))
	return err == nil && (link.Scheme == "http" || link.Scheme == "https") && link.Hostname() != ""
}

func (library *profileLibrary) selectedSubscription() (*savedProfile, error) {
	if library.current() == "" {
		return nil, errors.New("请先选中订阅配置")
	}
	entry := &library.Profiles[library.Selected]
	if !isSubscriptionSource(entry.Source) {
		return nil, errors.New("当前配置没有 HTTP(S) 订阅链接")
	}
	return entry, nil
}

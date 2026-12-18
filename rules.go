package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const ruleSetLimit = 16 << 20

type ruleSet struct {
	Name     string
	Source   string
	Behavior string
	Format   string
	Disabled bool
}

func ruleSetPath() (string, error) {
	path, err := libraryPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "rule-sets.json"), nil
}

func readRuleSets() ([]ruleSet, error) {
	path, err := ruleSetPath()
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var sets []ruleSet
	err = json.NewDecoder(io.LimitReader(file, 2<<20)).Decode(&sets)
	return sets, err
}

func newRuleSet(name, source, behavior, format string) (ruleSet, error) {
	set := ruleSet{
		Name: strings.TrimSpace(name), Source: strings.TrimSpace(source),
		Behavior: strings.ToLower(strings.TrimSpace(behavior)),
		Format: strings.ToLower(strings.TrimSpace(format)),
	}
	if set.Name == "" || strings.ContainsAny(set.Name, ",\r\n") {
		return set, errors.New("规则集需要名称，名称不能包含逗号或换行")
	}
	local := filepath.IsAbs(set.Source)
	link, err := url.Parse(set.Source)
	if !local && (err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Hostname() == "") {
		return set, errors.New("请输入规则集的绝对路径或 HTTP(S) URL")
	}
	switch set.Behavior {
	case "domain", "ipcidr", "classical":
	default:
		return set, errors.New("规则行为必须为 domain、ipcidr 或 classical")
	}
	switch set.Format {
	case "yaml":
	case "mrs":
		if local {
			return set, errors.New("本地规则集目前支持 YAML")
		}
		if set.Behavior == "classical" {
			return set, errors.New("MRS 仅支持 domain 和 ipcidr")
		}
	default:
		return set, errors.New("规则格式必须为 yaml 或 mrs")
	}
	return set, nil
}

func (set ruleSet) cacheName() string {
	digest := sha256.Sum256([]byte(set.Source + "\x00" + set.Behavior + "\x00" + set.Format))
	return fmt.Sprintf("%x.%s", digest[:16], set.Format)
}

func (set ruleSet) download(ctx context.Context) error {
	reader, err := set.openSource(ctx)
	if err != nil {
		return err
	}
	defer reader.Close()
	path, err := ruleSetPath()
	if err != nil {
		return err
	}
	dir := filepath.Join(filepath.Dir(path), "rules")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".rules-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	size, copyErr := io.Copy(file, io.LimitReader(reader, ruleSetLimit+1))
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return err
	}
	if size == 0 || size > ruleSetLimit {
		return errors.New("规则集为空或超过 16 MiB")
	}
	if set.Format == "yaml" {
		data, err := os.ReadFile(file.Name())
		if err != nil {
			return err
		}
		var decoded struct{ Payload []string }
		if err := yaml.Unmarshal(data, &decoded); err != nil || decoded.Payload == nil {
			return errors.New("规则集 YAML 必须包含 payload 列表")
		}
	}
	return os.Rename(file.Name(), filepath.Join(dir, set.cacheName()))
}

func (set ruleSet) openSource(ctx context.Context) (io.ReadCloser, error) {
	if filepath.IsAbs(set.Source) {
		return os.Open(set.Source)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, set.Source, nil)
	if err != nil {
		return nil, errors.New("无法建立规则集请求")
	}
	resp, err := profileClient.Do(req)
	if err != nil {
		return nil, errors.New("规则集下载失败")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("规则集服务器返回 HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func updateRuleSets(change func([]ruleSet) ([]ruleSet, error)) (string, error) {
	sets, err := readRuleSets()
	if err != nil {
		return "", err
	}
	if change != nil {
		sets, err = change(sets)
		if err != nil {
			return "", err
		}
		path, err := ruleSetPath()
		if err != nil {
			return "", err
		}
		if err := writeJSON(path, sets); err != nil {
			return "", err
		}
	}
	if len(sets) == 0 {
		return "暂无规则集", nil
	}
	var summary strings.Builder
	for i, set := range sets {
		state := "已启用"
		if set.Disabled {
			state = "已停用"
		}
		fmt.Fprintf(&summary, "%d. %s · %s · %s · %s\n", i+1, set.Name, set.Behavior, set.Format, state)
	}
	return strings.TrimSpace(summary.String()), nil
}

func saveRuleSet(ctx context.Context, replacement ruleSet, editing bool) (string, error) {
	return updateRuleSets(func(sets []ruleSet) ([]ruleSet, error) {
		for i, existing := range sets {
			if existing.Name != replacement.Name {
				continue
			}
			if !editing {
				return nil, errors.New("此规则集名称已存在")
			}
			if err := replacement.download(ctx); err != nil {
				return nil, err
			}
			replacement.Disabled = existing.Disabled
			sets[i] = replacement
			return sets, nil
		}
		if editing {
			return nil, errors.New("找不到指定名称的规则集")
		}
		if err := replacement.download(ctx); err != nil {
			return nil, err
		}
		return append(sets, replacement), nil
	})
}

func refreshRuleSets(ctx context.Context, onUpdated func([]ruleSet)) (string, error) {
	sets, err := readRuleSets()
	if err != nil {
		return "", err
	}
	var updated []ruleSet
	var failed int
	for _, set := range sets {
		if ctx.Err() != nil {
			break
		}
		if set.Disabled {
			continue
		}
		if err := set.download(ctx); err != nil {
			failed++
		} else {
			updated = append(updated, set)
		}
	}
	summary := fmt.Sprintf("规则集更新成功 %d 个，失败 %d 个", len(updated), failed)
	if ctx.Err() != nil {
		summary += " · 已停止剩余更新"
	}
	if len(updated) > 0 && onUpdated != nil {
		onUpdated(updated)
	}
	return summary, nil
}

func findRuleSet(name string) (ruleSet, error) {
	sets, err := readRuleSets()
	if err != nil {
		return ruleSet{}, err
	}
	for _, set := range sets {
		if set.Name == strings.TrimSpace(name) {
			return set, nil
		}
	}
	return ruleSet{}, errors.New("找不到指定名称的规则集")
}

func yamlField(mapping *yaml.Node, name string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == name {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func appendYAMLField(mapping *yaml.Node, key string, value *yaml.Node) {
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
}

func addRuleProvider(data []byte, set ruleSet, policy string) ([]byte, error) {
	if set.Disabled {
		return nil, errors.New("此规则集已停用")
	}
	policy = strings.TrimSpace(policy)
	if policy == "" || strings.ContainsAny(policy, ",\r\n") {
		return nil, errors.New("请输入有效的目标策略组或内建出站")
	}
	document, err := parseProfileYAML(data)
	if err != nil {
		return nil, err
	}
	root := document.Content[0]
	providers := yamlField(root, "rule-providers")
	if providers == nil {
		providers = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		appendYAMLField(root, "rule-providers", providers)
	}
	if providers.Kind != yaml.MappingNode {
		return nil, errors.New("rule-providers 必须是 YAML 映射")
	}
	if yamlField(providers, set.Name) != nil {
		return nil, errors.New("配置已包含同名 rule provider")
	}
	var provider yaml.Node
	if filepath.IsAbs(set.Source) {
		payload, err := set.localPayload()
		if err != nil {
			return nil, err
		}
		if err := provider.Encode(struct {
			Type     string   `yaml:"type"`
			Behavior string   `yaml:"behavior"`
			Payload  []string `yaml:"payload"`
		}{Type: "inline", Behavior: set.Behavior, Payload: payload}); err != nil {
			return nil, err
		}
	} else {
		if err := provider.Encode(struct {
			Type     string `yaml:"type"`
			Behavior string `yaml:"behavior"`
			Format   string `yaml:"format"`
			URL      string `yaml:"url"`
			Path     string `yaml:"path"`
			Interval int    `yaml:"interval"`
		}{
			Type: "http", Behavior: set.Behavior, Format: set.Format, URL: set.Source,
			Path: "./rules/stillwind-" + set.cacheName(), Interval: 86400,
		}); err != nil {
			return nil, err
		}
	}
	appendYAMLField(providers, set.Name, &provider)
	rules := yamlField(root, "rules")
	if rules == nil {
		rules = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		appendYAMLField(root, "rules", rules)
	}
	if rules.Kind != yaml.SequenceNode {
		return nil, errors.New("rules 必须是 YAML 列表")
	}
	index := len(rules.Content)
	for i, rule := range rules.Content {
		kind, _, _ := strings.Cut(rule.Value, ",")
		if strings.EqualFold(strings.TrimSpace(kind), "MATCH") {
			index = i
			break
		}
	}
	line := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "RULE-SET," + set.Name + "," + policy}
	rules.Content = append(rules.Content, nil)
	copy(rules.Content[index+1:], rules.Content[index:])
	rules.Content[index] = line
	return yaml.Marshal(document)
}

// seedRuleProviderCaches copies only caches owned by Stillwind-generated HTTP providers.
func seedRuleProviderCaches(profilePath string, document *yaml.Node) error {
	providers := yamlField(document.Content[0], "rule-providers")
	if providers == nil || providers.Kind != yaml.MappingNode {
		return nil
	}
	for index := 1; index < len(providers.Content); index += 2 {
		provider := providers.Content[index]
		if provider.Kind != yaml.MappingNode {
			continue
		}
		var spec struct {
			Type string `yaml:"type"`
			URL string `yaml:"url"`
			Path string `yaml:"path"`
			Format string `yaml:"format"`
			Behavior string `yaml:"behavior"`
		}
		if err := provider.Decode(&spec); err != nil || spec.Type != "http" {
			continue
		}
		set, err := newRuleSet("provider", spec.URL, spec.Behavior, spec.Format)
		if err != nil || filepath.IsAbs(spec.URL) || spec.Path != "./rules/stillwind-"+set.cacheName() {
			continue
		}
		path, err := ruleSetPath()
		if err != nil {
			return err
		}
		source := filepath.Join(filepath.Dir(path), "rules", set.cacheName())
		destination := filepath.Join(filepath.Dir(profilePath), "rules", "stillwind-"+set.cacheName())
		if err := copyRuleProviderCache(source, destination); err != nil {
			return err
		}
	}
	return nil
}

func copyRuleProviderCache(source, destination string) error {
	input, err := os.Open(source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer input.Close()
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	output, err := os.CreateTemp(filepath.Dir(destination), ".stillwind-rules-*")
	if err != nil {
		return err
	}
	defer os.Remove(output.Name())
	size, copyErr := io.Copy(output, io.LimitReader(input, ruleSetLimit+1))
	if err := errors.Join(copyErr, output.Close()); err != nil {
		return err
	}
	if size == 0 || size > ruleSetLimit {
		return errors.New("规则集缓存为空或超过 16 MiB")
	}
	return os.Rename(output.Name(), destination)
}

func (library *profileLibrary) addRuleSetCopy(set ruleSet, policy string) error {
	path := library.current()
	if path == "" {
		return errors.New("请先选中配置")
	}
	data, err := readProfileBytes(path)
	if err != nil {
		return err
	}
	generated, err := addRuleProvider(data, set, policy)
	if err != nil {
		return err
	}
	return library.addGeneratedCopy(generated, set.Name)
}

func (library *profileLibrary) addGeneratedCopy(generated []byte, suffix string) error {
	path := library.current()
	if path == "" {
		return errors.New("请先选中配置")
	}
	if len(generated) > maxProfileBytes {
		return errors.New("生成配置超过 8 MiB")
	}
	copyPath, err := writeProfile(filepath.Dir(path), generated)
	if err != nil {
		return err
	}
	name := library.Profiles[library.Selected].Name + " + " + suffix
	library.Profiles = append(library.Profiles, savedProfile{Name: name, Path: copyPath})
	library.Selected = len(library.Profiles) - 1
	return nil
}

func editSavedRuleSet(sets []ruleSet, name, operation string) ([]ruleSet, error) {
	name = strings.TrimSpace(name)
	for i, set := range sets {
		if set.Name != name {
			continue
		}
		switch operation {
		case "toggle":
			sets[i].Disabled = !set.Disabled
		case "remove":
			sets = append(sets[:i], sets[i+1:]...)
		case "up":
			if i == 0 {
				return nil, errors.New("规则集已在列表顶部")
			}
			sets[i-1], sets[i] = sets[i], sets[i-1]
		case "down":
			if i+1 == len(sets) {
				return nil, errors.New("规则集已在列表底部")
			}
			sets[i], sets[i+1] = sets[i+1], sets[i]
		}
		return sets, nil
	}
	return nil, errors.New("找不到指定名称的规则集")
}

func (set ruleSet) preview() (string, error) {
	path, err := ruleSetPath()
	if err != nil {
		return "", err
	}
	file, err := os.Open(filepath.Join(filepath.Dir(path), "rules", set.cacheName()))
	if err != nil {
		return "", err
	}
	defer file.Close()
	if set.Format == "mrs" {
		info, err := file.Stat()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%s · MRS · %d 字节", set.Name, info.Size()), nil
	}
	data, err := io.ReadAll(io.LimitReader(file, ruleSetLimit+1))
	if err != nil {
		return "", err
	}
	if len(data) > ruleSetLimit {
		return "", errors.New("规则集超过 16 MiB")
	}
	var decoded struct{ Payload []string }
	if err := yaml.Unmarshal(data, &decoded); err != nil || decoded.Payload == nil {
		return "", errors.New("规则集 YAML 必须包含 payload 列表")
	}
	var summary strings.Builder
	fmt.Fprintf(&summary, "%s · %d 条规则\n", set.Name, len(decoded.Payload))
	for _, rule := range decoded.Payload[:min(20, len(decoded.Payload))] {
		if summary.Len()+len(rule) > 4096 {
			break
		}
		fmt.Fprintln(&summary, rule)
	}
	return strings.TrimSpace(summary.String()), nil
}

func (set ruleSet) localPayload() ([]string, error) {
	path, err := ruleSetPath()
	if err != nil {
		return nil, err
	}
	file, err := os.Open(filepath.Join(filepath.Dir(path), "rules", set.cacheName()))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, ruleSetLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > ruleSetLimit {
		return nil, errors.New("规则集超过 16 MiB")
	}
	var decoded struct{ Payload []string }
	if err := yaml.Unmarshal(data, &decoded); err != nil || decoded.Payload == nil {
		return nil, errors.New("规则集 YAML 必须包含 payload 列表")
	}
	return decoded.Payload, nil
}

func usesUpdatedRules(path string, sets []ruleSet) bool {
	data, err := readProfileBytes(path)
	if err != nil {
		return false
	}
	document, err := parseProfileYAML(data)
	if err != nil {
		return false
	}
	providers := yamlField(document.Content[0], "rule-providers")
	if providers == nil || providers.Kind != yaml.MappingNode {
		return false
	}
	updated := make(map[string]ruleSet)
	for _, set := range sets {
		if !filepath.IsAbs(set.Source) {
			updated["./rules/stillwind-"+set.cacheName()] = set
		}
	}
	for i := 1; i < len(providers.Content); i += 2 {
		var spec struct {
			Type, URL, Path, Format, Behavior string
		}
		if providers.Content[i].Decode(&spec) != nil || spec.Type != "http" {
			continue
		}
		if set, ok := updated[spec.Path]; ok && set.Source == spec.URL && set.Format == spec.Format && set.Behavior == spec.Behavior {
			return true
		}
	}
	return false
}

const ruleCatalogURL = "https://github.com/GUI-for-Cores/Ruleset-Hub/releases/download/latest/meta-full.json"

type ruleCatalogItem struct {
	Name, Type, Description string
	Count int
}

type ruleCatalog struct {
	Geosite, Geoip string
	List []ruleCatalogItem
}

func (item ruleCatalogItem) id() string {
	return item.Type + ":" + item.Name
}

func ruleCatalogPath() (string, error) {
	path, err := ruleSetPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "rule-catalog.json"), nil
}

func decodeRuleCatalog(reader io.Reader) (ruleCatalog, error) {
	var catalog ruleCatalog
	data, err := io.ReadAll(io.LimitReader(reader, ruleSetLimit+1))
	if err != nil {
		return catalog, err
	}
	if len(data) > ruleSetLimit || json.Unmarshal(data, &catalog) != nil || len(catalog.List) == 0 {
		return ruleCatalog{}, errors.New("规则集中心索引无效")
	}
	for _, base := range []string{catalog.Geoip, catalog.Geosite} {
		address, err := url.Parse(base)
		if err != nil || address.Scheme != "https" || address.Hostname() == "" ||
			address.User != nil || address.RawQuery != "" || address.Fragment != "" {
			return ruleCatalog{}, errors.New("规则集中心下载地址无效")
		}
	}
	seen := make(map[string]struct{}, len(catalog.List))
	for _, item := range catalog.List {
		if item.Name == "" || strings.ContainsAny(item.Name, "/\\,\r\n") ||
			item.Type != "geoip" && item.Type != "geosite" {
			return ruleCatalog{}, errors.New("规则集中心条目无效")
		}
		if _, duplicate := seen[item.id()]; duplicate {
			return ruleCatalog{}, errors.New("规则集中心包含重复条目")
		}
		seen[item.id()] = struct{}{}
	}
	return catalog, nil
}

func readRuleCatalog() (ruleCatalog, error) {
	path, err := ruleCatalogPath()
	if err != nil {
		return ruleCatalog{}, err
	}
	file, err := os.Open(path)
	if err != nil {
		return ruleCatalog{}, err
	}
	defer file.Close()
	return decodeRuleCatalog(file)
}

func refreshRuleCatalog(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ruleCatalogURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := profileClient.Do(req)
	if err != nil {
		return "", errors.New("规则集中心下载失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("规则集中心返回 HTTP %d", resp.StatusCode)
	}
	next, err := decodeRuleCatalog(resp.Body)
	if err != nil {
		return "", err
	}
	previous, _ := readRuleCatalog()
	path, err := ruleCatalogPath()
	if err != nil {
		return "", err
	}
	if err := writeJSON(path, next); err != nil {
		return "", err
	}
	if len(previous.List) == 0 {
		return fmt.Sprintf("已下载规则集中心索引，共 %d 项", len(next.List)), nil
	}
	old := make(map[string]ruleCatalogItem, len(previous.List))
	for _, item := range previous.List {
		old[item.id()] = item
	}
	var added, updated, removed []string
	for _, item := range next.List {
		id := item.id()
		if prior, ok := old[id]; !ok {
			added = append(added, id)
		} else if prior != item || item.Type == "geoip" && previous.Geoip != next.Geoip ||
			item.Type == "geosite" && previous.Geosite != next.Geosite {
			updated = append(updated, id)
		}
		delete(old, id)
	}
	for _, item := range previous.List {
		if _, ok := old[item.id()]; ok {
			removed = append(removed, item.id())
		}
	}
	return fmt.Sprintf("新增 %d 项，移除 %d 项，更新 %d 项\n%s", len(added), len(removed), len(updated),
		strings.Join(append(append(added, removed...), updated...), "\n")), nil
}

func (catalog ruleCatalog) search(query string) string {
	query = strings.ToLower(strings.TrimSpace(query))
	var results strings.Builder
	count := 0
	for _, item := range catalog.List {
		if !strings.Contains(strings.ToLower(item.id()+" "+item.Description), query) {
			continue
		}
		count++
		if count <= 80 {
			fmt.Fprintf(&results, "%s · %d · %s\n", item.id(), item.Count, item.Description)
		}
	}
	if count == 0 {
		return "没有匹配的规则集"
	}
	if count > 80 {
		fmt.Fprintf(&results, "共 %d 项，请缩小搜索范围以查看更多结果", count)
	}
	return results.String()
}

func (catalog ruleCatalog) ruleSet(id, format string) (ruleSet, error) {
	for _, item := range catalog.List {
		if item.id() != strings.TrimSpace(id) {
			continue
		}
		base, behavior := catalog.Geosite, "domain"
		if item.Type == "geoip" {
			base, behavior = catalog.Geoip, "ipcidr"
		}
		format = strings.ToLower(strings.TrimSpace(format))
		return newRuleSet(item.Name+"-"+item.Type+"."+format,
			strings.TrimRight(base, "/")+"/"+url.PathEscape(item.Name)+"."+format, behavior, format)
	}
	return ruleSet{}, errors.New("规则集中心没有该条目")
}

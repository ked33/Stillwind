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
	link, err := url.Parse(set.Source)
	if err != nil || (link.Scheme != "http" && link.Scheme != "https") || link.Hostname() == "" {
		return set, errors.New("请输入有效的 HTTP(S) 规则集地址")
	}
	switch set.Behavior {
	case "domain", "ipcidr", "classical":
	default:
		return set, errors.New("规则行为必须为 domain、ipcidr 或 classical")
	}
	switch set.Format {
	case "yaml":
	case "mrs":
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, set.Source, nil)
	if err != nil {
		return errors.New("无法建立规则集请求")
	}
	resp, err := profileClient.Do(req)
	if err != nil {
		return errors.New("规则集下载失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("规则集服务器返回 HTTP %d", resp.StatusCode)
	}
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
	size, copyErr := io.Copy(file, io.LimitReader(resp.Body, ruleSetLimit+1))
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
		fmt.Fprintf(&summary, "%d. %s · %s · %s\n", i+1, set.Name, set.Behavior, set.Format)
	}
	return strings.TrimSpace(summary.String()), nil
}

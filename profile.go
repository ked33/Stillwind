package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const maxProfileBytes = 8 << 20

var profileClient = &http.Client{Timeout: 30 * time.Second}

func importProfile(ctx context.Context, source, script, subscribeScript string) (string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return "", errors.New("请输入配置文件路径或订阅 URL")
	}
	var reader io.ReadCloser
	var path string
	link, err := url.Parse(source)
	subscribeScript = strings.TrimSpace(subscribeScript)
	remote := err == nil && (link.Scheme == "https" || link.Scheme == "http")
	if remote {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
		if err != nil {
			return "", errors.New("订阅 URL 无效")
		}
		resp, err := profileClient.Do(req)
		if err != nil {
			return "", errors.New("订阅下载失败")
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return "", fmt.Errorf("订阅服务器返回 HTTP %d", resp.StatusCode)
		}
		reader = resp.Body
	} else {
		if subscribeScript != "" {
			return "", errors.New("onSubscribe 仅用于 HTTP(S) 订阅")
		}
		path, err = filepath.Abs(source)
		if err != nil {
			return "", err
		}
		file, err := os.Open(path)
		if err != nil {
			return "", err
		}
		reader = file
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxProfileBytes+1))
	if err != nil {
		return "", errors.New("读取配置失败")
	}
	if err := validateProfileYAML(data); err != nil {
		return "", err
	}
	store, err := openPluginLibrary()
	if err != nil {
		return "", err
	}
	if remote {
		data, _, err = store.transformProfile(ctx, data, true)
		if err != nil {
			return "", err
		}
	}
	if subscribeScript != "" {
		data, err = processSubscription(ctx, subscribeScript, data)
		if err != nil {
			return "", err
		}
	}
	data, transformed, err := store.transformProfile(ctx, data, false)
	if err != nil {
		return "", err
	}
	script = strings.TrimSpace(script)
	if script != "" {
		data, err = generateProfile(ctx, script, data)
		if err != nil {
			return "", err
		}
	} else if path != "" && !transformed {
		return path, nil
	}
	var dir string
	if path != "" {
		dir = filepath.Dir(path)
	} else {
		base, err := stillwindDataDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(base, "profiles")
	}
	return writeProfile(dir, data)
}

func parseProfileYAML(data []byte) (*yaml.Node, error) {
	if len(data) > maxProfileBytes {
		return nil, errors.New("配置超过 8 MiB")
	}
	var fields yaml.Node
	if err := yaml.Unmarshal(data, &fields); err != nil || len(fields.Content) != 1 || fields.Content[0].Kind != yaml.MappingNode || len(fields.Content[0].Content) == 0 {
		return nil, errors.New("需要非空的 Mihomo YAML 配置")
	}
	return &fields, nil
}

func validateProfileYAML(data []byte) error {
	_, err := parseProfileYAML(data)
	return err
}

func writeProfile(dir string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(dir, "stillwind-*.yaml")
	if err != nil {
		return "", err
	}
	_, writeErr := file.Write(data)
	err = errors.Join(writeErr, file.Close())
	if err != nil {
		os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func exportProfile(path, destination string) error {
	if path == "" {
		return errors.New("请先选中配置")
	}
	destination = strings.TrimSpace(destination)
	if !filepath.IsAbs(destination) {
		return errors.New("请输入导出文件的绝对路径")
	}
	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer source.Close()
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return errors.New("导出位置已有文件，请换一个文件名")
	}
	if err != nil {
		return err
	}
	size, copyErr := io.Copy(output, io.LimitReader(source, maxProfileBytes+1))
	closeErr := output.Close()
	if size > maxProfileBytes {
		copyErr = errors.Join(copyErr, errors.New("配置超过 8 MiB"))
	}
	if err := errors.Join(copyErr, closeErr); err != nil {
		return errors.Join(err, os.Remove(destination))
	}
	return nil
}

func readProfileBytes(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxProfileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxProfileBytes {
		return nil, errors.New("配置超过 8 MiB")
	}
	return data, nil
}

package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var appVersion = "0.2.0"
var appRevision = "development"

const appRepository = "ked33/Stillwind"
const coreRepository = "MetaCubeX/mihomo"
const maxUpdateBytes = 256 << 20

type releaseAsset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

type releaseInfo struct {
	Tag        string         `json:"tag_name"`
	URL        string         `json:"html_url"`
	Notes      string         `json:"body"`
	Prerelease bool           `json:"prerelease"`
	Assets     []releaseAsset `json:"assets"`
}

func getRelease(ctx context.Context, repository, channel string) (releaseInfo, error) {
	endpoint := "https://api.github.com/repos/" + repository + "/releases/latest"
	if channel == "alpha" && repository == coreRepository {
		endpoint = "https://api.github.com/repos/" + repository + "/releases/tags/Prerelease-Alpha"
	} else if channel != "stable" && channel != "" {
		return releaseInfo{}, errors.New("请选择 stable 或 alpha 核心通道")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return releaseInfo{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Stillwind/"+appVersion)
	resp, err := profileClient.Do(req)
	if err != nil {
		return releaseInfo{}, errors.New("无法读取 GitHub 版本信息")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return releaseInfo{}, errors.New("尚无正式 Release，请从 GitHub Actions 下载构建")
	}
	if resp.StatusCode != http.StatusOK {
		return releaseInfo{}, fmt.Errorf("GitHub 返回 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil || len(data) > 4<<20 {
		return releaseInfo{}, errors.New("版本信息过大或读取失败")
	}
	var release releaseInfo
	if err := json.Unmarshal(data, &release); err != nil || release.Tag == "" {
		return releaseInfo{}, errors.New("版本信息无效")
	}
	return release, nil
}

func (release releaseInfo) summary() string {
	text := release.Tag
	if len(release.Notes) != 0 {
		notes := []rune(release.Notes)
		if len(notes) > 2000 {
			notes = append(notes[:2000], '…')
		}
		text += "\n" + string(notes)
	}
	return text
}

func selectCoreAsset(release releaseInfo, cpu string) (releaseAsset, error) {
	cpu = strings.TrimSpace(cpu)
	if cpu == "" {
		cpu = "compatible"
	}
	switch cpu {
	case "compatible", "v1", "v2", "v3":
	default:
		return releaseAsset{}, errors.New("CPU 等级请选择 compatible、v1、v2 或 v3")
	}
	prefix := "mihomo-windows-amd64-" + cpu + "-"
	for _, asset := range release.Assets {
		if strings.HasPrefix(asset.Name, prefix) && strings.HasSuffix(asset.Name, ".zip") && !strings.Contains(asset.Name, "-go") {
			return asset, nil
		}
	}
	return releaseAsset{}, errors.New("此核心版本没有所选 CPU 等级的 Windows x64 包")
}

func (release releaseInfo) appAsset() (releaseAsset, error) {
	name := "Stillwind-windows-x64.zip"
	if runtime.GOOS == "android" {
		name = "Stillwind-android-arm64.apk"
	}
	for _, asset := range release.Assets {
		if asset.Name == name {
			return asset, nil
		}
	}
	return releaseAsset{}, errors.New("此版本没有当前平台的安装包")
}

func updateCacheDir() (string, error) {
	dir, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "updates")
	return dir, os.MkdirAll(dir, 0700)
}

func assetHash(asset releaseAsset) ([]byte, error) {
	hash, err := hex.DecodeString(strings.TrimPrefix(asset.Digest, "sha256:"))
	if err != nil || !strings.HasPrefix(asset.Digest, "sha256:") || len(hash) != sha256.Size {
		return nil, errors.New("发布包缺少有效 SHA-256，无法校验下载")
	}
	return hash, nil
}

func validAssetURL(address string) bool {
	link, err := url.Parse(address)
	return err == nil && link.Scheme == "https" && strings.EqualFold(link.Host, "github.com") && link.User == nil && strings.Contains(link.Path, "/releases/download/")
}

func downloadReleaseAsset(ctx context.Context, asset releaseAsset) (string, error) {
	hash, err := assetHash(asset)
	if err != nil {
		return "", err
	}
	if !validAssetURL(asset.URL) || asset.Size <= 0 || asset.Size > maxUpdateBytes {
		return "", errors.New("发布包地址或大小无效")
	}
	dir, err := updateCacheDir()
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.URL, nil)
	if err != nil {
		return "", err
	}
	resp, err := nativeHTTPClient(3 * time.Minute).Do(req)
	if err != nil {
		return "", errors.New("发布包下载失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载服务器返回 HTTP %d", resp.StatusCode)
	}
	file, err := os.CreateTemp(dir, "package-*")
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		file.Close()
		if !keep {
			os.Remove(file.Name())
		}
	}()
	digest := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(resp.Body, maxUpdateBytes+1))
	if err != nil {
		return "", err
	}
	if written != asset.Size || written > maxUpdateBytes || !strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), hex.EncodeToString(hash)) {
		return "", errors.New("发布包大小或 SHA-256 不符")
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	keep = true
	return file.Name(), nil
}

func extractUpdateFile(archive, name, destination string, core bool) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return errors.New("发布包不是有效 ZIP")
	}
	defer reader.Close()
	var selected *zip.File
	for _, entry := range reader.File {
		entryName := strings.ReplaceAll(entry.Name, "\\", "/")
		match := entryName == name
		if core {
			match = !strings.Contains(entryName, "/") && strings.HasPrefix(entryName, "mihomo") && strings.HasSuffix(entryName, ".exe")
		}
		if !match {
			continue
		}
		if selected != nil || !entry.Mode().IsRegular() || entry.UncompressedSize64 > maxUpdateBytes {
			return errors.New("发布包中的可执行文件无效或重复")
		}
		selected = entry
	}
	if selected == nil {
		return fmt.Errorf("发布包缺少 %s", name)
	}
	source, err := selected.Open()
	if err != nil {
		return err
	}
	defer source.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(output, io.LimitReader(source, maxUpdateBytes+1))
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil || written > maxUpdateBytes {
		os.Remove(destination)
		return errors.Join(copyErr, closeErr, errors.New("无法解压发布包"))
	}
	return nil
}

func newerVersion(candidate, current string) bool {
	parse := func(value string) ([]int, bool) {
		fields := strings.Split(strings.TrimPrefix(value, "v"), ".")
		if len(fields) != 3 {
			return nil, false
		}
		numbers := make([]int, 3)
		for i, field := range fields {
			number, err := strconv.Atoi(field)
			if err != nil || number < 0 {
				return nil, false
			}
			numbers[i] = number
		}
		return numbers, true
	}
	left, ok := parse(candidate)
	if !ok {
		return false
	}
	right, ok := parse(current)
	if !ok {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return left[i] > right[i]
		}
	}
	return false
}

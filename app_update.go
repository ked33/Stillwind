package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
)

type stagedAppUpdate struct {
	Version string
	Package string
	SHA256  string
}

func stageAppUpdate(ctx context.Context) (string, error) {
	release, err := getRelease(ctx, appRepository, "stable")
	if err != nil {
		return "", err
	}
	if !newerVersion(release.Tag, appVersion) {
		return "", errors.New("当前已是最新正式版本")
	}
	asset, err := release.appAsset()
	if err != nil {
		return "", err
	}
	path, err := downloadReleaseAsset(ctx, asset)
	if err != nil {
		return "", err
	}
	dir, err := updateCacheDir()
	if err != nil {
		os.Remove(path)
		return "", err
	}
	stage := stagedAppUpdate{Version: release.Tag, Package: filepath.Base(path), SHA256: asset.Digest}
	if err := writeJSON(filepath.Join(dir, "app-update.json"), stage); err != nil {
		os.Remove(path)
		return "", err
	}
	return "已下载并校验 " + release.Tag + "，可安装更新", nil
}

func readStagedAppUpdate() (stagedAppUpdate, string, error) {
	var stage stagedAppUpdate
	dir, err := updateCacheDir()
	if err != nil {
		return stage, "", err
	}
	data, err := os.ReadFile(filepath.Join(dir, "app-update.json"))
	if err != nil {
		return stage, "", errors.New("请先下载应用更新")
	}
	if len(data) > 4096 || decodeStagedUpdate(data, &stage) != nil || !filepath.IsLocal(stage.Package) || filepath.Base(stage.Package) != stage.Package || !newerVersion(stage.Version, appVersion) {
		return stage, "", errors.New("更新记录无效")
	}
	path := filepath.Join(dir, stage.Package)
	file, err := os.Open(path)
	if err != nil {
		return stage, "", err
	}
	defer file.Close()
	digest := sha256.New()
	written, err := io.Copy(digest, io.LimitReader(file, maxUpdateBytes+1))
	if err != nil || written > maxUpdateBytes || "sha256:"+hex.EncodeToString(digest.Sum(nil)) != stage.SHA256 {
		return stage, "", errors.New("待安装包 SHA-256 不符，请重新下载")
	}
	return stage, path, nil
}

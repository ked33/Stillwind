package main

import (
	"errors"
	"net/url"
	"strings"
)

func parseImportDeepLink(text string) (string, error) {
	link, err := url.Parse(text)
	if err != nil || (link.Scheme != "clash" && link.Scheme != "stillwind") {
		return "", errors.New("导入链接无效")
	}
	if link.Host != "install-config" && link.Host != "import-remote-profile" {
		return "", errors.New("未知的订阅导入操作")
	}
	source := strings.TrimSpace(link.Query().Get("url"))
	remote, err := url.Parse(source)
	if err != nil || remote.User != nil || (remote.Scheme != "http" && remote.Scheme != "https") || remote.Hostname() == "" {
		return "", errors.New("导入链接需要 HTTP(S) 订阅地址")
	}
	return remote.String(), nil
}

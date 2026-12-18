package main

import (
	"archive/zip"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
)

func terminalProxyCommands(httpEndpoint, socksEndpoint string) (string, error) {
	values := make(map[string]string)
	for _, item := range []struct{ address, scheme string }{{httpEndpoint, "http"}, {socksEndpoint, "socks5h"}} {
		address := strings.TrimSpace(item.address)
		if address == "" {
			continue
		}
		host, port, err := net.SplitHostPort(address)
		number, portErr := strconv.Atoi(port)
		ip := net.ParseIP(host)
		if err != nil || portErr != nil || number < 1 || number > 65535 || !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
			return "", errors.New("终端代理需要本机回环地址及有效端口，如 127.0.0.1:7890")
		}
		address = net.JoinHostPort(host, strconv.Itoa(number))
		link := item.scheme + "://" + address
		if item.scheme == "http" {
			values["http_proxy"], values["https_proxy"] = link, link
		}
		values["all_proxy"] = link
	}
	if len(values) == 0 {
		return "", errors.New("请输入 HTTP 或 SOCKS 代理地址")
	}
	var powershell, cmd strings.Builder
	for _, name := range []string{"http_proxy", "https_proxy", "all_proxy"} {
		value := values[name]
		if value == "" {
			fmt.Fprintf(&powershell, "Remove-Item Env:%s -ErrorAction SilentlyContinue\n", name)
			fmt.Fprintf(&cmd, "set \"%s=\"\n", name)
		} else {
			fmt.Fprintf(&powershell, "$env:%s = '%s'\n", name, value)
			fmt.Fprintf(&cmd, "set \"%s=%s\"\n", name, value)
		}
	}
	return "PowerShell\n" + powershell.String() + "\nCMD\n" + cmd.String(), nil
}

func validPackageSID(sid string) bool {
	parts := strings.Split(sid, "-")
	if len(parts) != 11 || parts[0] != "S" || parts[1] != "1" || parts[2] != "15" || parts[3] != "2" {
		return false
	}
	for _, part := range parts[4:] {
		if part == "" {
			return false
		}
		if _, err := strconv.ParseUint(part, 10, 32); err != nil {
			return false
		}
	}
	return true
}

type dnsFamilyState struct {
	InterfaceIndex int
	InterfaceID    string
	Family         string
	Static         bool
	Servers        []string
}

type dnsSnapshot struct{ IPv4, IPv6 dnsFamilyState }
type dnsFamilyLease struct{ Previous, Applied dnsFamilyState }
type systemDNSLease struct {
	mu       sync.Mutex
	families []dnsFamilyLease
}

func parseSystemDNSServers(text string) (map[string][]string, error) {
	result := map[string][]string{"IPv4": {}, "IPv6": {}}
	seen := make(map[string]bool)
	for _, word := range strings.Fields(strings.ReplaceAll(text, ",", " ")) {
		ip := net.ParseIP(word)
		if ip == nil || ip.IsUnspecified() || ip.IsMulticast() {
			return nil, errors.New("DNS 服务器应为有效 IPv4 或 IPv6 地址")
		}
		value := ip.String()
		if seen[value] {
			continue
		}
		seen[value] = true
		family := "IPv6"
		if ip.To4() != nil {
			family = "IPv4"
		}
		result[family] = append(result[family], value)
	}
	if len(seen) == 0 || len(seen) > 8 {
		return nil, errors.New("请输入 1–8 个 DNS 服务器地址")
	}
	return result, nil
}

func sameDNSState(a, b dnsFamilyState) bool {
	if a.InterfaceIndex != b.InterfaceIndex || !strings.EqualFold(a.InterfaceID, b.InterfaceID) || a.Family != b.Family || a.Static != b.Static || len(a.Servers) != len(b.Servers) {
		return false
	}
	for i, value := range a.Servers {
		left, right := net.ParseIP(value), net.ParseIP(b.Servers[i])
		if left == nil || right == nil || !left.Equal(right) {
			return false
		}
	}
	return true
}

func windowsEncodedCommand(script string) string {
	words := utf16.Encode([]rune(script))
	data := make([]byte, len(words)*2)
	for i, word := range words {
		binary.LittleEndian.PutUint16(data[i*2:], word)
	}
	return base64.StdEncoding.EncodeToString(data)
}

func clearCoreDownloadCache() (string, error) {
	base, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "updates")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "没有核心下载缓存", nil
	}
	if err != nil {
		return "", err
	}
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", err
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(resolvedBase, resolvedDir)
	if err != nil || !filepath.IsLocal(relative) || !strings.EqualFold(relative, "updates") {
		return "", errors.New("缓存目录不在应用数据目录内")
	}
	var count int
	for _, file := range files {
		if file.IsDir() || !strings.HasPrefix(file.Name(), "package-") {
			continue
		}
		info, err := file.Info()
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		path := filepath.Join(dir, file.Name())
		archive, err := zip.OpenReader(path)
		if err != nil {
			continue
		}
		core, app := false, false
		for _, entry := range archive.File {
			name := strings.ToLower(filepath.Base(entry.Name))
			if strings.HasPrefix(name, "mihomo") && strings.HasSuffix(name, ".exe") {
				core = true
			}
			if strings.HasPrefix(name, "stillwind") {
				app = true
			}
		}
		if err := archive.Close(); err != nil {
			return "", err
		}
		if core && !app {
			if err := os.Remove(path); err != nil {
				return "", err
			}
			count++
		}
	}
	return fmt.Sprintf("已清理 %d 个核心下载包", count), nil
}

func coreDirectoryURL() (string, error) {
	app, err := os.Executable()
	if err != nil {
		return "", err
	}
	path := filepath.ToSlash(filepath.Dir(app))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String(), nil
}

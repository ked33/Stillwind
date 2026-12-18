package main

import (
	"errors"
	"regexp"
	"sort"
	"strings"
)

type nativeAndroidApp struct {
	PackageName      string `json:"packageName"`
	Label            string `json:"label"`
	UID              int    `json:"uid"`
	System           bool   `json:"system"`
	FirstInstallTime int64  `json:"firstInstallTime"`
	LastUpdateTime   int64  `json:"lastUpdateTime"`
	Missing          bool   `json:"-"`
}
type nativeAndroidVPNSettings struct {
	Override            bool     `json:"override"`
	Mode                string   `json:"mode"`
	Packages            []string `json:"packages"`
	BypassPrivate       bool     `json:"bypassPrivate"`
	AllowBypass         bool     `json:"allowBypass"`
	SystemProxy         bool     `json:"systemProxy"`
	AutoRestart         bool     `json:"autoRestart"`
	DynamicNotification bool     `json:"dynamicNotification"`
	ReduceWhenScreenOff bool     `json:"reduceWhenScreenOff"`
	DNSHijacking        bool     `json:"dnsHijacking"`
	IPv6                *bool    `json:"ipv6"`
}

var nativeAndroidPackagePattern = regexp.MustCompile(`^[A-Za-z0-9_]+(?:\.[A-Za-z0-9_]+)+$`)

func nativeAndroidPackages(text string) ([]string, error) {
	result := []string{}
	seen := make(map[string]bool)
	for _, name := range strings.Fields(strings.NewReplacer(",", " ", ";", " ").Replace(text)) {
		if len(name) > 255 || !nativeAndroidPackagePattern.MatchString(name) {
			return nil, errors.New("应用包名无效")
		}
		if !seen[name] {
			seen[name] = true
			result = append(result, name)
		}
	}
	if len(result) > 2000 {
		return nil, errors.New("应用名单超过 2000 项")
	}
	sort.Strings(result)
	return result, nil
}

func nativeAndroidAppRows(apps []nativeAndroidApp, selected map[string]bool, query, order string, showSystem, onlySelected bool) []nativeAndroidApp {
	query = strings.ToLower(strings.TrimSpace(query))
	rows := []nativeAndroidApp{}
	installed := make(map[string]bool)
	for _, app := range apps {
		installed[app.PackageName] = true
		if !showSystem && app.System && !selected[app.PackageName] {
			continue
		}
		if onlySelected && !selected[app.PackageName] {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(app.Label+" "+app.PackageName), query) {
			continue
		}
		rows = append(rows, app)
	}
	for name, on := range selected {
		if !on || installed[name] {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(name), query) {
			continue
		}
		rows = append(rows, nativeAndroidApp{PackageName: name, Label: name, Missing: true})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		switch order {
		case "selected":
			if selected[a.PackageName] != selected[b.PackageName] {
				return selected[a.PackageName]
			}
		case "uid":
			if a.UID != b.UID {
				return a.UID < b.UID
			}
		case "installed":
			if a.FirstInstallTime != b.FirstInstallTime {
				return a.FirstInstallTime > b.FirstInstallTime
			}
		case "updated":
			if a.LastUpdateTime != b.LastUpdateTime {
				return a.LastUpdateTime > b.LastUpdateTime
			}
		case "package":
			return a.PackageName < b.PackageName
		}
		return strings.ToLower(a.Label)+a.PackageName < strings.ToLower(b.Label)+b.PackageName
	})
	return rows
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

const maxNativeLocaleBytes = 1 << 20

type nativeLocale struct {
	Code    string
	Name    string
	Strings map[string]string
}

var nativeLocaleState atomic.Pointer[nativeLocale]
var nativeLocaleCodePattern = regexp.MustCompile(`^[a-z]{2,3}(?:-[a-z0-9]{2,8})*$`)

func normalizeNativeLocaleCode(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	switch code {
	case "zh", "zh-cn":
		return "zh-CN"
	case "en-us":
		return "en"
	}
	return code
}

func validNativeLocaleCode(code string) bool {
	return len(code) <= 40 && nativeLocaleCodePattern.MatchString(strings.ToLower(code))
}

func nativeLocaleDir() (string, error) {
	dir, err := stillwindDataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "locales"), nil
}

func parseNativeLocale(data []byte) (nativeLocale, error) {
	var locale nativeLocale
	if len(data) > maxNativeLocaleBytes || !utf8.Valid(data) {
		return locale, errors.New("语言包无效或超过 1 MiB")
	}
	text := strings.TrimSpace(string(data))
	if text == "" || text[0] != '{' {
		return locale, errors.New("语言包必须是 JSON 对象")
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&locale); err != nil {
		return locale, errors.New("语言包包含未知字段或字段类型无效")
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return locale, errors.New("语言包只能包含一个 JSON 对象")
	}
	locale.Code = normalizeNativeLocaleCode(locale.Code)
	locale.Name = strings.TrimSpace(locale.Name)
	if !validNativeLocaleCode(locale.Code) || locale.Name == "" || utf8.RuneCountInString(locale.Name) > 80 || strings.ContainsAny(locale.Name, "\x00\r\n") {
		return locale, errors.New("语言包 Code 或 Name 无效")
	}
	if len(locale.Strings) == 0 || len(locale.Strings) > 2000 {
		return locale, errors.New("语言包需要 1–2000 条翻译")
	}
	for key, value := range locale.Strings {
		if key == "" || value == "" || utf8.RuneCountInString(key) > 512 || utf8.RuneCountInString(value) > 4096 || strings.ContainsAny(key, "\x00\r\n") || strings.ContainsRune(value, 0) {
			return locale, errors.New("语言包的翻译键或文本为空、过长或包含无效字符")
		}
	}
	return locale, nil
}

func readNativeLocale(code string) (nativeLocale, error) {
	code = normalizeNativeLocaleCode(code)
	switch code {
	case "", "zh-CN":
		return nativeLocale{Code: "zh-CN", Name: "简体中文"}, nil
	case "en":
		return nativeLocale{Code: "en", Name: "English", Strings: nativeEnglishStrings}, nil
	}
	if !validNativeLocaleCode(code) {
		return nativeLocale{}, errors.New("语言代码无效")
	}
	dir, err := nativeLocaleDir()
	if err != nil {
		return nativeLocale{}, err
	}
	file, err := os.Open(filepath.Join(dir, code+".json"))
	if err != nil {
		return nativeLocale{}, errors.New("所选语言包未安装或无法读取")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxNativeLocaleBytes+1))
	if err != nil {
		return nativeLocale{}, err
	}
	locale, err := parseNativeLocale(data)
	if err != nil {
		return nativeLocale{}, err
	}
	if locale.Code != code {
		return nativeLocale{}, errors.New("语言包的 Code 与文件名不符")
	}
	return locale, nil
}

func loadNativeLocale(code string) error {
	locale, err := readNativeLocale(code)
	if err != nil {
		locale = nativeLocale{Code: "zh-CN", Name: "简体中文"}
	}
	nativeLocaleState.Store(&locale)
	return err
}

func installNativeLocale(source string) (string, error) {
	source = strings.TrimSpace(source)
	if !filepath.IsAbs(source) {
		return "", errors.New("请输入语言包 JSON 文件的绝对路径")
	}
	file, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxNativeLocaleBytes+1))
	if err != nil {
		return "", err
	}
	locale, err := parseNativeLocale(data)
	if err != nil {
		return "", err
	}
	if locale.Code == "en" || locale.Code == "zh-CN" {
		return "", errors.New("不能替换内置的中英文语言包")
	}
	dir, err := nativeLocaleDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := writeJSON(filepath.Join(dir, locale.Code+".json"), locale); err != nil {
		return "", err
	}
	if currentNativeSettings().Language == locale.Code {
		nativeLocaleState.Store(&locale)
	}
	return locale.Code + " · " + locale.Name, nil
}

func removeNativeLocale(code string) error {
	code = normalizeNativeLocaleCode(code)
	if !validNativeLocaleCode(code) || code == "en" || code == "zh-CN" {
		return errors.New("请选择有效的第三方语言代码")
	}
	dir, err := nativeLocaleDir()
	if err != nil {
		return err
	}
	settings := currentNativeSettings()
	if settings.Language == code {
		settings.Language = "zh-CN"
		data, err := json.Marshal(settings)
		if err != nil {
			return err
		}
		if _, err := configureNativeSettings(string(data)); err != nil {
			return err
		}
	}
	err = os.Remove(filepath.Join(dir, code+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("此语言包未安装")
	}
	return err
}

func nativeLocalesSummary() (string, error) {
	lines := []string{"zh-CN · 简体中文", "en · English"}
	dir, err := nativeLocaleDir()
	if err != nil {
		return "", err
	}
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		code := strings.TrimSuffix(file.Name(), ".json")
		locale, err := readNativeLocale(code)
		if err == nil {
			lines = append(lines, fmt.Sprintf("%s · %s", locale.Code, locale.Name))
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n"), nil
}

func tr(text string) string {
	if locale := nativeLocaleState.Load(); locale != nil {
		if translated := locale.Strings[text]; translated != "" {
			return translated
		}
	}
	return text
}

var nativeEnglishStrings = map[string]string{
	"请选择本地 YAML 或完整配置订阅":             "Select a YAML file or a full configuration subscription",
	"请选择或导入配置":                       "Select or import a profile",
	"处理中…":                           "Working…",
	"YAML 文件路径或订阅 URL":               "YAML file path or subscription URL",
	"可选 onGenerate JavaScript 文件路径":  "Optional onGenerate JavaScript file path",
	"可选 onSubscribe JavaScript 文件路径": "Optional onSubscribe JavaScript file path",
	"可选配置名称":                         "Optional profile name",
	"订阅请求 JSON（UserAgent、Method、Timeout、Direct、ProxyURL、Headers、Body、UsageOverride）": "Subscription request JSON (UserAgent, Method, Timeout, Direct, ProxyURL, Headers, Body, UsageOverride)",
	"保存请求参数并更新选中订阅": "Save request options and update the selected subscription",
	"导入配置":              "Import profile",
	"从剪贴板导入 YAML":       "Import YAML from clipboard",
	"配置编号":              "Profile number",
	"选中配置":              "Select profile",
	"按配置名称重命名选中项":       "Rename the selected profile",
	"复制选中的配置":           "Duplicate selected profile",
	"上移选中的配置":           "Move selected profile up",
	"下移选中的配置":           "Move selected profile down",
	"刷新已保存的配置列表":        "Refresh saved profiles",
	"暂停或恢复选中订阅的批量刷新":    "Pause or resume batch updates for selected subscription",
	"打开选中订阅的官网":         "Open selected subscription website",
	"复制选中订阅的链接":         "Copy selected subscription URL",
	"用上方 URL 更新选中订阅的来源": "Replace selected subscription URL",
	"更新选中的订阅":           "Update selected subscription",
	"更新全部订阅":            "Update all subscriptions",
	"从列表移除选中的配置":        "Remove selected profile",
	"导出 YAML 的绝对路径":     "Absolute export path for YAML",
	"查看选中配置的内联节点":       "Show inline proxies in selected profile",
	"要替换或删除的内联节点名称":     "Inline proxy name to replace or delete",
	"从剪贴板 YAML 添加节点":    "Add proxy from clipboard YAML",
	"用剪贴板 YAML 替换节点":    "Replace proxy with clipboard YAML",
	"删除指定内联节点":          "Delete specified inline proxy",
	"导出选中的配置":           "Export selected profile",
	"复制选中配置的 YAML 到剪贴板": "Copy selected profile YAML to clipboard",
	"用剪贴板 YAML 更新选中的配置": "Replace selected profile with clipboard YAML",
	"将剪贴板 YAML 混入配置副本（递归合并映射，替换列表）": "Merge clipboard YAML into a profile copy (merge maps, replace lists)",
	"启动核心":       "Start core",
	"停止核心":       "Stop core",
	"重启核心":       "Restart core",
	"以 TUN 模式启动": "Start in TUN mode",
	"切换系统代理":     "Toggle system proxy",
	"规则模式":       "Rule mode",
	"全局模式":       "Global mode",
	"直连模式":       "Direct mode",
	"代理模式":       "Proxy mode",
	"切换模式或节点后断开相关连接":                                    "Close related connections after changing mode or proxy",
	"运行时 HTTP 端口（留空保留，0 关闭）":                            "HTTP port (blank to retain, 0 to disable)",
	"运行时 SOCKS 端口（留空保留，0 关闭）":                           "SOCKS port (blank to retain, 0 to disable)",
	"运行时混合端口（留空保留，0 关闭）":                                "Mixed port (blank to retain, 0 to disable)",
	"运行时允许局域网访问（true / false）":                          "Allow LAN access (true / false)",
	"应用 Mihomo 运行时端口与局域网设置":                             "Apply Mihomo ports and LAN settings",
	"运行时出站接口（auto 自动选择）":                                "Outbound interface (auto for automatic selection)",
	"应用运行时出站接口":                                         "Apply outbound interface",
	"查看运行中的 Mihomo 版本":                                  "Show running Mihomo version",
	"更新 Mihomo GEO 数据":                                  "Update Mihomo GEO data",
	"代理模式（rule / global / direct）":                      "Proxy mode (rule / global / direct)",
	"应用代理模式":                                            "Apply proxy mode",
	"策略组类型 select / url-test / fallback / load-balance": "Group type: select / url-test / fallback / load-balance",
	"策略组成员名称，以英文逗号分隔":                                   "Group members, separated by commas",
	"健康检查间隔（秒）":                                         "Health check interval (seconds)",
	"代理组名称":                                             "Proxy group name",
	"节点名称":                                              "Proxy name",
	"切换节点":                                              "Select proxy",
	"取消代理组固定选中":                                         "Clear fixed proxy selection",
	"按组名筛选":                                             "Filter by group name",
	"每行成员数（1–6）":                                        "Members per row (1–6)",
	"折叠所有组成员":                                           "Collapse all group members",
	"刷新代理组":                                             "Refresh proxy groups",
	"运行中的 Provider 名称":                                  "Running provider name",
	"查看节点 Provider":                                     "Show proxy providers",
	"更新指定节点 Provider":                                   "Update specified proxy provider",
	"查看规则 Provider":                                     "Show rule providers",
	"更新指定规则 Provider":                                   "Update specified rule provider",
	"可选测速 URL":                                          "Optional latency test URL",
	"在配置副本新增或替换同名策略组":                                   "Add or replace a proxy group in a profile copy",
	"测试指定节点延迟":                                          "Test specified proxy latency",
	"测速每个节点的超时（毫秒）":                                     "Latency timeout per proxy (milliseconds)",
	"批量测速并发数":                                           "Concurrent latency tests",
	"隐藏不可用节点":                                           "Hide unavailable proxies",
	"测试代理组成员延迟":                                         "Test latency of group members",
	"搜索活动连接（域名 / IP / 进程 / 规则）":                         "Search active connections (domain / IP / process / rule)",
	"连接排序（upload / download，留空使用核心顺序）":                  "Connection order (upload / download, blank for core order)",
	"连接列及顺序：id host rule process ip network chain upload download": "Connection columns and order: id host rule process ip network chain upload download",
	"每秒采样连接和流量（取消勾选即暂停）":                                           "Sample connections and traffic every second",
	"显示最近关闭的连接":                                                    "Show recently closed connections",
	"刷新连接概览":                                                       "Refresh connections overview",
	"清空已关闭记录":                                                      "Clear closed connection history",
	"连接 ID":                                                        "Connection ID",
	"查看指定连接的详情":                                                    "Show connection details",
	"分流类型 DOMAIN / DOMAIN-SUFFIX / IP-CIDR / PROCESS-NAME / GEOIP / GEOSITE 等": "Rule type: DOMAIN / DOMAIN-SUFFIX / IP-CIDR / PROCESS-NAME / GEOIP / GEOSITE",
	"从指定连接提取条件":                                   "Extract rule condition from connection",
	"条件值（域名、IP、进程或规则集名称）":                         "Condition (domain, IP, process or ruleset name)",
	"目标策略 DIRECT / REJECT / 代理组名称":                "Target policy: DIRECT / REJECT / proxy group name",
	"规则序号，插入时留空置顶":                                "Rule number (blank to insert at top)",
	"预览从指定序号开始的 50 条规则":                           "Preview 50 rules from the specified number",
	"插入规则并生成副本":                                   "Insert rule into a profile copy",
	"替换规则并生成副本":                                   "Replace rule in a profile copy",
	"上移规则并生成副本":                                   "Move rule up in a profile copy",
	"下移规则并生成副本":                                   "Move rule down in a profile copy",
	"删除规则并生成副本":                                   "Delete rule from a profile copy",
	"关闭指定连接":                                      "Close specified connection",
	"关闭全部连接":                                      "Close all connections",
	"本地任务 JavaScript 文件路径":                        "Local task JavaScript file path",
	"运行 JavaScript 任务":                            "Run JavaScript task",
	"六段 Cron（秒 分 时 日 月 星期）":                       "Six-field cron (second minute hour day month weekday)",
	"添加 JavaScript 计划任务":                          "Add scheduled JavaScript task",
	"定时更新全部订阅":                                    "Schedule updates for all subscriptions",
	"定时更新全部启用的规则集":                                "Schedule updates for enabled rulesets",
	"刷新计划任务和最近结果":                                 "Refresh scheduled tasks and recent results",
	"计划任务编号":                                      "Scheduled task number",
	"立即运行指定计划任务":                                  "Run specified scheduled task now",
	"更新指定任务的脚本和 Cron":                             "Update task script and cron",
	"上移计划任务":                                      "Move scheduled task up",
	"下移计划任务":                                      "Move scheduled task down",
	"切换计划任务启用状态":                                  "Toggle scheduled task",
	"删除计划任务":                                      "Delete scheduled task",
	"规则集中心搜索":                                     "Search ruleset catalog",
	"更新规则集中心索引":                                   "Update ruleset catalog",
	"搜索已缓存的规则集中心索引":                               "Search cached ruleset catalog",
	"要导入的中心条目，例如 geosite:cn":                      "Catalog item to import, such as geosite:cn",
	"按下方规则格式导入中心条目":                               "Import catalog item using selected format",
	"规则集名称":                                       "Ruleset name",
	"规则集本地路径或 URL":                                "Ruleset file path or URL",
	"规则行为（domain / ipcidr / classical）":           "Rule behavior (domain / ipcidr / classical)",
	"规则格式（yaml / mrs）":                            "Ruleset format (yaml / mrs)",
	"新增规则集并下载":                                    "Add and download ruleset",
	"编辑同名规则集并下载":                                  "Edit and download named ruleset",
	"刷新规则集列表":                                     "Refresh rulesets",
	"按名称更新规则集":                                    "Update ruleset by name",
	"更新全部启用的规则集":                                  "Update enabled rulesets",
	"下移指定规则集":                                     "Move ruleset down",
	"上移指定规则集":                                     "Move ruleset up",
	"切换指定规则集的启用状态":                                "Toggle ruleset",
	"移除指定规则集":                                     "Remove ruleset",
	"预览已下载的规则集":                                   "Preview downloaded ruleset",
	"规则集的目标策略":                                    "Ruleset target policy",
	"用规则集生成配置副本":                                  "Create profile copy using ruleset",
	"插件 JavaScript 路径或 URL":                       "Plugin JavaScript file path or URL",
	"插件中心 HTTPS 索引地址":                             "Plugin catalog HTTPS URL",
	"更新指定插件源":                                     "Update plugin catalog source",
	"在所选插件源搜索名称、标签或 ID":                           "Search plugin source by name, tag or ID",
	"搜索已缓存的插件索引":                                  "Search cached plugin catalog",
	"要安装的插件中心条目 ID":                               "Plugin catalog item ID to install",
	"从所选插件源安装 JavaScript 插件":                      "Install JavaScript plugin from selected catalog",
	"可选插件名称":                                      "Optional plugin name",
	"安装 JavaScript 插件":                            "Install JavaScript plugin",
	"刷新插件列表":                                      "Refresh plugins",
	"插件编号":                                        "Plugin number",
	"自动触发器（onGenerate / onSubscribe，以空格分隔）":       "Automatic hooks (onGenerate / onSubscribe, separated by spaces)",
	"保存指定插件的自动触发器":                                "Save plugin hooks",
	"切换插件启用状态":                                    "Toggle plugin",
	"卸载插件":                                        "Uninstall plugin",
	"按编号更新插件":                                     "Update plugin by number",
	"更新全部已登记来源的插件":                                "Update plugins with registered sources",
	"为指定插件添加 onTask 计划":                           "Schedule plugin onTask",
	"手动触发插件 onRun":                                "Run plugin onRun",
	"用选中的配置重启 Windows 核心":                         "Restart Windows core with selected profile",
	"运行时 Windows TUN 网卡名称":                        "Windows TUN adapter name",
	"运行时 Windows TUN 堆栈（system / gvisor / mixed）": "Windows TUN stack (system / gvisor / mixed)",
	"应用运行时 Windows TUN 设置":                        "Apply Windows TUN settings",
	"以 Windows TUN 模式启动":                          "Start Windows TUN",
	"用 Mihomo 校验选中的配置":                            "Validate selected profile with Mihomo",
	"启动核心时启用 Windows 系统代理":                        "Enable Windows system proxy when core starts",
	"打开 Stillwind 时启动选中的核心配置":                     "Start selected core profile when Stillwind opens",
	"自动启动时启用 Windows TUN":                         "Enable Windows TUN on automatic startup",
	"选中配置变更或规则集更新后重启运行中的 Windows 核心":              "Restart running Windows core after profile or ruleset changes",
	"退出后保留 Windows 核心（恢复系统代理，需自行结束进程）":          "Keep Windows core after exit (restore system proxy; stop the process manually)",
	"保存 Windows 连接启动设置":                         "Save Windows startup settings",
	"系统代理端口（http / socks / mixed，留空自动）":         "System proxy port (http / socks / mixed, blank for automatic)",
	"系统代理绕过地址（分号分隔，留空沿用系统设置）":                   "System proxy bypass list (semicolon-separated, blank to retain system setting)",
	"启用 Windows 系统代理":                           "Enable Windows system proxy",
	"恢复 Windows 系统代理":                           "Restore Windows system proxy",
	"核心日志关键字（留空显示全部）":                           "Core log keyword (blank to show all)",
	"日志级别（debug / info / warning / error，留空全部）": "Log level (debug / info / warning / error, blank for all)",
	"实时刷新日志":                                    "Refresh logs live",
	"刷新核心日志":                                    "Refresh core logs",
	"复制显示的日志":                                   "Copy displayed logs",
	"清空核心日志":                                    "Clear core logs",
	"应用包名，用空格或英文逗号分隔":                           "App package names, separated by spaces or commas",
	"生成仅允许这些应用的配置副本":                            "Create profile allowing only these apps",
	"生成排除这些应用的配置副本":                             "Create profile excluding these apps",
	"生成清除应用名单的配置副本":                             "Create profile without app restrictions",
	"用选中的配置重启 Android VPN":                      "Restart Android VPN with selected profile",
	"打开系统 VPN 设置（始终开启）":                         "Open system VPN settings (always-on)",
	"切换 Android 开机自动连接":                         "Toggle Android connection at boot",
	"检查 Android VPN 配置":                         "Check Android VPN profile",
	"请求 Android VPN 授权":                         "Request Android VPN permission",
	"显示 / 隐藏 Stillwind":                         "Show / hide Stillwind",
	"切换全屏":                                      "Toggle fullscreen",
	"退出 Stillwind":                              "Quit Stillwind",
	"打开数据目录":                                    "Open data directory",
	"原生设置 JSON":                                 "Native settings JSON",
	"保存原生设置":                                    "Save native settings",
	"保存原生设置并重启":                                 "Save native settings and restart",
	"第三方语言包 JSON 路径":                            "Third-party language pack JSON path",
	"安装语言包":                                     "Install language pack",
	"语言代码":                                      "Language code",
	"卸载语言包":                                     "Uninstall language pack",
	"刷新语言列表":                                    "Refresh languages",
	"桌面设置 JSON":                                 "Desktop settings JSON",
	"保存桌面设置":                                    "Save desktop settings",
	"启用开机自启":                                    "Enable launch at login",
	"关闭开机自启":                                    "Disable launch at login",
	"以管理员身份重新启动":                                "Restart as administrator",
}

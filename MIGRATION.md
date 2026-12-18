# 移植进度

源项目：GUI.for.Clash；目标：Windows 10+、Android 12+。排除快速开始向导、滚动发行插件和分享到独立 ClashMetaForAndroid 的功能。Sub-Store 通过浏览器打开。

本文件描述当前源码覆盖，不能替代构建或实机验收。

| 原始范围 | 当前实现与入口 |
|---|---|
| A 连接与生命周期 | Windows Mihomo、系统代理和 TUN；Android VPN、socket protect、应用名单、磁贴、开机连接；连接行为和运行时参数 |
| B 控制器与日志 | 代理组、选点、测速、流量和资源、连接详情/历史、过滤排序、日志、创建分流规则 |
| C 配置 | 完整 YAML、多配置与副本编辑、剪贴板、导出、通用字段/策略组/规则编辑、混入、onGenerate、旧数据预览迁移 |
| D 订阅与节点 | 来源和请求选项、单项/批量刷新、用量、节点编辑、onSubscribe、分享链接和 Base64 转换、Provider、Android及启动参数深链接 |
| E 规则集 | 本地/远程/内联、YAML/MRS、预览、编辑、排序、更新、插入配置和规则集中心 |
| F 计划任务 | 六段 Cron、脚本/插件、订阅/规则集刷新、启停编辑排序、执行记录；迁移后重载调度器 |
| G 插件 | 插件中心与 SHA-256、生命周期/设置、持久 JS、HTTP/文件/解压/进程/网络/服务器/计时器、原生声明式交互与托盘菜单接口 |
| H 独立工具 | 终端代理、UWP 回环、Sub-Store、分享链接转换、节点编辑与测速 |
| I 桌面与设置 | 托盘、快捷键、自启动、权限、窗口记忆/全屏/置顶/防截屏、系统 DNS 租约、外观/语言包/请求设置、数据位置和备份恢复 |
| J 更新与分发 | 核心稳定/Alpha、CPU等级、参数、校验与回滚；应用版本/下载/Windows替换/Android安装器；双端 Actions 与标签 Release |

仍需单独验收的兼容边界：外部 JS 模块、Vue/DOM 自带界面、旧版专用组件与菜单的全部行为，以及所有第三方插件的 API 使用。当前原生表单、通用 YAML 字段编辑与源项目的专用编辑器不完全等价，不能据此宣称 A–J 全量移植已完成。

当前 Android APK 使用测试签名；固定正式签名和跨构建升级尚未验证。未扩展至 macOS、Linux、其他 Windows 架构或 Android ABI。

本轮验证：WASM go/format、Go 语法解析、定向差异检查、Windows DNS 脚本解析和独立源码审查。本机未编译、未运行 Go 测试或实机测试。本轮双端 Actions 结果待推送后按提交 SHA 记录。

最近已验证的历史构建是 `72b4525da06882c2385c78ccd665a5c4f359a61c`：[Windows x64 与 Android ARM64](https://github.com/ked33/Stillwind/actions/runs/50231839945)。它不包含本轮新增实现。

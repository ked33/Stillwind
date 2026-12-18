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

本轮新增源码：本地/HTTPS ESM、动态 import、MMDB 与常用 Bridge/Stores；官方 Vue 3.5.44 原生 renderer、HTML 净化、菜单和托盘事件；专用配置编辑器和分区导航；指定资源任务、ID/顺序/引用缓存迁移；Android 应用选择黑白名单、网络/DNS跟随、通知流量、受控恢复、VPN选项、熄屏降频和系统文件选择器。仍需通过本轮 CI 与设备验收确认，浏览器 CSS/Canvas/WebView 能力属于原生平台差异。

Android 固定 RSA-4096 签名已私有保存并配置到 GitHub Secrets，仓库仅保留证书指纹。CI 生成正式 APK、独立 `.smoke` 包、仪器测试包和同签名更高 versionCode 升级包；跨构建升级及真实 VPN 流量待本轮设备验收。未扩展至 macOS、Linux、其他 Windows 架构或 Android ABI。

本轮验证：WASM go/format、Go 语法解析、定向差异检查、Windows DNS 脚本解析和独立源码审查。本机未编译、未运行 Go 测试或实机测试。

当前已验证的源码提交为 `5599f18389c0fb69db60b7bc12fbb573d0426f1c`：[Windows x64 与 Android ARM64 构建及下载](https://github.com/ked33/Stillwind/actions/runs/50268306263)。两端服务测试、Windows 应用编译和核心打包、Android VPN 描述符测试、原生库编译与 APK 打包均通过；两份产物已上传。

本轮状态：代码已集成；Go/Java/PowerShell/Python 语法及工作流静态检查通过，本机未编译。Android 真机已连接（Android 12、API 31、ARM64），签名构建和新包实机验收尚未执行。Windows 旧版隔离空数据基线采样为工作集约 81.5 MiB、私有内存约 100.8 MiB，仅用于与相同场景新版本比较，不代表长期内存性能结论。

首次构建 `50264999445` 的唯一失败是插件测试按原始文本匹配 emoji；改为解析 YAML 后验证节点名称和协议，兼容合法的 Unicode 转义形式，保留命名导出与 Hook 元数据的验收。

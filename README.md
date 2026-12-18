# Stillwind

Stillwind（静风）是 GUI.for.Clash 的原生重构工程。界面使用 NSGo，代理核心采用 MetaCubeX/mihomo，目标平台为 Windows 10+ 和 Android 12+。源码以 GPL-3.0 发布。

Windows 便携包包含 Stillwind 和 Mihomo。应用支持完整 YAML、本地文件、剪贴板、HTTP(S) 订阅和常用分享链接，提供多配置管理、配置副本编辑、规则集、插件、六段 Cron 计划任务、代理组控制、测速、连接和日志。对本地配置，核心以配置所在目录解析相对引用。

Android 包内嵌 Mihomo，通过原生 VpnService 接管流量；提供 VPN 授权、前台服务、应用允许/排除名单、快捷磁贴、开机连接和系统 VPN 设置入口。Windows 支持系统代理、管理员 TUN、托盘、开机启动、快捷键、窗口行为和系统 DNS 租约。系统代理与 DNS 恢复会核对当前值，避免覆盖用户后来修改的设置。

JavaScript 插件支持裸函数、命名导出、export default 工厂和本地/HTTPS ESM 模块；包含动态导入、JSON/TypeScript、MMDB、Bridge/Stores 兼容、配置/订阅处理、生命周期、持久上下文、设置、菜单、HTTP、文件、进程、计时器和本地服务器。原生交互支持 Plugins.ShowNativeUI 表单及锁定官方 Vue 的模板、响应式数据和常用组件；浏览器 CSS/Canvas/WebView 功能需要原生适配。插件停用、更新、卸载及退出时清理资源。任务的异步工作应显式 await。

外观和下载设置可选择系统/浅色/深色、主辅色、字体、中英文、第三方 JSON 语言包、全局代理、UA 和 GitHub 下载镜像。语言切换后重新打开应用，使静态文案生效。Sub-Store 菜单通过系统浏览器打开上游前端。

旧 GUI.for.Clash 数据先预览再导入，保留源 YAML 和相对引用，并报告未能映射的项目。迁入的插件和任务默认停用。备份先解压到独立目录，再显式应用；源文件在 Stillwind 数据目录之外时，恢复仍依赖这些文件。

数据默认保存在系统应用配置目录。Windows 可用 --data-dir 指定绝对路径，或在可执行文件旁创建 .portable 文件，将数据放到同目录的 data 文件夹。应用提供数据目录打开入口。

核心管理支持稳定版/Alpha、Windows x64 CPU 等级、SHA-256 校验、停止后更新和回滚。应用更新读取正式 GitHub Release：Windows 退出后由助手替换完整包，Android 使用系统安装器。Android 固定私有签名已配置；构建同时产生正式包及独立的 .smoke 验收包，升级验收不覆盖正式应用数据。正式 Release 尚未发布时，版本检查提示使用 Actions。

Android 应用名单提供搜索、系统应用过滤、排序和批量选择；允许/排除模式可独立覆盖订阅中的名单。网络切换、DNS跟随、流量通知、受控后台恢复、私网绕过、IPv6、系统HTTP代理、熄屏降频及系统文件导入导出可在 Android 分区配置。

[GitHub Actions 构建与下载](https://github.com/ked33/Stillwind/actions/workflows/build.yml)。工作流测试服务模块，再编译 Windows x64 和 Android ARM64；版本标签可将通过构建的包发布到 Release。开发验证遵守本机不编译的约束，CI 与实机验收分别记录在 [移植进度](MIGRATION.md)。

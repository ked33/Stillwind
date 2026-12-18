# Stillwind

Stillwind（静风）是 GUI.for.Clash 的原生重构工程。界面使用 NSGo，代理核心采用 MetaCubeX/mihomo，目标平台为 Windows 10+ 和 Android 12+。源码以 GPL-3.0 发布。

Windows 便携包包含 Stillwind 和 Mihomo。应用支持完整 YAML、本地文件、剪贴板、HTTP(S) 订阅和常用分享链接，提供多配置管理、配置副本编辑、规则集、插件、六段 Cron 计划任务、代理组控制、测速、连接和日志。对本地配置，核心以配置所在目录解析相对引用。

Android 包内嵌 Mihomo，通过原生 VpnService 接管流量；提供 VPN 授权、前台服务、应用允许/排除名单、快捷磁贴、开机连接和系统 VPN 设置入口。Windows 支持系统代理、管理员 TUN、托盘、开机启动、快捷键、窗口行为和系统 DNS 租约。系统代理与 DNS 恢复会核对当前值，避免覆盖用户后来修改的设置。

JavaScript 插件支持裸函数、命名导出及自包含 export default 工厂，包含配置/订阅处理、应用与核心事件、持久上下文、设置、菜单、HTTP、上传下载、文件、解压、TCP/UDP、命令、后台计时器和本地 HTTP 服务。原生交互通过 Plugins.ShowNativeUI 声明表单。外部模块导入和 Vue/DOM 组件需要适配；宿主在插件停用、更新、卸载和应用退出时清理资源。任务脚本的异步工作应显式 await。

外观和下载设置可选择系统/浅色/深色、主辅色、字体、中英文、第三方 JSON 语言包、全局代理、UA 和 GitHub 下载镜像。语言切换后重新打开应用，使静态文案生效。Sub-Store 菜单通过系统浏览器打开上游前端。

旧 GUI.for.Clash 数据先预览再导入，保留源 YAML 和相对引用，并报告未能映射的项目。迁入的插件和任务默认停用。备份先解压到独立目录，再显式应用；源文件在 Stillwind 数据目录之外时，恢复仍依赖这些文件。

数据默认保存在系统应用配置目录。Windows 可用 --data-dir 指定绝对路径，或在可执行文件旁创建 .portable 文件，将数据放到同目录的 data 文件夹。应用提供数据目录打开入口。

核心管理支持稳定版/Alpha、Windows x64 CPU 等级、SHA-256 校验、停止后更新和回滚。应用更新读取正式 GitHub Release：Windows 下载后退出并由助手替换完整包，Android 交给系统安装器。正式 Release 尚未发布时，版本检查会提示使用 Actions。当前 Android 构建为测试 APK；跨构建升级需要相同签名，正式签名尚未配置。

[GitHub Actions 构建与下载](https://github.com/ked33/Stillwind/actions/workflows/build.yml)。工作流测试服务模块，再编译 Windows x64 和 Android ARM64；版本标签可将通过构建的包发布到 Release。开发验证遵守本机不编译的约束，CI 与实机验收分别记录在 [移植进度](MIGRATION.md)。

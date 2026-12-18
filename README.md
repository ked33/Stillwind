# Stillwind

Stillwind（静风）是 GUI.for.Clash 的原生重构工程。界面使用 NSGo，代理核心采用 MetaCubeX/mihomo。优先支持 Windows 10+ 和 Android 12+。

Windows 当前支持通过文件路径或订阅 URL 导入完整 Mihomo YAML，并校验、启动和停止随包提供的核心。对本地配置，核心以配置所在目录解析相对路径。订阅配置下载到应用数据目录，引用本地文件的订阅需要自行提供这些文件。Android 当前提供原生界面及配置导入入口，设备流量接管需要后续接入 VpnService。Sub-Store 菜单通过系统浏览器打开上游前端。

导入配置时可以填写本地 JavaScript 文件路径。脚本定义 `onGenerate(config)` 并返回配置对象，支持在本次执行中完成的 Promise。脚本通过普通 JavaScript 操作配置对象，当前宿主只提供 JavaScript 内建对象。由本地 YAML 生成的文件保存在原目录，供 Mihomo 解析相对引用。

Windows 核心启动后，可通过配置中的本机 HTTP 控制器查询代理组、切换节点和设置代理模式。请在配置中指定 `external-controller: 127.0.0.1:9090`，Stillwind 会读取同一配置中的 `secret`。

在 GitHub Actions 的对应构建记录下载产物。Windows 请解压整个便携包后运行 Stillwind。Android APK 供测试使用。

源码以 GPL-3.0 发布。

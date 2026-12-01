# FanqieTXT

<img src="scripts/volume-icon.png" alt="FanqieTXT 应用图标" width="128">

在 Apple 芯片 Mac 上读取番茄小说目录，将可取得的章节保存为 UTF-8 TXT。支持全书、指定章节范围、停止和续传。

## 安装和使用

1. 在 [GitHub Releases](https://github.com/yunnre060214-sudo/FanqieTXT/releases/latest) 下载 Apple Silicon DMG，打开后把 FanqieTXT 拖进「应用程序」。也可以下载 ZIP 并解压。系统要求 macOS 13 或更新版本。
2. 默认浏览器会打开本地页面。粘贴番茄小说官网作品或章节长链接，加载目录并选择章节范围及正文来源。
3. 下方的「退出程序」会停止下载，并回收本程序启动的独立 Chrome。关闭页面约五分钟后，进程也会自行退出。已缓存章节可以续传。
4. 启动后会检查 GitHub 正式发布。也可以点击「检查更新」，从发布页下载并替换旧应用。

安装包使用临时代码签名，尚未经过 Apple 公证。如 macOS 提示无法验证开发者，可查阅 [Apple 的官方说明](https://support.apple.com/zh-cn/102445)，或按下文从源码构建。发布页提供 ZIP 和 DMG 各自的 SHA256 校验文件，可用 `shasum -a 256 -c 校验文件名` 核对完整性。

## 正文来源和本地数据

- 公开网页直接读取番茄官网。独立 Chrome 模式使用与日常 Chrome 分开的资料目录，只获取当前账号可以阅读的网页正文。该模式需要安装 Google Chrome。
- OIAPI 接收书籍编号和章节序号。道友接口接收章节编号及用户输入的 API 密钥。两个模式仅在选择相应来源时调用。密钥保留在下载任务内存中，不写入磁盘。
- 章节缓存位于 `~/Library/Caches/FanqieTXT/v1`。Chrome 登录资料位于 `~/Library/Application Support/FanqieTXT/Chrome`。删除前先退出程序及其独立 Chrome。
- 请使用本人有权访问和导出的内容。服务端限流、阅读权限及来源可用性会影响可收录章节。

## 从源码构建

在 Apple 芯片 Mac 上安装 Go 1.27.4 或更新补丁版本，然后在仓库根目录执行：

```bash
go test -mod=vendor -race ./...
bash scripts/package-macos.sh
```

打包结果位于 `dist/`。构建使用仓库内的 Go 模块副本。提交主分支上的 `VERSION` 变更后，GitHub Actions 会测试、交叉编译、签名并发布对应版本。也可手动选择 macOS 构建机执行原生构建。

既有组件的授权说明见 [licenses](licenses)。

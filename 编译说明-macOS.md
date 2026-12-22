# macOS 编译说明

本文档说明如何在 macOS 上编译、运行、以及分发本项目。

> 代码本身是跨平台的（Windows / macOS 共用同一套源码），差异部分在
> `platform_windows.go` / `platform_darwin.go` / `platform_other.go` 三个文件里，
> 用 `//go:build` 标记区分。**编译时必须编译整个包（`go build .`）**，
> 不能把 `.go` 文件一个个列在命令行上——那样 Go 会忽略 `//go:build` 约束，
> 三个平台文件会同时参与编译，直接报“重复定义”。

---

## 1. 需要先装什么

| 依赖 | 用途 | 安装方式 |
| --- | --- | --- |
| **Xcode 命令行工具** | 提供 clang。Fyne 的图形驱动依赖 cgo，没有 clang 编译不了 | 终端执行 `xcode-select --install` |
| **Go 1.24+** | 编译语言 | 从 <https://go.dev/dl/> 下载 macOS 安装包（Apple 芯片选 arm64，Intel 选 amd64） |
| **Git**（可选） | 拉取代码 | 装 Xcode 命令行工具时会自带 |

检查是否装好：

```bash
xcode-select -p      # 应该输出 /Applications/Xcode.app/Contents/Developer 或 CommandLineTools 路径
go version           # 应该输出 go1.24.x darwin/arm64 之类
```

项目本身不依赖 Homebrew，也不需要另外安装 ffmpeg —— macOS 版的
`ffmpeg` / `ffprobe` 已经按架构分开放好：`darwin/x86_64/ffmpeg/`、`darwin/arm64/ffmpeg/`，
`build.sh` 会按目标架构自动挑对应那份复制进 `.app`。

> **网络**：第一次编译时 Go 需要下载依赖模块（fyne、draw2d、gonum 等），需要能访问
> `proxy.golang.org`。国内网络可以先设置镜像：
> `go env -w GOPROXY=https://goproxy.cn,direct`

---

## 2. 编译

```bash
cd rotaeno-video-editor
chmod +x build.sh      # 如果是从 Windows 拷过来的压缩包，需要补上可执行权限
./build.sh             # 编译当前机器架构并打包
```

脚本做的事：

1. 检查 `go`、`xcode-select`、`clang`；
2. `CGO_ENABLED=1 GOOS=darwin GOARCH=<架构> go build -trimpath -ldflags '-s -w'` 编译出可执行文件；
3. 组装成 `Rotaeno视频编辑器.app`（写 `Info.plist`，把 ffmpeg 放进 `Contents/MacOS/ffmpeg/`）；
4. 用 ad-hoc 签名（`codesign --sign -`），避免 Gatekeeper 直接拦下；
5. 用 `ditto` 打包成 zip。

可选参数：

```bash
./build.sh --arch=both     # 同时出 arm64 和 x86_64 两个包（在任一 Mac 上都能交叉编译另一种架构）
./build.sh --arch=arm64    # 只出 Apple 芯片版
./build.sh --arch=x86_64   # 只出 Intel 版
./build.sh --no-ffmpeg     # 只编译，不复制 ffmpeg、不打包
./build.sh --no-zip        # 编译并组装 .app，但不生成 zip（调试时快一点）
./build.sh --help          # 查看用法
```

产物：

```
build/
├── macos-arm64/Rotaeno视频编辑器.app
├── macos-amd64/Rotaeno视频编辑器.app
├── Rotaeno视频编辑器-macOS-arm64-v<版本>.zip            ← 完整版（带 ffmpeg/ffprobe），发给 Apple 芯片用户
├── Rotaeno视频编辑器-macOS-arm64-v<版本>-noffmpeg.zip   ← 精简版（不带 ffmpeg 工具）
├── Rotaeno视频编辑器-macOS-x86_64-v<版本>.zip           ← 完整版，发给 Intel 用户
└── Rotaeno视频编辑器-macOS-x86_64-v<版本>-noffmpeg.zip  ← 精简版
```

（不加 `--arch` 时只出当前机器架构那一个。）

`.app` 内部结构：

```
Rotaeno视频编辑器.app/
└── Contents/
    ├── Info.plist
    ├── MacOS/
    │   ├── Rotaeno视频编辑器          ← 编译出来的二进制
    │   └── ffmpeg/{ffmpeg,ffprobe}   ← 程序会优先找同级的 ffmpeg 目录
    └── Resources/
```

---

## 3. 编译好之后怎么运行

### 3.1 正常情况

```bash
open build/macos-arm64/Rotaeno视频编辑器.app      # Apple 芯片
open build/macos-amd64/Rotaeno视频编辑器.app      # Intel
```

也可以在访达里双击对应目录下的 `.app`。

### 3.2 想看日志 / 排查启动问题

```bash
build/macos-arm64/Rotaeno视频编辑器.app/Contents/MacOS/Rotaeno视频编辑器
```

这样能直接在终端里看到输出；启动失败时程序也会弹一个系统对话框，
并在 `~/Library/Application Support/Rotaeno视频编辑器/启动失败.txt` 写下原因。

### 3.3 第一次打开被系统拦下

从网上下载的 zip 解开后，macOS 会给 `.app` 打上“隔离”标记，双击会被拦下：

* macOS 14 及更早：在 `.app` 上**右键 → 打开 → 再点“打开”**（只需一次）；
* macOS 15 及更新：双击被拦后，打开**系统设置 → 隐私与安全性**，
  在页面下方找到“…已被阻止”的提示，点**仍要打开**；
* 想一次性去掉隔离标记，终端执行：

  ```bash
  xattr -dr com.apple.quarantine "build/macos-arm64/Rotaeno视频编辑器.app"
  ```

这不是程序有问题，而是没有 Apple 开发者账号做正式签名（公证 notarization）。

### 3.4 程序把文件写到哪里

| 内容 | 位置 |
| --- | --- |
| 配置文件 | `~/Library/Application Support/Rotaeno视频编辑器/config.json` |
| 日志 | 同目录下的 `rotaeno_editer.log` |
| 启动失败说明 | 同目录下的 `启动失败.txt` |

> macOS 版**故意不把配置写在 .app 内部**：`.app` 是被签名的，
> 往里写文件会破坏签名，下次启动可能被系统拒绝。所以配置放到了用户目录。
> 想恢复默认参数，退出程序后删掉 `config.json` 即可。

---

## 4. 运行时依赖（发给别人时要注意）

编译出来的可执行文件只链接系统框架（Cocoa / OpenGL / 系统 C 库），
**不需要**用户安装 Go、Xcode、.NET、Python、Java、Homebrew 或 ffmpeg。

| 项目 | 说明 |
| --- | --- |
| 系统版本 | macOS 11+（`Info.plist` 里写的是 `LSMinimumSystemVersion 11.0`） |
| 图形 | OpenGL 2.1（Fyne 的要求）。macOS 上 OpenGL 虽然被标记为废弃，但系统一直提供 3.2 兼容实现，**正常情况下都能用**；虚拟机和远程登录环境可能不可用 |
| 中文字体 | 系统自带苹方（`/System/Library/Fonts/PingFang.ttc`）。Fyne 只能解析单字体文件，而苹方是 `.ttc` 集合，所以程序启动时会**自动把集合里的第一个字体抽出来**（见 `theme.go` 的 `extractTTFFace`）。实在找不到字体时会弹窗提示，可以把任意中文 `.ttf` 改名为 `font.ttf` 放进 `Contents/MacOS/` |
| ffmpeg | 已随 `.app` 打包，**按架构各带一份**：arm64 包带 `darwin/arm64/ffmpeg/`，x86_64 包带 `darwin/x86_64/ffmpeg/`。打包脚本会检查架构，不一致时警告 |

### 4.1 ffmpeg 的架构问题

仓库里按架构分开放，`build.sh` 按目标架构自动选：

| 目标架构 | 取哪个目录 | 说明 |
| --- | --- | --- |
| `--arch=arm64` | `darwin/arm64/ffmpeg/` | arm64 原生（静态编译，只依赖系统库），最低 macOS 12 |
| `--arch=x86_64` | `darwin/x86_64/ffmpeg/` | x86_64（静态编译），最低 macOS 10.9 |

选择逻辑（`ffmpeg_dir_for`）的完整优先级：

1. `darwin/<架构>/ffmpeg/`（现在的做法，架构名是 `x86_64` / `arm64`，和 Mach-O 里一致）；
2. `darwin/ffmpeg-<GOARCH>/`（早期预留的写法，目录名是 `amd64` / `arm64`）；
3. `darwin/ffmpeg/`（老版本共用的目录，只有一个架构）。

> **为什么必须分架构**：Apple 芯片上跑 Intel 版 ffmpeg 需要系统装 Rosetta 2，
> 没装的话打开程序就会弹窗 `无法运行 ffmpeg（尝试的路径：…/Contents/MacOS/ffmpeg/ffmpeg）`
> —— 之前就是因为 arm64 包里也是 Intel 版 ffmpeg，iMac 用户踩到了这个坑。
> 现在 arm64 包里带的是原生 arm64 版，用户不需要装任何额外东西。

> **Apple 芯片只认“有签名”的二进制**：没签名的 arm64 程序会被系统直接杀掉。
> `build.sh` 复制完会用 `codesign --force --sign -` 把包内的 ffmpeg/ffprobe 单独签一遍 ad-hoc。

如果以后想两个包共用一份，也可以合成通用二进制放进 `darwin/<架构>/ffmpeg/`：

```bash
lipo -create darwin/x86_64/ffmpeg/ffmpeg darwin/arm64/ffmpeg/ffmpeg -output darwin/universal-ffmpeg
```

---

## 5. 两个平台的差异一览

| 项目 | Windows | macOS |
| --- | --- | --- |
| 编译脚本 | `build.bat`（纯 ASCII 启动器）+ `build.ps1` | `build.sh` |
| 产物 | `build\windows\Rotaeno视频编辑器\*.exe` + zip | `build/macos-<架构>/Rotaeno视频编辑器.app` + zip |
| 自动构建 | GitHub Actions（windows-latest，原生编译） | GitHub Actions（macos-latest） |
| 隐藏子进程窗口 | `SysProcAttr{HideWindow: true}` | 不需要（`platform_darwin.go` 里是空实现） |
| 启动失败提示 | `MessageBoxW`（user32.dll） | `osascript -e 'display dialog …'` |
| 配置文件位置 | exe 旁边的 `config.json` | `~/Library/Application Support/…/config.json` |
| 中文字体来源 | `C:\Windows\Fonts`（等线 / 黑体 / 微软雅黑 …） | `/System/Library/Fonts`（苹方 / 宋体 …，均为 `.ttc`） |
| ffmpeg 存放 | `ffmpeg\ffmpeg.exe` | `.app/Contents/MacOS/ffmpeg/ffmpeg` |
| 签名 / 拦截 | SmartScreen（“已保护你的电脑”） | Gatekeeper（“无法验证开发者”） |

> 自动化编译（GitHub Actions）的说明见 [编译说明-流水线.md](编译说明-流水线.md)。
> Windows 和 macOS 都在 GitHub Actions 上打包：Windows 用 windows-latest 原生编译，
> macOS 用 macos-latest 交叉编译 arm64 / x86_64。两个平台都会出「完整版（带 ffmpeg/ffprobe）」
> 和「精简版（-noffmpeg，不带 ffmpeg 工具）」两种包。原来的 Gitee Go 流水线已删除。

---

## 6. 常见问题

**Q：`./build.sh: Permission denied`？**
A：脚本没有可执行权限（从 Windows 拷过来会丢）。执行 `chmod +x build.sh`。

**Q：编译报 `build constraints exclude all Go files ... go-gl/gl`？**
A：说明 cgo 没启用或没有 clang。确认 `xcode-select -p` 有输出，并且
`CGO_ENABLED=1`（`build.sh` 里已经显式设置）。另外**不要在 Windows 上交叉编译 macOS 版**，
cgo + OpenGL 必须在本机编译。

**Q：编译报 “重复定义 hideCommandWindow”？**
A：编译命令变成了把 `.go` 文件逐个列出来，Go 会忽略 `//go:build` 约束。
改成编译整个包：`go build .`。

**Q：程序起来后界面中文是方块？**
A：说明系统里没找到可用中文字体（正常 macOS 一定有苹方）。
可以放一个 `.ttf` 中文字体到 `Contents/MacOS/font.ttf` 再启动；
日志里会有一行“界面字体使用 …”告诉你实际用的是哪个文件。

**Q：`codesign` 报 `resource fork, Finder information, or similar detritus not allowed`？**
A：目录里有 `._*` 之类的附加属性文件。执行
`xattr -cr build/Rotaeno视频编辑器.app` 清掉再重新 `./build.sh`。

**Q：想做个 DMG 分发？**
A：先用 `./build.sh --no-zip` 生成 `.app`，再
`hdiutil create -volname "Rotaeno视频编辑器" -srcfolder build/Rotaeno视频编辑器.app -ov -format UDZO build/Rotaeno.dmg`。
DMG 里如果只放 `.app`，用户拖进“应用程序”即可。

#!/bin/bash
# Rotaeno 视频编辑器 —— macOS 编译 / 打包脚本
#
# 和 Windows 版的 build.bat + build.ps1 对应：一条命令完成
#   编译 exe → 组装 .app 包 → 复制 ffmpeg → 复制使用说明 → 生成 zip
#
# 用法（在项目目录下执行）：
#   ./build.sh                编译 + 打包 .app + 复制 ffmpeg + 生成 zip
#   ./build.sh --no-ffmpeg    只编译，不复制 ffmpeg（也不生成 zip）
#   ./build.sh --no-zip       编译并组装 .app，但不生成 zip（调试时快一点）
#
# 依赖：
#   - Xcode 命令行工具（clang / codesign / ditto）：xcode-select --install
#   - Go 1.24 或更新：https://go.dev/dl/
#   - 项目里的 darwin/ffmpeg/ 目录（已提供 ffmpeg / ffprobe）
set -euo pipefail

# 发布版本号，只影响 zip 的文件名
VERSION="1.0.0"

APP_NAME="Rotaeno视频编辑器"
BUNDLE_ID="piajipon.rotaeno_editer"
ROOT="$(cd "$(dirname "$0")" && pwd)"
BUILD_DIR="$ROOT/build"
APP_DIR="$BUILD_DIR/$APP_NAME.app"
MACOS_DIR="$APP_DIR/Contents/MacOS"
RES_DIR="$APP_DIR/Contents/Resources"
README_SRC="$ROOT/使用说明-macOS.txt"

NO_FFMPEG=0
NO_ZIP=0
for arg in "$@"; do
    case "$arg" in
        --no-ffmpeg|-NoFfmpeg) NO_FFMPEG=1 ;;
        --no-zip|-NoZip)       NO_ZIP=1 ;;
        -h|--help)
            sed -n '2,15p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            echo "未知参数：$arg（可用：--no-ffmpeg / --no-zip / --help）" >&2
            exit 1
            ;;
    esac
done

step() { printf '\n==> %s\n' "$1"; }

# ---------------------------------------------------------------- 检查环境
step "检查编译环境"

if ! command -v go >/dev/null 2>&1; then
    echo "错误：找不到 go 命令。请先安装 Go 1.24+：https://go.dev/dl/" >&2
    exit 1
fi
echo "Go: $(go version)"

# Fyne 的图形驱动依赖 cgo，必须有 clang（Xcode 命令行工具）
if ! xcode-select -p >/dev/null 2>&1; then
    echo "错误：没有安装 Xcode 命令行工具。请执行：xcode-select --install" >&2
    exit 1
fi
if ! command -v clang >/dev/null 2>&1; then
    echo "错误：找不到 clang，请重新安装 Xcode 命令行工具。" >&2
    exit 1
fi
echo "Xcode 命令行工具: $(xcode-select -p)"
echo "编译目标架构: $(go env GOARCH)（在 Apple 芯片上是 arm64，在 Intel 上是 amd64）"

# ---------------------------------------------------------------- 编译
step "正在编译…"
mkdir -p "$MACOS_DIR" "$RES_DIR"

# 先清掉上一次的产物，但保留用户可能自己放进去的文件（例如 font.ttf）
rm -f "$MACOS_DIR/$APP_NAME"
rm -rf "$MACOS_DIR/ffmpeg"

# 整个包一起编译（不能用 go build 逐个列文件，那样会忽略 //go:build 平台约束）。
# macOS 上不需要 -H=windowsgui，那是 Windows 隐藏控制台窗口用的。
(
    cd "$ROOT"
    CGO_ENABLED=1 go build -trimpath -ldflags '-s -w' -o "$MACOS_DIR/$APP_NAME" .
)
chmod +x "$MACOS_DIR/$APP_NAME"
echo "编译完成: $MACOS_DIR/$APP_NAME"

# ---------------------------------------------------------------- 组装 .app
step "正在组装 .app 包"

# Info.plist：macOS 靠它识别这是一个应用（双击启动、菜单栏名字都由它决定）
cat > "$APP_DIR/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>CFBundleName</key>
    <string>$APP_NAME</string>
    <key>CFBundleDisplayName</key>
    <string>$APP_NAME</string>
    <key>CFBundleExecutable</key>
    <string>$APP_NAME</string>
    <key>CFBundleIdentifier</key>
    <string>$BUNDLE_ID</string>
    <key>CFBundlePackageType</key>
    <string>APPL</string>
    <key>CFBundleShortVersionString</key>
    <string>$VERSION</string>
    <key>CFBundleVersion</key>
    <string>$VERSION</string>
    <key>LSMinimumSystemVersion</key>
    <string>11.0</string>
    <key>NSHighResolutionCapable</key>
    <true/>
    <key>NSSupportsAutomaticGraphicsSwitching</key>
    <true/>
</dict>
</plist>
PLIST
echo "已写入 Info.plist"

# ---------------------------------------------------------------- 复制 ffmpeg
if [ "$NO_FFMPEG" -eq 0 ]; then
    step "复制 ffmpeg"
    FFMPEG_SRC="$ROOT/darwin/ffmpeg"
    if [ ! -d "$FFMPEG_SRC" ]; then
        echo "错误：找不到 $FFMPEG_SRC，请把 macOS 版 ffmpeg/ffprobe 放进 darwin/ffmpeg/" >&2
        exit 1
    fi
    # ffmpeg 放在 .app 包内的 Contents/MacOS/ffmpeg/ 下：
    # 程序会先找可执行文件同级的 ffmpeg 目录，这样整个 .app 可以整体拷来拷去。
    mkdir -p "$MACOS_DIR/ffmpeg"
    for tool in ffmpeg ffprobe; do
        if [ ! -f "$FFMPEG_SRC/$tool" ]; then
            echo "错误：缺少 darwin/ffmpeg/$tool" >&2
            exit 1
        fi
        cp -f "$FFMPEG_SRC/$tool" "$MACOS_DIR/ffmpeg/$tool"
        chmod +x "$MACOS_DIR/ffmpeg/$tool"
    done

    # 校验这两个二进制能跑（顺带确认架构匹配：arm64 的机器上跑不了 x86_64 的 ffmpeg，
    # 除非装了 Rosetta，所以这里直接把版本打印出来，编译时就能发现问题）
    echo "ffmpeg : $("$MACOS_DIR/ffmpeg/ffmpeg" -version 2>&1 | head -1)"
    echo "ffprobe: $("$MACOS_DIR/ffmpeg/ffprobe" -version 2>&1 | head -1)"
    echo "架构   : $(file -b "$MACOS_DIR/ffmpeg/ffmpeg" | tr -s ' ')"
fi

# ---------------------------------------------------------------- 使用说明
# （使用说明在打包时统一放进 zip 的根目录，这里不动 .app 内部）

# ---------------------------------------------------------------- 签名
# 没有开发者证书也能跑：用 ad-hoc 签名（--sign -）。
# 不签名的话，从网上下载的包解开后会被 Gatekeeper 直接拦下（提示“已损坏”）。
step "正在签名（ad-hoc）"
if command -v codesign >/dev/null 2>&1; then
    codesign --force --deep --sign - "$APP_DIR" 2>&1 | sed 's/^/    /' || {
        echo "警告：签名失败，程序仍然可以运行，但首次打开可能需要右键→打开。" >&2
    }
    echo "已签名"
else
    echo "跳过：这台机器没有 codesign"
fi

echo ""
echo "应用包: $APP_DIR"
echo "运行方式："
echo "  1) 双击 build/$APP_NAME.app"
echo "  2) 或者在终端执行：open \"$APP_DIR\""
echo "  3) 想看日志输出可以直接跑二进制：\"$MACOS_DIR/$APP_NAME\""

# ---------------------------------------------------------------- 打包 zip
if [ "$NO_FFMPEG" -eq 0 ] && [ "$NO_ZIP" -eq 0 ]; then
    step "正在打包 zip"
    # 用 ditto 而不是 zip：它能正确保留 .app 的目录结构、权限和扩展属性
    STAGE_DIR="$BUILD_DIR/$APP_NAME-macOS"
    rm -rf "$STAGE_DIR"
    mkdir -p "$STAGE_DIR"
    cp -R "$APP_DIR" "$STAGE_DIR/"
    if [ -f "$README_SRC" ]; then
        cp -f "$README_SRC" "$STAGE_DIR/使用说明.txt"
    fi

    ZIP_PATH="$BUILD_DIR/$APP_NAME-macOS-v$VERSION.zip"
    rm -f "$ZIP_PATH"
    ditto -c -k --sequesterRsrc --keepParent "$STAGE_DIR" "$ZIP_PATH"
    rm -rf "$STAGE_DIR"

    ZIP_SIZE="$(du -h "$ZIP_PATH" | cut -f1)"
    echo ""
    echo "压缩包: $ZIP_PATH（$ZIP_SIZE）"
    echo "发布包内结构：$APP_NAME.app + 使用说明.txt"
fi

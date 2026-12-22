#!/bin/bash
# Rotaeno 视频编辑器 —— macOS 编译 / 打包脚本
#
# 一条命令完成：编译 → 组装 .app 包 → 复制 ffmpeg → 签名 → 生成 zip
#
# 每个架构都会打两个发布包：
#   完整版（文件名不带后缀）      —— 带 ffmpeg / ffprobe
#   精简版（文件名带 -noffmpeg）  —— 不带 ffmpeg 工具
#
# 用法（在项目目录下执行）：
#   ./build.sh                    编译当前机器架构 + 打包（完整版 + 精简版）
#   ./build.sh --arch=both        同时编译 Apple 芯片(arm64) 和 Intel(x86_64) 两个包
#   ./build.sh --arch=arm64       只编译 arm64（可在一台 Mac 上交叉编译另一种架构）
#   ./build.sh --arch=x86_64      只编译 x86_64
#   ./build.sh --no-ffmpeg        只编译，不复制 ffmpeg（调试用，也不打包）
#   ./build.sh --no-zip           编译并组装 .app，但不生成 zip
#
# 依赖：
#   - Xcode 命令行工具（clang / codesign / ditto）：xcode-select --install
#   - Go 1.24 或更新：https://go.dev/dl/
#   - 项目里的 ffmpeg（按架构分开放：darwin/x86_64/ffmpeg/、darwin/arm64/ffmpeg/，
#     打包时按目标架构自动选；旧写法 darwin/ffmpeg-arm64/ 和共用目录 darwin/ffmpeg/ 也认）
set -euo pipefail

APP_NAME="Rotaeno视频编辑器"
BUNDLE_ID="piajipon.rotaeno_editer"
ROOT="$(cd "$(dirname "$0")" && pwd)"
BUILD_DIR="$ROOT/build"
README_SRC="$ROOT/使用说明-macOS.txt"

# 版本号统一写在仓库根目录的 VERSION 文件里（只改那一处），
# Windows 的 build.ps1 和两条流水线读的也是它。版本号会进 zip 文件名和 Info.plist。
VERSION_FILE="$ROOT/VERSION"
if [ ! -f "$VERSION_FILE" ]; then
    echo "错误：找不到 ${VERSION_FILE}（版本号统一写在这个文件里，例如 1.0.1）" >&2
    exit 1
fi
VERSION="$(tr -d '\r\n' < "$VERSION_FILE")"
if [ -z "$VERSION" ]; then
    echo "错误：${VERSION_FILE} 是空的，请在里面写上版本号（例如 1.0.1）" >&2
    exit 1
fi

ARCHS=""
NO_FFMPEG=0
NO_ZIP=0

for arg in "$@"; do
    case "$arg" in
        --arch=both)        ARCHS="amd64 arm64" ;;
        --arch=arm64)       ARCHS="arm64" ;;
        --arch=x86_64|--arch=amd64) ARCHS="amd64" ;;
        --no-ffmpeg|-NoFfmpeg) NO_FFMPEG=1 ;;
        --no-zip|-NoZip)       NO_ZIP=1 ;;
        -h|--help)
            sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'
            exit 0
            ;;
        *)
            echo "未知参数：${arg}（可用：--arch=both / --arch=arm64 / --arch=x86_64 / --no-ffmpeg / --no-zip / --help）" >&2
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

# 没有指定架构时用当前机器的架构
if [ -z "$ARCHS" ]; then
    ARCHS="$(go env GOARCH)"
fi

# Go 的架构名 -> 人类可读的名字
arch_label() {
    case "$1" in
        arm64) echo "arm64" ;;
        amd64) echo "x86_64" ;;
        *) echo "$1" ;;
    esac
}

# 选择这个架构要打包的 ffmpeg 目录，按优先级：
#   1. darwin/<架构>/ffmpeg/     —— 现在的做法：x86_64、arm64 各一份（目录名用 x86_64 / arm64）
#   2. darwin/ffmpeg-<GOARCH>/   —— 早期预留的写法（amd64 / arm64）
#   3. darwin/ffmpeg/            —— 老版本的共用目录，只有一个架构
ffmpeg_dir_for() {
    local label
    label="$(arch_label "$1")"
    if [ -d "$ROOT/darwin/$label/ffmpeg" ]; then
        echo "$ROOT/darwin/$label/ffmpeg"
    elif [ -d "$ROOT/darwin/ffmpeg-$1" ]; then
        echo "$ROOT/darwin/ffmpeg-$1"
    else
        echo "$ROOT/darwin/ffmpeg"
    fi
}

# 读取一个 Mach-O 可执行文件支持的架构（用 lipo，其次用 file）
binary_archs() {
    if command -v lipo >/dev/null 2>&1; then
        lipo -archs "$1" 2>/dev/null && return
    fi
    file -b "$1"
}

# ---------------------------------------------------------------- 按架构编译
# build_arch <arch>：编译 + 组装该架构的 .app，成功时输出 app 目录路径
build_arch() {
    local arch="$1"
    local label
    label="$(arch_label "$arch")"
    local stage="$BUILD_DIR/macos-$arch"
    local app_dir="$stage/$APP_NAME.app"
    local macos_dir="$app_dir/Contents/MacOS"

    step "编译 ${label}（GOARCH=${arch}）"
    mkdir -p "$macos_dir" "$app_dir/Contents/Resources"
    # 先清掉上一次的产物，但保留用户可能自己放进去的文件（例如 font.ttf）
    rm -f "$macos_dir/$APP_NAME"
    rm -rf "$macos_dir/ffmpeg"

    # 整个包一起编译（不能把 .go 文件逐个列出来，那样会忽略 //go:build 平台约束）。
    # macOS 上不需要 -H=windowsgui，那是 Windows 隐藏控制台窗口用的。
    (
        cd "$ROOT"
        CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
            go build -trimpath -ldflags '-s -w' -o "$macos_dir/$APP_NAME" .
    )
    chmod +x "$macos_dir/$APP_NAME"
    echo "编译完成: $macos_dir/$APP_NAME"

    step "组装 $label 的 .app 包"
    # 应用图标：macOS 的 Dock/Finder 用的是包里的 .icns，不是程序里 SetIcon
    if [ -f "$ROOT/icon.icns" ]; then
        cp -f "$ROOT/icon.icns" "$app_dir/Contents/Resources/AppIcon.icns"
    fi
    cat > "$app_dir/Contents/Info.plist" <<PLIST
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
    <key>CFBundleIconFile</key>
    <string>AppIcon</string>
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

    if [ "$NO_FFMPEG" -eq 0 ]; then
        local ffmpeg_src
        ffmpeg_src="$(ffmpeg_dir_for "$arch")"
        if [ ! -d "$ffmpeg_src" ]; then
            echo "错误：找不到 ${ffmpeg_src}，请把 macOS 版 ffmpeg/ffprobe 放进去" >&2
            exit 1
        fi
        echo "ffmpeg 来源: ${ffmpeg_src}"
        mkdir -p "$macos_dir/ffmpeg"
        local tool
        for tool in ffmpeg ffprobe; do
            if [ ! -f "$ffmpeg_src/$tool" ]; then
                echo "错误：缺少 $ffmpeg_src/$tool" >&2
                exit 1
            fi
            cp -f "$ffmpeg_src/$tool" "$macos_dir/ffmpeg/$tool"
            chmod +x "$macos_dir/ffmpeg/$tool"
        done
        echo "ffmpeg : $("$macos_dir/ffmpeg/ffmpeg" -version 2>&1 | head -1)"
        echo "ffprobe: $("$macos_dir/ffmpeg/ffprobe" -version 2>&1 | head -1)"
        echo "架构   : $(binary_archs "$macos_dir/ffmpeg/ffmpeg")"

        # ffmpeg 的架构和 .app 不一致时提醒（x86_64 的 ffmpeg 在 Apple 芯片上要靠 Rosetta 才能跑）。
        # 注意 Mach-O 里叫 x86_64，Go 里叫 amd64，比较前要先换算成同一个名字。
        local ffmpeg_archs
        local want_arch
        ffmpeg_archs="$(binary_archs "$macos_dir/ffmpeg/ffmpeg")"
        want_arch="$(arch_label "$arch")"
        case "$ffmpeg_archs" in
            *"$want_arch"*) ;;
            *)
                echo "警告：包内 ffmpeg 的架构（${ffmpeg_archs}）与程序架构（${want_arch}）不一致。" >&2
                echo "      Apple 芯片上会提示安装 Rosetta 才能转码；想彻底原生，请把 ${want_arch} 版的" >&2
                echo "      ffmpeg/ffprobe 放到 darwin/${want_arch}/ffmpeg/ 目录后重新编译。" >&2
                ;;
        esac
    fi

    # Apple 芯片只认“有签名”的二进制，没签名会被系统直接杀掉；
    # 这里把包内的两个工具单独签一遍 ad-hoc（Intel 版签不签都能跑，签了也没坏处）。
    if [ "$NO_FFMPEG" -eq 0 ] && command -v codesign >/dev/null 2>&1; then
        codesign --force --sign - "$macos_dir/ffmpeg/ffmpeg" "$macos_dir/ffmpeg/ffprobe" 2>&1 |
            sed 's/^/    /' || {
            echo "警告：给包内 ffmpeg 签 ad-hoc 签名失败，Apple 芯片上可能提示无法运行。" >&2
        }
    fi

    # 没有开发者证书也能跑：用 ad-hoc 签名（--sign -）。
    # 不签名的话，从网上下载的包解开后会被 Gatekeeper 直接拦下。
    step "签名 ${label}（ad-hoc）"
    if command -v codesign >/dev/null 2>&1; then
        codesign --force --deep --sign - "$app_dir" 2>&1 | sed 's/^/    /' || {
            echo "警告：签名失败，程序仍然可以运行，但首次打开可能需要右键→打开。" >&2
        }
        echo "已签名"
    else
        echo "跳过：这台机器没有 codesign"
    fi

    echo "$app_dir"
}

# ---------------------------------------------------------------- 主流程
APP_DIRS=""
for arch in $ARCHS; do
    APP_DIRS="$APP_DIRS $(build_arch "$arch")"
done

step "打包完成"
echo ""
for arch in $ARCHS; do
    label="$(arch_label "$arch")"
    echo "应用包（${label}）: $BUILD_DIR/macos-$arch/$APP_NAME.app"
done
echo ""
echo "运行方式："
echo "  1) 双击对应的 .app"
echo "  2) 或者在终端执行：open \"$BUILD_DIR/macos-$ARCHS/$APP_NAME.app\""
echo "  3) 想看日志输出可以直接跑二进制：\"$BUILD_DIR/macos-$ARCHS/$APP_NAME.app/Contents/MacOS/$APP_NAME\""

# ---------------------------------------------------------------- 打包 zip
# 每个架构都打两个包：
#   完整版（文件名不带后缀）    —— 带 ffmpeg / ffprobe
#   精简版（文件名 -noffmpeg）  —— 不带 ffmpeg 工具
if [ "$NO_FFMPEG" -eq 0 ] && [ "$NO_ZIP" -eq 0 ]; then
    step "正在打包 zip"
    for arch in $ARCHS; do
        label="$(arch_label "$arch")"
        stage_app="$BUILD_DIR/macos-$arch/$APP_NAME.app"
        for flavor in full lite; do
            stage_dir="$BUILD_DIR/dist-$arch-$flavor"
            rm -rf "$stage_dir"
            mkdir -p "$stage_dir"
            cp -R "$stage_app" "$stage_dir/"
            if [ "$flavor" = "lite" ]; then
                # 精简版：把 ffmpeg 工具目录去掉。去掉文件后原来的 ad-hoc 签名会失效，所以要重新签一次
                rm -rf "$stage_dir/$APP_NAME.app/Contents/MacOS/ffmpeg"
                if command -v codesign >/dev/null 2>&1; then
                    codesign --force --deep --sign - "$stage_dir/$APP_NAME.app" >/dev/null 2>&1 || true
                fi
                zip_path="$BUILD_DIR/$APP_NAME-macOS-$label-v$VERSION-noffmpeg.zip"
            else
                zip_path="$BUILD_DIR/$APP_NAME-macOS-$label-v$VERSION.zip"
            fi
            if [ -f "$README_SRC" ]; then
                cp -f "$README_SRC" "$stage_dir/使用说明.txt"
            fi
            rm -f "$zip_path"
            # 用 ditto 而不是 zip：它能正确保留 .app 的目录结构、权限和扩展属性
            ditto -c -k --sequesterRsrc --keepParent "$stage_dir" "$zip_path"
            rm -rf "$stage_dir"
            echo "压缩包（${label}，${flavor}）: ${zip_path}（$(du -h "$zip_path" | cut -f1)）"
        done
    done
    echo ""
    echo "每个架构两个包：不带后缀的完整版带 ffmpeg/ffprobe；-noffmpeg 的精简版不带 ffmpeg 工具。"
fi

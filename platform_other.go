//go:build !windows && !darwin && !android && !ios

package main

// 本文件是 Windows / macOS 之外平台（主要是 Linux）的实现。
// 项目正式发布的只有 Windows 和 macOS，这里只是保证代码能在其它平台上编译通过，
// 顺带让 Linux 用户也能自己编译试试。

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// hideCommandWindow Linux 上子进程不会弹额外的控制台窗口，什么都不用做
func hideCommandWindow(cmd *exec.Cmd) {}

// showMessageBox 尽量用 zenity / kdialog 弹窗；都没有就把内容写到标准错误。
// 不过无控制台启动时用户看不到 stderr，所以详情还是要看「启动失败.txt」。
func showMessageBox(title, text string) {
	oneLine := strings.NewReplacer("\r", " ", "\n", " ").Replace(text)
	if path, err := exec.LookPath("zenity"); err == nil {
		exec.Command(path, "--error", "--title", title, "--text", oneLine).Run()
		return
	}
	if path, err := exec.LookPath("kdialog"); err == nil {
		exec.Command(path, "--title", title, "--error", oneLine).Run()
		return
	}
	fmt.Fprintf(os.Stderr, "%s: %s\n", title, text)
}

// systemFontDirs 返回 Linux 常见的中文字体目录
func systemFontDirs() []string {
	home, _ := os.UserHomeDir()
	return []string{
		"/usr/share/fonts",
		"/usr/local/share/fonts",
		filepath.Join(home, ".local", "share", "fonts"),
		filepath.Join(home, ".fonts"),
	}
}

// 中文字体候选文件名（按相对路径找），Linux 上的中文包通常是思源黑体或文泉驿
var cjkFontCandidates = []string{
	"opentype/noto/NotoSansCJK-Regular.ttc",
	"truetype/noto/NotoSansCJK-Regular.ttc",
	"opentype/noto/NotoSansSC-Regular.otf",
	"opentype/noto/SourceHanSansSC-Regular.otf",
	"truetype/wqy/wqy-zenhei.ttc",
	"truetype/wqy/wqy-microhei.ttc",
	"truetype/arphic/uming.ttc",
}

var cjkBoldFontCandidates = map[string]string{
	"truetype/wqy/wqy-zenhei.ttc": "truetype/wqy/wqy-zenhei.ttc",
}

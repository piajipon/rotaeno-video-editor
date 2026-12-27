//go:build darwin && !ios

package main

// 本文件是 macOS 专有的系统相关实现：
// 隐藏子进程窗口（macOS 不需要）、弹窗提示、中文字体的搜索位置。

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// hideCommandWindow macOS 上子进程不会弹控制台窗口，什么都不用做
func hideCommandWindow(cmd *exec.Cmd) {}

// showMessageBox 用 AppleScript 弹一个系统对话框。
// macOS 没有 Windows 那样的 MessageBox，但每台机器都带 osascript，用它最省事，
// 也不需要引入 cgo。AppleScript 的字符串里不能直接换行，所以这里把多行压成一行，
// 完整内容仍然写在「启动失败.txt」里。
func showMessageBox(title, text string) {
	oneLine := strings.NewReplacer("\r", " ", "\n", " ", `"`, "'", `\`, "/").Replace(text)
	script := fmt.Sprintf(
		`display dialog "%s" with title "%s" buttons {"好"} default button 1 with icon stop`,
		oneLine, strings.ReplaceAll(title, `"`, "'"))
	// 不在前台会话里（例如通过 ssh 运行）时会失败，忽略即可，文件已经写好了
	exec.Command("osascript", "-e", script).Run()
}

// systemFontDirs 返回 macOS 的字体目录：
// 系统字体在 /System/Library/Fonts，附加字体（宋体、Arial Unicode 等）在 Supplemental，
// 用户自己装的字体在 ~/Library/Fonts 和 /Library/Fonts。
func systemFontDirs() []string {
	home, _ := os.UserHomeDir()
	return []string{
		"/System/Library/Fonts/Supplemental",
		"/System/Library/Fonts",
		"/Library/Fonts",
		filepath.Join(home, "Library", "Fonts"),
	}
}

// 中文字体候选文件名（按优先级）。
//
// macOS 上的中文字体基本都是 .ttc 集合（苹方 PingFang.ttc、冬青黑体、宋体 Songti.ttc），
// 而 Fyne 只会用 font.ParseTTF 解析单个字体，所以加载时会先把集合里的第一个字体抽出来。
var cjkFontCandidates = []string{
	"PingFang.ttc",            // 苹方，macOS 10.11 之后的默认中文字体
	"Hiragino Sans GB.ttc",    // 冬青黑体简体中文
	"Songti.ttc",              // 宋体
	"STHeiti Medium.ttc",      // 华文黑体
	"STHeiti Light.ttc",       // 华文细黑
	"Arial Unicode.ttf",       // 苹果旧版系统自带，含中日韩字形
	"Heiti.ttc",               // 极老版本的macOS
	"NotoSansCJK-Regular.ttc", // 装了 Noto 系列字体的机器
	"NotoSansSC-Regular.otf",  // 用户自己装的思源/Noto 简体
	"SourceHanSansSC-Regular.otf",
}

// macOS 的粗体基本都在同一个集合文件里，不需要单独找
var cjkBoldFontCandidates = map[string]string{}

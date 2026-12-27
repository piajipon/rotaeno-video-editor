//go:build android || ios

package main

// Android / iOS 的平台实现。
// 手机上没有桌面那种“另开一个控制台窗口 / 消息框”的概念，也没有可写的程序目录：
// 这里只实现和桌面版同名的几个小函数，让同一份代码能在手机上编译通过。

import (
	"os/exec"
)

// hideCommandWindow 手机上不会弹控制台窗口，什么都不用做
func hideCommandWindow(cmd *exec.Cmd) {}

// showMessageBox 手机上弹窗由界面层用 Fyne 的 dialog 做；启动失败的详情已经写进文件，
// 这里不再另外弹（没有能和 Fyne 主循环并存的同步消息框）。
func showMessageBox(title, text string) {}

// systemFontDirs 返回手机系统的字体目录。
// Android 的中文字体在 /system/fonts（NotoSansCJK），iOS 的在 /System/Library/Fonts 里
// （苹方等，各版本的子目录略有区别，多列几个）。
func systemFontDirs() []string {
	return []string{
		"/system/fonts",
		"/product/fonts",
		"/System/Library/Fonts",
		"/System/Library/Fonts/Core",
		"/System/Library/Fonts/Supplemental",
		"/System/Library/Fonts/LanguageSupport",
	}
}

// 中文字体候选文件名（按优先级，和 systemFontDirs 里的目录拼起来找）
var cjkFontCandidates = []string{
	"NotoSansCJK-Regular.ttc", // Android 的默认中文字体集合
	"NotoSansSC-Regular.otf",
	"NotoSansCJKsc-Regular.otf",
	"PingFang.ttc",         // iOS 的苹方
	"Hiragino Sans GB.ttc", // 冬青黑体简体中文
	"STHeiti Medium.ttc",
	"Arial Unicode.ttf",
}

// 粗体大多和常规体在同一个字体集合文件里，不需要单独找
var cjkBoldFontCandidates = map[string]string{}

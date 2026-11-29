//go:build windows

package main

// 本文件是 Windows 专有的系统相关实现：
// 隐藏外部命令的控制台窗口、弹出系统消息框、中文字体的搜索位置。
// 对应的 macOS / 其它平台实现在 platform_darwin.go、platform_other.go 里。

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

// hideCommandWindow 隐藏外部命令弹出的控制台窗口
func hideCommandWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

// showMessageBox 调用 Win32 的 MessageBoxW 弹一个提示框。
// 直接用 syscall 调 user32.dll，不引入 cgo，也不增加任何运行库依赖。
func showMessageBox(title, text string) {
	user32 := syscall.NewLazyDLL("user32.dll")
	messageBoxW := user32.NewProc("MessageBoxW")
	textPtr, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	// MB_OK(0) | MB_ICONERROR(0x10) | MB_TOPMOST(0x40000)
	messageBoxW.Call(0,
		uintptr(unsafe.Pointer(textPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		uintptr(0x10|0x40000))
}

// systemFontDirs 返回系统字体目录。
// 第三个是 Windows 10 1809 之后「用户自己安装的字体」所在目录。
func systemFontDirs() []string {
	return []string{
		filepath.Join(os.Getenv("WINDIR"), "Fonts"),
		`C:\Windows\Fonts`,
		filepath.Join(os.Getenv("LOCALAPPDATA"), "Microsoft", "Windows", "Fonts"),
	}
}

// 中文字体候选文件名（按优先级）。
// .ttc 也列了进来：加载时会自动把集合里的第一个字体抽出来（见 theme.go）。
var cjkFontCandidates = []string{
	"Deng.ttf",   // 等线，Win10 自带，字形现代
	"simhei.ttf", // 黑体
	"msyh.ttc",   // 微软雅黑（Win8 之后都是字体集合）
	"msyh.ttf",   // 微软雅黑（更老的版本是单个 ttf）
	"simsun.ttc", // 宋体
	"msjh.ttc",   // 微软正黑（繁体版 Windows）
	"simkai.ttf", // 楷体
	"simfang.ttf",
	"simsun.ttf",
	"simsunb.ttf",
}

// 与上面候选对应的粗体文件，找不到就退回用同一个字体
var cjkBoldFontCandidates = map[string]string{
	"Deng.ttf":   "Dengb.ttf",
	"msyh.ttc":   "msyhbd.ttc",
	"msyh.ttf":   "msyhbd.ttc",
	"msjh.ttc":   "msjhbd.ttc",
	"simsun.ttc": "simsunb.ttf",
}

package main

// 本文件负责程序启动：创建 Fyne 应用、进入界面主循环，
// 并在启动失败时给用户一个看得懂的提示。
//
// 为什么需要它：发布版在 Windows 上是用 -H=windowsgui 编译的无控制台程序，
// 一旦启动时 panic（最常见的原因是这台电脑没有可用的 OpenGL 2.1，
// 例如没装显卡驱动、在远程桌面里运行、虚拟机没开 3D 加速），
// 窗口不会出现、命令行也没有任何输出，用户只会觉得「双击了没反应」。
// 这里用 recover 接住 panic，弹出提示说明原因和处理办法，
// 并把详细信息写进「启动失败.txt」，方便用户转述问题。
//
// 弹窗本身是分平台的（Windows 用 MessageBoxW，macOS 用 osascript），
// 实现在 platform_*.go 里。

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"
)

// 程序图标（窗口 / 任务栏 / macOS Dock 用的都是它）。
// 文件在仓库根目录：icon.png（608x608，由设计稿居中裁成正方形）。
//
//go:embed icon.png
var iconPNG []byte

// appIcon 把图标包装成 Fyne 资源
func appIcon() fyne.Resource {
	return fyne.NewStaticResource("icon.png", iconPNG)
}

// 版本号来自仓库根目录的 VERSION 文件：打包脚本和流水线读的是同一个文件，
// 程序自己也把它嵌进来写进日志，方便对上“这段视频是哪个版本做的”。
//
//go:embed VERSION
var versionText string

// writeStartupFailure 把启动失败的详细信息写到程序目录，写不进去就退到用户目录。
// 用户把这份文件发过来就能定位问题，不用教他去看日志。
func writeStartupFailure(text string) string {
	paths := []string{
		filepath.Join(exeDir(), "启动失败.txt"),
	}
	if workDir, err := os.Getwd(); err == nil {
		paths = append(paths, filepath.Join(workDir, "启动失败.txt"))
	}
	if cacheDir, err := os.UserCacheDir(); err == nil {
		paths = append(paths, filepath.Join(cacheDir, "rotaeno_editer_启动失败.txt"))
	}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte(text), 0o644); err == nil {
			return path
		}
	}
	return ""
}

// reportStartupFailure 弹出提示并写好说明文件
func reportStartupFailure(reason string) {
	text := fmt.Sprintf(
		"程序启动失败：%s\n\n"+
			"最常见的原因是这台电脑没有可用的 OpenGL 2.1 支持，可以按下面几条依次试试：\n"+
			"1. 更新显卡驱动（到显卡厂商官网下载安装）；\n"+
			"2. 不要用远程桌面运行，改在本机双击打开；\n"+
			"3. 虚拟机里运行时，请在设置里开启 3D 加速 / 显卡加速；\n"+
			"4. 重启电脑后再试一次。\n\n"+
			"详细信息已写入「启动失败.txt」，把它发给开发者可以更快定位问题。",
		reason)
	if path := writeStartupFailure(reason + "\n"); path != "" {
		text += "\n\n文件位置：" + path
	}
	showMessageBox("Rotaeno视频编辑器", text)
}

func main() {
	defer func() {
		if recovered := recover(); recovered != nil {
			stack := debug.Stack()
			// 手机端 stderr 会被 Fyne 转到 logcat（tag 是 Fyne），桌面端也能在控制台看到堆栈
			fmt.Fprintf(os.Stderr, "panic: %v\n%s\n", recovered, stack)
			// 同时追加到程序自己的日志里，方便拿不到 logcat 时排查
			logPath := filepath.Join(filepath.Dir(defaultConfigPath()), "rotaeno_editer.log")
			if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				fmt.Fprintf(f, "PANIC %v\n%s\n", recovered, stack)
				f.Close()
			}
			reportStartupFailure(fmt.Sprint(recovered))
			os.Exit(1)
		}
	}()
	a := app.NewWithID("piajipon.rotaeno_editer")
	// 设置程序图标：Windows 的任务栏/标题栏、macOS 的 Dock 都用它。
	// （Windows 资源管理器里 exe 文件本身的图标来自 app.rc 编译出来的
	//   rsrc_windows_amd64.syso，那是链接期嵌进 exe 的，和这里不是一回事。）
	a.SetIcon(appIcon())
	w := new(RotaenoEditerWindow)
	w.InitWindow(a, defaultConfigPath())
}

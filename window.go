package main

// 本文件是程序的页面配置与主函数所在位置。
//
// 界面分左右两部分：
// 左边是视频预览区（画面、进度条、时间、解析状态、输出状态），
// 右边是配置区，用顶部两排按钮切换“视频/背景/圆环/轨迹/音频”五个分类面板，
// 底部是输出按钮。
//
// 输出视频时会把除了“中断输出”以外的所有按钮和输入框全部禁用，输出结束或中断后恢复，
// 期间左侧预览框会实时显示当前输出到的帧数与画面。

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/storage"
	"fyne.io/fyne/v2/widget"
)

// 右侧配置面板的分类标题
var configPanelNames = []string{"视频设置", "背景设置", "圆环设置", "轨迹设置", "音频可视化", "HDR还原"}

// RotaenoEditerWindow 是主窗口
type RotaenoEditerWindow struct {
	window       fyne.Window
	videoManager *RotaenoVideoManager
	config       *RotaenoEditerConfig
	configPath   string
	log          *Log

	stopChan chan struct{}
	closed   sync.Once

	// 布局
	containerVideo  *fyne.Container
	containerConfig *fyne.Container
	scrollConfig    *container.Scroll

	// 文案
	labelTips          *widget.Label
	labelCurrentFrame  *widget.Label
	labelTotalFrame    *widget.Label
	labelSelectedVideo *widget.Label
	labelReadingStatus *widget.Label
	labelCurrentTime   *widget.Label
	labelTotalTime     *widget.Label
	labelOutputStatus  *widget.Label
	labelSelectedPic   *widget.Label

	// 按钮
	buttonLeft         *widget.Button
	buttonRight        *widget.Button
	buttonSelectVideo  *widget.Button
	buttonSelectPic    *widget.Button
	buttonOutput       *widget.Button
	buttonAddAudioRing *widget.Button
	tabButtons         []*widget.Button

	// 预览
	videoImage      *canvas.Image
	sliderFrame     *widget.Slider
	progressReading *widget.ProgressBar

	// 六个分类面板
	panels []*fyne.Container

	// 音频可视化环列表容器
	audioRingBox *fyne.Container

	// 输出期间需要锁定的控件（固定部分）
	editables []fyne.Disableable
	// 输出期间需要锁定的控件（会随界面重建的部分，例如音频环）
	dynamicEditables []fyne.Disableable
	// 登记控件时写入哪个列表，重建音频环时会临时指向动态列表
	editableTarget *[]fyne.Disableable
	// 锁定前的可用状态，用于恢复
	lockedState []bool
	// 手机端保存对话框返回的写入流（content:// 的，不能当文件路径）；先输出到临时文件，完成后再拷进去
	pendingWriter fyne.URIWriteCloser
	// 手机端最终要用的文件名（用户在程序里填的）/ 系统实际创建的文件名 / content URI / 是否需要改名
	desiredOutputName string
	pendingName       string
	pendingActualName string
	pendingURI        string
	pendingRename     bool

	// 启动时检查 ffmpeg 得到的错误信息，非空时会在窗口显示后弹窗提示
	toolError string
	// 没有找到中文字体：界面中文会显示成方块，需要提示用户
	fontMissing bool

	// HDR 相关控件：解析期间要禁用，识别到 HDR 时勾选框勾上并禁用
	checkHDR           *widget.Check
	entryHDRPeak       *widget.Entry
	selectHDRAlgorithm *widget.Select
	entryHDRDesat      *widget.Entry
	buttonHDRApply     *widget.Button
	// HDR 那一“系列”顶部的说明：自动还原时显示已还原，否则提示可能需要手动还原
	labelHDRStatus *widget.Label
	// 程序在刷新 HDR 控件状态时为 true，避免把显示值写回配置
	updatingHDR bool
	// 旋转原视频下拉框：解析期间禁用，否则中途切换会让角度和画面错位
	selectRotate *widget.Select
	// 正在重新解析（已经点了确定/换了旋转，但 InitVideo 还在探测），
	// 这段窗口也要算“读取中”，控件不能放开
	startingRead bool

	// 背景视频、时间线相关的控件
	labelSelectedBgVideo *widget.Label
	buttonSelectBgVideo  *widget.Button
	buttonAlignGuide     *widget.Button
	entryVideoOffset     *widget.Entry
	selectTimeline       *widget.Select
	checkBgVideo         *widget.Check
	// 预览（需求 9）
	buttonPreview   *widget.Button
	progressPreview *widget.ProgressBar
}

// addEditable 登记一个需要在输出期间锁定的控件
func (w *RotaenoEditerWindow) addEditable(item fyne.Disableable) {
	if w.editableTarget == nil {
		w.editables = append(w.editables, item)
		return
	}
	*w.editableTarget = append(*w.editableTarget, item)
}

// applyConfig 把界面上的配置同步给视频管理器
func (w *RotaenoEditerWindow) applyConfig() {
	w.videoManager.SetConfig(w.config.VideoConfig)
	// 手机端关闭窗口 / 划掉进程时不一定触发 OnClosed，参数改动后立即落盘，保证下次还能读回来
	w.saveConfig()
}

// ---------------------------------------------------------------- 通用控件

// numberEntry 创建一个数值输入框。
// 只接受能解析且在 [min,max] 范围内的输入，输入过程中不强行改写文本，避免打字被打断。
func (w *RotaenoEditerWindow) numberEntry(get func() float64, set func(float64), min, max float64) *widget.Entry {
	entry := widget.NewEntry()
	entry.SetText(strconv.FormatFloat(get(), 'f', -1, 64))
	entry.OnChanged = func(text string) {
		value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return
		}
		if value < min || value > max {
			return
		}
		set(value)
	}
	w.addEditable(entry)
	return entry
}

// numberRow 创建一个“标题 + 输入框 + 单位”的行，同时返回输入框本身
func (w *RotaenoEditerWindow) numberRow(title string, get func() float64, set func(float64), min, max float64, suffix string) (fyne.CanvasObject, *widget.Entry) {
	entry := w.numberEntry(get, set, min, max)
	var right fyne.CanvasObject
	if suffix != "" {
		right = widget.NewLabel(suffix)
	}
	return container.NewBorder(nil, nil, widget.NewLabel(title), right, entry), entry
}

// checkBox 创建一个复选框
func (w *RotaenoEditerWindow) checkBox(title string, checked bool, onChanged func(bool)) *widget.Check {
	check := widget.NewCheck(title, nil)
	check.OnChanged = onChanged
	check.SetChecked(checked)
	w.addEditable(check)
	return check
}

// colorRows 为一组 RGBA 颜色生成 R/G/B/A 四行输入框
func (w *RotaenoEditerWindow) colorRows(get func() Color, set func(Color)) []fyne.CanvasObject {
	build := func(channel string, read func(Color) uint8, write func(*Color, uint8)) fyne.CanvasObject {
		row, _ := w.numberRow(channel+": ", func() float64 {
			return float64(read(get()))
		}, func(value float64) {
			c := get()
			write(&c, uint8(value))
			set(c)
		}, 0, 255, "(0-255)")
		return row
	}
	return []fyne.CanvasObject{
		build("R", func(c Color) uint8 { return c.R }, func(c *Color, v uint8) { c.R = v }),
		build("G", func(c Color) uint8 { return c.G }, func(c *Color, v uint8) { c.G = v }),
		build("B", func(c Color) uint8 { return c.B }, func(c *Color, v uint8) { c.B = v }),
		build("A", func(c Color) uint8 { return c.A }, func(c *Color, v uint8) { c.A = v }),
	}
}

// enableIfUnlocked 在界面没有被输出锁定时启用控件
func (w *RotaenoEditerWindow) enableIfUnlocked(item fyne.Disableable) {
	if w.videoManager != nil && w.videoManager.Outputing() {
		return
	}
	item.Enable()
}

// highlightSelectVideo 控制“选择视频”按钮是否高亮。
// 没有可用视频时高亮，提示用户先点它；已经加载到视频就恢复普通样式。
func (w *RotaenoEditerWindow) highlightSelectVideo(highlight bool) {
	if highlight {
		w.buttonSelectVideo.Importance = widget.HighImportance
	} else {
		w.buttonSelectVideo.Importance = widget.MediumImportance
	}
	w.buttonSelectVideo.Refresh()
}

// ---------------------------------------------------------------- 界面构建

// defaultConfigPath 返回配置文件路径：
//   - Windows：可执行文件旁边有 ffmpeg 目录（说明是打包后的绿色版）时配置就放在那里，
//     否则（例如 go run 调试）放在当前工作目录；
//   - macOS / iOS：放在 ~/Library/Application Support/Rotaeno视频编辑器/。
//     因为 macOS 版本是 .app 包，往包里写文件会破坏代码签名（下次启动会被系统拦下）；
//   - Android：放在应用自己的私有文件目录（Fyne 的 Android 驱动把它设在 FILESDIR 环境变量里；
//     Android 上拿不到可用的 HOME，os.UserConfigDir 用不了）；
//   - 其它平台：和 Windows 一样优先放在程序目录。
func defaultConfigPath() string {
	if runtime.GOOS == "android" {
		base := os.Getenv("FILESDIR")
		if base == "" {
			base = os.Getenv("TMPDIR")
		}
		if base != "" {
			dir := filepath.Join(base, "Rotaeno视频编辑器")
			if err := os.MkdirAll(dir, 0o755); err == nil {
				return filepath.Join(dir, "config.json")
			}
		}
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		if base, err := os.UserConfigDir(); err == nil {
			dir := filepath.Join(base, "Rotaeno视频编辑器")
			if err := os.MkdirAll(dir, 0o755); err == nil {
				return filepath.Join(dir, "config.json")
			}
		}
	}
	if _, err := os.Stat(filepath.Join(exeDir(), "ffmpeg")); err == nil {
		return filepath.Join(exeDir(), "config.json")
	}
	if workDir, err := os.Getwd(); err == nil {
		return filepath.Join(workDir, "config.json")
	}
	return filepath.Join(exeDir(), "config.json")
}

// 窗口的初始尺寸。
// 取一个比较保守的值并在显示后居中：在 1366x768 这类小屏幕上、以及开了 125%/150%
// 缩放的高分屏上都不会超出屏幕（窗口超出屏幕的话右侧配置面板会被裁掉，
// 用户就点不到“中断输出”按钮了）。窗口本身可以自由拉伸 / 最大化。
var initialWindowSize = fyne.NewSize(1100, 680)

// InitWindow 构建整个界面并进入主循环
func (w *RotaenoEditerWindow) InitWindow(a fyne.App, configPath string) {
	w.setup(a, configPath)
	w.window.Resize(initialWindowSize)
	w.window.CenterOnScreen()
	if w.toolError != "" {
		// 窗口显示出来之后再弹提示，否则对话框可能无处依附
		w.labelReadingStatus.SetText("ffmpeg 不可用，请查看弹窗提示")
		go func() {
			time.Sleep(800 * time.Millisecond)
			fyne.Do(func() {
				dialog.ShowError(errors.New(w.toolError), w.window)
			})
		}()
	}
	if w.fontMissing {
		// 没有中文字体时界面上的中文全是方块，用户看不懂任何提示，
		// 所以这里用一段尽量少中文的说明，并告诉他怎么解决
		go func() {
			time.Sleep(1200 * time.Millisecond)
			fyne.Do(func() {
				dialog.ShowInformation("Chinese font missing",
					"没有找到中文字体，界面里的中文会显示成方块。\n"+
						"Not found a Chinese font, Chinese text will show as boxes.\n\n"+
						"解决办法 / How to fix:\n"+
						"1. 把一个中文字体文件改名为 font.ttf，放到程序目录（和 exe 一起）；\n"+
						"2. 或者在 Windows 设置里添加中文语言包（会装上微软雅黑等字体）。\n\n"+
						"临时可用：设置项的名字都是英文数字，按位置也能操作。",
					w.window)
			})
		}()
	}
	w.window.ShowAndRun()
}

// setup 构建界面但不进入主循环，方便用测试驱动验证界面。
func (w *RotaenoEditerWindow) setup(a fyne.App, configPath string) {
	w.configPath = configPath
	w.stopChan = make(chan struct{})
	w.config = loadEditerConfig(configPath)
	if w.config.LogLevel < DEBUG {
		w.config.LogLevel = INFO
	}
	w.log = NewLog(filepath.Join(filepath.Dir(configPath), "rotaeno_editer.log"), w.config.LogLevel)
	w.log.Info("----Rotaeno Video Editer Start----")
	// 版本号来自仓库根目录的 VERSION 文件（和打包脚本、流水线同一个来源）
	w.log.Info("version: %s", strings.TrimSpace(versionText))
	normalizeVideoConfig(&w.config.VideoConfig)
	w.log.Info("config: output=%dx%d scale=%.3f circle=%v trail=%v cut=%v audio=%v rings=%d",
		w.config.VideoConfig.GlobalConfig.Width, w.config.VideoConfig.GlobalConfig.Height,
		w.config.VideoConfig.VideoConfig.Scale,
		w.config.VideoConfig.CircleConfig.Enable, w.config.VideoConfig.TrailConfig.Enable,
		w.config.VideoConfig.CutConfig.Enable, w.config.VideoConfig.AudioConfig.Enable,
		len(w.config.VideoConfig.AudioConfig.Rings))

	w.window = a.NewWindow("Rotaeno视频编辑器")
	// Fyne 自带字体没有中文字形，这里换成系统里的中文字体；
	// 一个都找不到时记下来，界面出来后弹窗告诉用户怎么办（否则满屏方块没法用）
	theme, fontFound := newCJKTheme(w.log)
	a.Settings().SetTheme(theme)
	w.fontMissing = !fontFound
	w.videoManager = NewRotaenoVideoManager(w.config.VideoConfig, w.log)
	// 启动时确认随程序分发的 ffmpeg 可用，缺了要明确告诉用户
	if versions, err := checkTools(); err != nil {
		w.toolError = err.Error()
		w.log.Error("check ffmpeg failed: %s", err.Error())
	} else {
		for _, line := range versions {
			w.log.Info("tool %s", line)
		}
	}
	w.window.SetOnClosed(func() {
		w.saveConfig()
		w.videoManager.Stop()
		w.closed.Do(func() {
			close(w.stopChan)
		})
	})

	w.buildTips()
	w.buildVideoPanel()
	w.buildConfigPanels()
	w.buildLayout()
	w.startUpdateLoops()
	// 启动时没有视频，先渲染一帧只有背景和圆环的空画面，避免预览框是灰块
	w.videoManager.GetFrame(0)
	// HDR / 旋转控件的初始可用状态（没有视频时也是可用的）
	w.refreshLoadingState()
}

// refreshLoadingState 刷新「解析期间不能改」的控件：
// 旋转原视频和 HDR 设置都会影响四角色块的读取方式，解析中途改会让画面和角度对不上。
func (w *RotaenoEditerWindow) refreshLoadingState() {
	if w.selectRotate == nil {
		return // 界面还没建好（例如单元测试里只调了部分构建函数）
	}
	// startingRead 覆盖“刚点了确定/换了旋转、InitVideo 里的探测还没结束”的窗口：
	// 那一段也是同步的、要几百毫秒，同样不能改这些控件
	loading := w.startingRead || w.videoManager.ReadingVideo()
	if loading {
		w.selectRotate.Disable()
	} else {
		w.enableIfUnlocked(w.selectRotate)
	}
	w.refreshHDRState()
}

// refreshHDRState 刷新 HDR 这一系列：
// 顶部的说明文字随“是否解析中 / 是否自动识别到 HDR”变化；
// 解析期间一律禁用；能识别出 HDR 类型时勾选框勾上并禁用（按元数据自动还原），参数也禁用。
func (w *RotaenoEditerWindow) refreshHDRState() {
	if w.checkHDR == nil {
		return
	}
	transfer, peak := w.videoManager.HDRInfo()
	detected := transfer != ""
	loading := w.videoManager.ReadingVideo()
	cfg := &w.config.VideoConfig.VideoConfig

	// 顶部说明：自动还原了就明确告诉用户“已经还原好了”，否则给出手动还原的提示
	switch {
	case loading:
		w.labelHDRStatus.SetText("正在解析视频，稍后会给出 HDR 判断结果…")
	case detected:
		name := transfer
		if transfer == "smpte2084" {
			name = "PQ（HDR10）"
		} else if transfer == "arib-std-b67" {
			name = "HLG"
		}
		w.labelHDRStatus.SetText(fmt.Sprintf(
			"已自动还原：识别到 %s，已按视频内的元数据还原（内容峰值约 %.0f nit），下面的参数无需设置。", name, peak))
	case w.config.InputFile == "":
		w.labelHDRStatus.SetText("加载视频后会自动判断这段视频是不是 HDR。")
	default:
		w.labelHDRStatus.SetText("若画面明显偏暗、旋转矫正也没生效，可能是一段 HDR 视频：勾选下面这项并点「确定」试试。")
	}

	// 改显示值时会触发控件的 OnChanged，这里先立个标记，别把显示值写回配置
	w.updatingHDR = true
	if detected {
		// 识别到 HDR：显示真正会用到的参数（元数据峰值 + 直接映射、不去饱和）
		w.checkHDR.SetChecked(true)
		if peak > 0 {
			w.entryHDRPeak.SetText(strconv.Itoa(int(peak)))
		}
		w.selectHDRAlgorithm.SetSelectedIndex(0)
		w.entryHDRDesat.SetText("0")
	} else {
		w.checkHDR.SetChecked(cfg.HDRToSDR)
		w.entryHDRPeak.SetText(strconv.FormatFloat(cfg.HDRPeak, 'f', -1, 64))
		w.selectHDRAlgorithm.SetSelectedIndex(cfg.HDRAlgorithm)
		w.entryHDRDesat.SetText(strconv.FormatFloat(cfg.HDRDesat, 'f', -1, 64))
	}
	w.updatingHDR = false

	// 可用性：解析中、或已经被自动识别（此时用不到手动参数）都禁用
	items := []fyne.Disableable{w.checkHDR, w.entryHDRPeak, w.selectHDRAlgorithm, w.entryHDRDesat, w.buttonHDRApply}
	for _, item := range items {
		if detected || loading {
			item.Disable()
		} else {
			w.enableIfUnlocked(item)
		}
	}
}

// applyHDRSetting 应用 HDR 设置：先把配置同步给管理器，再重新解析视频。
// 之所以要“确定”按钮，是因为解析一次要好几秒，边打字边解析会很难受。
func (w *RotaenoEditerWindow) applyHDRSetting() {
	w.applyConfig()
	if w.config.InputFile == "" {
		w.labelReadingStatus.SetText("HDR 设置已保存（还没有加载视频）")
		return
	}
	w.restartReading("HDR 设置已改变，正在重新解析视频…")
}

// restartReading 重新解析当前视频：重置进度、进入解析状态。
// 选新视频、改旋转方向、改 HDR 设置都会走这里。
func (w *RotaenoEditerWindow) restartReading(statusText string) bool {
	w.labelReadingStatus.SetText(statusText)
	w.buttonOutput.Disable()
	w.progressReading.SetValue(0)
	w.progressReading.Show()
	w.sliderFrame.Min = 0
	w.sliderFrame.SetValue(0)
	w.sliderFrame.Max = 0
	w.sliderFrame.Refresh()
	// 先把控件锁上再开解析：InitVideo 里要同步探测一遍 ffprobe（几百毫秒），
	// 这一段也算“视频读取中”，不能让用户在这时候改旋转方向或 HDR 设置
	w.startingRead = true
	w.refreshLoadingState()
	err := w.videoManager.InitVideo(w.config.InputFile)
	w.startingRead = false
	w.refreshLoadingState()
	if err != nil {
		w.labelReadingStatus.SetText(err.Error())
		return false
	}
	w.buttonSelectVideo.SetText("停止解析")
	w.buttonSelectVideo.OnTapped = func() {
		w.stopVideo()
	}
	w.highlightSelectVideo(false)
	return true
}

// saveConfig 把当前配置写入配置文件
func (w *RotaenoEditerWindow) saveConfig() {
	if err := saveEditerConfig(w.configPath, w.config); err != nil {
		w.log.Error("save config failed: %s", err.Error())
	}
}

// buildTips 构建左下角的 tip 文本，并按固定间隔轮换
func (w *RotaenoEditerWindow) buildTips() {
	w.labelTips = widget.NewLabel("tip: " + tips[0])
	go func() {
		for {
			select {
			case <-w.stopChan:
				return
			case <-time.After(15 * time.Second):
			}
			text := tips[rand.Intn(len(tips))]
			fyne.Do(func() {
				w.labelTips.SetText("tip: " + text)
			})
		}
	}()
}

// buildVideoPanel 构建左侧的预览区域
func (w *RotaenoEditerWindow) buildVideoPanel() {
	// 默认显示一张纯灰色占位图
	placeholder := image.NewRGBA(image.Rect(0, 0, 16, 9))
	gray := image.NewUniform(color.RGBA{R: 128, G: 128, B: 128, A: 255})
	draw.Draw(placeholder, placeholder.Bounds(), gray, image.Point{}, draw.Src)
	w.videoImage = canvas.NewImageFromImage(placeholder)
	w.videoImage.FillMode = canvas.ImageFillContain

	w.labelCurrentTime = widget.NewLabel("00:00.000")
	w.labelTotalTime = widget.NewLabel("00:00.000")
	w.labelCurrentFrame = widget.NewLabel("-")
	w.labelTotalFrame = widget.NewLabel("-")
	w.labelReadingStatus = widget.NewLabel("尚未加载视频")
	w.labelOutputStatus = widget.NewLabel("")

	w.sliderFrame = widget.NewSlider(0, 0)
	w.sliderFrame.Step = 1
	w.sliderFrame.OnChanged = func(value float64) {
		frame := int(value)
		if frame < 1 {
			w.labelCurrentFrame.SetText("-")
		} else {
			w.labelCurrentFrame.SetText(strconv.Itoa(frame))
		}
		w.videoManager.GetFrame(frame)
	}
	w.buttonLeft = widget.NewButton("<", func() {
		frame := w.sliderFrame.Value
		if frame > 1 {
			w.sliderFrame.SetValue(frame - 1)
		}
	})
	w.buttonRight = widget.NewButton(">", func() {
		frame := w.sliderFrame.Value
		if frame < w.sliderFrame.Max {
			w.sliderFrame.SetValue(frame + 1)
		}
	})
	w.addEditable(w.buttonLeft)
	w.addEditable(w.buttonRight)
	w.addEditable(w.sliderFrame)

	// 解析进度条：解析期间显示，解析完成后隐藏
	w.progressReading = widget.NewProgressBar()
	w.progressReading.Hide()
	// 预览：主视频加载完之后才能点（在解析进度回调里开启）
	w.buttonPreview = widget.NewButton("预览", func() {
		w.openPreviewDialog()
	})
	w.buttonPreview.Disable()
	w.progressPreview = widget.NewProgressBar()
	w.progressPreview.Hide()

	timeRow := container.NewBorder(nil, nil, w.labelCurrentTime, w.labelTotalTime)
	frameRow := container.NewHBox(w.labelCurrentFrame, widget.NewLabel("/"), w.labelTotalFrame, w.labelReadingStatus)
	w.containerVideo = container.NewBorder(
		nil,
		container.NewVBox(
			container.NewBorder(timeRow, frameRow, w.buttonLeft, w.buttonRight, w.sliderFrame),
			w.progressReading,
			w.progressPreview,
			container.NewHBox(w.buttonPreview, w.labelOutputStatus),
		),
		nil, nil,
		w.videoImage,
	)
}

// buildConfigPanels 构建右侧的配置面板（裁切已经并到视频设置里，HDR 单独一个页签放在最后）
func (w *RotaenoEditerWindow) buildConfigPanels() {
	w.panels = []*fyne.Container{
		w.buildVideoSettings(),
		w.buildBackgroundSettings(),
		w.buildCircleSettings(),
		w.buildTrailSettings(),
		w.buildAudioSettings(),
		w.buildHDRSettings(),
	}
	w.scrollConfig = container.NewVScroll(w.panels[0])
}

// buildVideoSettings 构建“视频设置”面板
func (w *RotaenoEditerWindow) buildVideoSettings() *fyne.Container {
	cfg := &w.config.VideoConfig
	w.buttonSelectVideo = widget.NewButton("选择视频", func() {
		w.selectVideo()
	})
	// 还没加载视频时把按钮高亮，提示用户第一步是点它
	w.buttonSelectVideo.Importance = widget.HighImportance
	w.addEditable(w.buttonSelectVideo)
	// 未加载视频时不显示文件名（配置文件里记住的路径只用来做文件对话框的默认目录）
	w.labelSelectedVideo = widget.NewLabel("")

	shrinkRow, shrinkEntry := w.numberRow("自动缩放 / 淡化时长：", func() float64 {
		return cfg.VideoConfig.ShrinkTime
	}, func(value float64) {
		cfg.VideoConfig.ShrinkTime = value
		w.applyConfig()
	}, 0, 30, "s")
	// 自动缩放和自动淡化互斥，共用上面这一个时长；两个都不开时禁用时长输入
	syncEdgeDuration := func() {
		if cfg.VideoConfig.Shrink || cfg.VideoConfig.Fade {
			w.enableIfUnlocked(shrinkEntry)
		} else {
			shrinkEntry.Disable()
		}
	}
	var fadeCheck *widget.Check
	shrinkCheck := w.checkBox("视频开头结尾自动缩放", cfg.VideoConfig.Shrink, func(checked bool) {
		cfg.VideoConfig.Shrink = checked
		if checked && cfg.VideoConfig.Fade {
			cfg.VideoConfig.Fade = false
			fadeCheck.Checked = false
			fadeCheck.Refresh()
		}
		syncEdgeDuration()
		w.applyConfig()
	})
	fadeCheck = w.checkBox("视频开头结尾自动淡化", cfg.VideoConfig.Fade, func(checked bool) {
		cfg.VideoConfig.Fade = checked
		if checked && cfg.VideoConfig.Shrink {
			cfg.VideoConfig.Shrink = false
			shrinkCheck.Checked = false
			shrinkCheck.Refresh()
		}
		syncEdgeDuration()
		w.applyConfig()
	})
	syncEdgeDuration()
	// 原视频旋转：一次性单选，不是可叠加的操作
	rotateSelect := widget.NewSelect(videoRotateNames, nil)
	rotateSelect.OnChanged = func(selected string) {
		for index, name := range videoRotateNames {
			if name != selected {
				continue
			}
			if cfg.VideoConfig.Rotate == videoRotateValues[index] {
				return
			}
			cfg.VideoConfig.Rotate = videoRotateValues[index]
			w.applyConfig()
			// 旋转会改变四角色块的位置，所以必须按新方向重新解析一遍角度
			w.reloadVideoForRotation()
			return
		}
	}
	for index, angle := range videoRotateValues {
		if angle == cfg.VideoConfig.Rotate {
			rotateSelect.SetSelectedIndex(index)
		}
	}
	w.addEditable(rotateSelect)
	w.selectRotate = rotateSelect

	// 裁切环（原来单独一个面板，现在并进视频设置）
	cutRadiusRow, _ := w.numberRow("裁切半径：", func() float64 {
		return cfg.CutConfig.Radius
	}, func(value float64) {
		cfg.CutConfig.Radius = value
		w.applyConfig()
	}, 0, 20000, "px")

	widthRow, _ := w.numberRow("输出视频宽度：", func() float64 {
		return float64(cfg.GlobalConfig.Width)
	}, func(value float64) {
		cfg.GlobalConfig.Width = int(value)
		w.applyConfig()
	}, 16, 8192, "px")
	heightRow, _ := w.numberRow("输出视频高度：", func() float64 {
		return float64(cfg.GlobalConfig.Height)
	}, func(value float64) {
		cfg.GlobalConfig.Height = int(value)
		w.applyConfig()
	}, 16, 8192, "px")
	scaleRow, _ := w.numberRow("视频缩放倍率：", func() float64 {
		return cfg.VideoConfig.Scale
	}, func(value float64) {
		cfg.VideoConfig.Scale = value
		w.applyConfig()
	}, 0.01, 20, "")
	alphaRow, _ := w.numberRow("视频透明度：", func() float64 {
		return float64(cfg.VideoConfig.A)
	}, func(value float64) {
		cfg.VideoConfig.A = uint8(value)
		w.applyConfig()
	}, 0, 255, "(0-255)")
	volumeRow, _ := w.numberRow("主视频音量：", func() float64 {
		return cfg.VideoConfig.Volume * 100
	}, func(value float64) {
		cfg.VideoConfig.Volume = value / 100
		w.applyConfig()
	}, 0, 200, "%")
	centerXRow, _ := w.numberRow("中心点偏移 X：", func() float64 {
		return cfg.VideoConfig.CenterX
	}, func(value float64) {
		cfg.VideoConfig.CenterX = value
		w.applyConfig()
	}, -100000, 100000, "px")
	centerYRow, _ := w.numberRow("中心点偏移 Y：", func() float64 {
		return cfg.VideoConfig.CenterY
	}, func(value float64) {
		cfg.VideoConfig.CenterY = value
		w.applyConfig()
	}, -100000, 100000, "px")

	return container.NewVBox(
		widthRow,
		heightRow,
		container.NewHBox(w.buttonSelectVideo, w.labelSelectedVideo),
		widget.NewLabel("旋转原视频："),
		rotateSelect,
		scaleRow,
		alphaRow,
		volumeRow,
		centerXRow,
		centerYRow,
		shrinkCheck,
		fadeCheck,
		shrinkRow,
		widget.NewSeparator(),
		widget.NewLabelWithStyle("裁切", fyne.TextAlignLeading, fyne.TextStyle{Bold: true}),
		w.checkBox("启用裁切环（裁掉原视频超出圆环外的部分）", cfg.CutConfig.Enable, func(checked bool) {
			cfg.CutConfig.Enable = checked
			w.applyConfig()
		}),
		cutRadiusRow,
	)
}

// buildHDRSettings 构建“HDR还原”面板。
// HDR 画面直接按 SDR 解释会整体压暗，四角色块也跟着读不出角度。
// 能自动识别出 HDR 类型时按 mp4 里的元数据还原（勾选框勾上并禁用）；
// 识别不到时由用户勾选、调参数，改完点“确定”才生效（要重新解析视频）。
func (w *RotaenoEditerWindow) buildHDRSettings() *fyne.Container {
	cfg := &w.config.VideoConfig
	// 面板顶部那行说明当前是“已自动还原”还是“可能需要手动还原”
	w.labelHDRStatus = widget.NewLabel("")
	// 提示文字比较长，让它自动换行，避免把面板撑宽
	w.labelHDRStatus.Wrapping = fyne.TextWrapWord

	w.checkHDR = widget.NewCheck("HDR 还原为 SDR", func(checked bool) {
		if w.updatingHDR {
			return // 程序自己在刷新控件状态，不要把显示值写回配置
		}
		cfg.VideoConfig.HDRToSDR = checked
	})
	w.checkHDR.SetChecked(cfg.VideoConfig.HDRToSDR)

	peakRow, peakEntry := w.numberRow("峰值亮度：", func() float64 {
		return cfg.VideoConfig.HDRPeak
	}, func(value float64) {
		if w.updatingHDR {
			return
		}
		cfg.VideoConfig.HDRPeak = value
	}, 50, 4000, "nit")
	w.entryHDRPeak = peakEntry

	w.selectHDRAlgorithm = widget.NewSelect(hdrAlgorithmNames, func(selected string) {
		if w.updatingHDR {
			return
		}
		for index, name := range hdrAlgorithmNames {
			if name == selected {
				cfg.VideoConfig.HDRAlgorithm = index
			}
		}
	})
	w.selectHDRAlgorithm.SetSelectedIndex(cfg.VideoConfig.HDRAlgorithm)

	desatRow, desatEntry := w.numberRow("去饱和强度：", func() float64 {
		return cfg.VideoConfig.HDRDesat
	}, func(value float64) {
		if w.updatingHDR {
			return
		}
		cfg.VideoConfig.HDRDesat = value
	}, 0, 3, "(0-3)")
	w.entryHDRDesat = desatEntry

	w.buttonHDRApply = widget.NewButton("确定", func() {
		w.applyHDRSetting()
	})
	w.addEditable(w.buttonHDRApply)

	return container.NewVBox(
		w.labelHDRStatus,
		w.checkHDR,
		peakRow,
		widget.NewLabel("色调映射算法："),
		w.selectHDRAlgorithm,
		desatRow,
		container.NewHBox(w.buttonHDRApply, widget.NewLabel("改完点这里才会生效")),
		widget.NewSeparator(),
		widget.NewLabel("说明：\n1. HDR 视频按 SDR 解释会整体压暗，\n   四角色块也会跟着变暗，\n   导致旋转矫正失效。\n2. 能自动识别出 HDR 类型时\n   （PQ / HLG）会按视频内的元数据\n   还原，此时参数不可调。\n3. 识别不到时勾选上面的选项，\n   再按画面调下面三个参数，\n   点「确定」后重新解析视频生效。\n4. 峰值亮度调小画面更亮、调大更暗。"),
	)
}

// buildBackgroundSettings 构建“背景设置”面板。
// 纯色底不提供透明度（最终视频没有透明通道），背景图 / 背景视频可以单独调透明度和缩放方式。
// 背景图与背景视频互斥（也可以都不选）；透明度、填充方式、平移、缩放这些参数两者共用。
func (w *RotaenoEditerWindow) buildBackgroundSettings() *fyne.Container {
	cfg := &w.config.VideoConfig
	// 纯色底只需要 RGB，A 恒为 255
	colorRows := w.colorRows(func() Color {
		return cfg.BackgroundConfig.Color
	}, func(c Color) {
		c.A = 255
		cfg.BackgroundConfig.Color = c
		w.applyConfig()
	})
	colorRows = colorRows[:3]

	w.labelSelectedPic = widget.NewLabel(filepath.Base(cfg.BackgroundConfig.FilePath))
	w.buttonSelectPic = widget.NewButton("选择图片", func() {
		w.selectBackgroundPicture()
	})
	w.addEditable(w.buttonSelectPic)
	// 背景视频和主视频一样：启动时不自动加载上一次的，选过之后才显示文件名
	w.labelSelectedBgVideo = widget.NewLabel("")
	w.buttonSelectBgVideo = widget.NewButton("选择背景视频", func() {
		w.selectBackgroundVideo()
	})
	w.addEditable(w.buttonSelectBgVideo)

	alphaRow, alphaEntry := w.numberRow("背景透明度：", func() float64 {
		return float64(cfg.BackgroundConfig.ImageAlpha)
	}, func(value float64) {
		cfg.BackgroundConfig.ImageAlpha = uint8(value)
		w.applyConfig()
	}, 0, 255, "(0-255)")
	xRow, xEntry := w.numberRow("水平平移：", func() float64 {
		return cfg.BackgroundConfig.XOffset
	}, func(value float64) {
		cfg.BackgroundConfig.XOffset = value
		w.applyConfig()
	}, -100000, 100000, "px")
	yRow, yEntry := w.numberRow("竖直平移：", func() float64 {
		return cfg.BackgroundConfig.YOffset
	}, func(value float64) {
		cfg.BackgroundConfig.YOffset = value
		w.applyConfig()
	}, -100000, 100000, "px")
	scaleRow, scaleEntry := w.numberRow("缩放倍率：", func() float64 {
		return cfg.BackgroundConfig.Scale
	}, func(value float64) {
		cfg.BackgroundConfig.Scale = value
		w.applyConfig()
	}, 0.01, 500, "")

	offsetRow, offsetEntry := w.numberRow("视频偏移：", func() float64 {
		return cfg.BackgroundConfig.VideoOffset
	}, func(value float64) {
		cfg.BackgroundConfig.VideoOffset = value
		w.applyConfig()
	}, -100000, 100000, "s")
	w.entryVideoOffset = offsetEntry
	w.buttonAlignGuide = widget.NewButton("对齐向导", func() {
		w.openAlignGuide()
	})
	w.addEditable(w.buttonAlignGuide)
	bgVolumeRow, bgVolumeEntry := w.numberRow("背景视频音量：", func() float64 {
		return cfg.BackgroundConfig.VideoVolume * 100
	}, func(value float64) {
		cfg.BackgroundConfig.VideoVolume = value / 100
		w.applyConfig()
	}, 0, 200, "%")

	// 只有“手动调整”时才能改偏移与倍率
	setFreeEnabled := func(enabled bool) {
		for _, entry := range []*widget.Entry{xEntry, yEntry, scaleEntry} {
			if enabled {
				w.enableIfUnlocked(entry)
			} else {
				entry.Disable()
			}
		}
	}

	fillSelect := widget.NewSelect(backgroundFillModeNames, nil)
	fillSelect.OnChanged = func(selected string) {
		for index, name := range backgroundFillModeNames {
			if name == selected {
				cfg.BackgroundConfig.FillMode = BackgroundFillMode(index)
			}
		}
		setFreeEnabled(cfg.BackgroundConfig.FillMode == BackGroundFillModeFree)
		w.applyConfig()
	}
	w.addEditable(fillSelect)

	// 时间线以哪个视频为准（没加载的那个会被忽略，实际按已加载的视频来）
	timelineSelect := widget.NewSelect([]string{"以主视频为准", "以背景视频为准"}, nil)
	timelineSelect.Selected = "以主视频为准"
	timelineSelect.OnChanged = func(selected string) {
		from := 0
		if selected == "以背景视频为准" {
			from = 1
		}
		if cfg.BackgroundConfig.TimelineFrom == from {
			return
		}
		cfg.BackgroundConfig.TimelineFrom = from
		w.applyConfig()
	}
	if cfg.BackgroundConfig.TimelineFrom == 1 {
		timelineSelect.Selected = "以背景视频为准"
	}
	w.selectTimeline = timelineSelect
	w.addEditable(timelineSelect)

	// 背景层（图片或视频）相关的控件统一启用/禁用
	syncBackgroundEnabled := func() {
		imageOn := cfg.BackgroundConfig.ImageEnable
		videoOn := cfg.BackgroundConfig.VideoEnable
		if imageOn {
			w.enableIfUnlocked(w.buttonSelectPic)
		} else {
			w.buttonSelectPic.Disable()
		}
		for _, entry := range []*widget.Entry{offsetEntry, bgVolumeEntry} {
			if videoOn {
				w.enableIfUnlocked(entry)
			} else {
				entry.Disable()
			}
		}
		if videoOn {
			w.enableIfUnlocked(w.buttonSelectBgVideo)
			w.enableIfUnlocked(w.buttonAlignGuide)
		} else {
			w.buttonSelectBgVideo.Disable()
			w.buttonAlignGuide.Disable()
		}
		if imageOn || videoOn {
			w.enableIfUnlocked(fillSelect)
			w.enableIfUnlocked(alphaEntry)
			setFreeEnabled(cfg.BackgroundConfig.FillMode == BackGroundFillModeFree)
		} else {
			fillSelect.Disable()
			alphaEntry.Disable()
			setFreeEnabled(false)
		}
	}

	// 先建好两个复选框（这时 OnChanged 还是 nil），再把回调挂上：
	// 回调里会去改对方的勾选状态，必须两个控件都已经存在
	imageCheck := w.checkBox("启用背景图（叠在纯色底上面）", cfg.BackgroundConfig.ImageEnable, nil)
	w.checkBgVideo = w.checkBox("启用背景视频（叠在纯色底上面）", cfg.BackgroundConfig.VideoEnable, nil)
	imageCheck.OnChanged = func(checked bool) {
		cfg.BackgroundConfig.ImageEnable = checked
		if checked {
			// 图片和视频互斥
			if cfg.BackgroundConfig.VideoEnable {
				cfg.BackgroundConfig.VideoEnable = false
				w.checkBgVideo.Checked = false
				w.checkBgVideo.Refresh()
			}
			// 以背景视频为准时改选图片 → 自动回到以主视频为准（时间线会重建）
			if cfg.BackgroundConfig.TimelineFrom == 1 {
				cfg.BackgroundConfig.TimelineFrom = 0
				w.selectTimeline.Selected = "以主视频为准"
				w.selectTimeline.Refresh()
			}
		}
		syncBackgroundEnabled()
		w.applyConfig()
	}
	w.checkBgVideo.OnChanged = func(checked bool) {
		cfg.BackgroundConfig.VideoEnable = checked
		if checked {
			if cfg.BackgroundConfig.ImageEnable {
				cfg.BackgroundConfig.ImageEnable = false
				imageCheck.Checked = false
				imageCheck.Refresh()
			}
		} else if cfg.BackgroundConfig.TimelineFrom == 1 {
			// 取消启用背景视频后自动回到以主视频为准
			cfg.BackgroundConfig.TimelineFrom = 0
			w.selectTimeline.Selected = "以主视频为准"
			w.selectTimeline.Refresh()
		}
		syncBackgroundEnabled()
		w.applyConfig()
	}
	// 先把界面状态和配置对齐，再挂回调（checkBox 创建时 SetChecked 会触发一次回调）
	imageCheck.Checked = cfg.BackgroundConfig.ImageEnable
	w.checkBgVideo.Checked = cfg.BackgroundConfig.VideoEnable
	imageCheck.Refresh()
	w.checkBgVideo.Refresh()

	content := []fyne.CanvasObject{
		widget.NewLabel("纯色底颜色："),
	}
	content = append(content, colorRows...)
	content = append(content,
		widget.NewSeparator(),
		imageCheck,
		container.NewHBox(w.buttonSelectPic, w.labelSelectedPic),
		w.checkBgVideo,
		container.NewHBox(w.buttonSelectBgVideo, w.labelSelectedBgVideo),
		offsetRow,
		w.buttonAlignGuide,
		bgVolumeRow,
		widget.NewSeparator(),
		widget.NewLabel("时间线（输出时长和帧率）以哪个视频为准："),
		timelineSelect,
		widget.NewSeparator(),
		alphaRow,
		widget.NewLabel("背景缩放方式："),
		fillSelect,
		xRow,
		yRow,
		scaleRow,
	)

	// 依据当前配置初始化界面状态（回调里会顺带处理好各控件的可用状态）
	if int(cfg.BackgroundConfig.FillMode) >= 0 && int(cfg.BackgroundConfig.FillMode) < len(backgroundFillModeNames) {
		fillSelect.SetSelectedIndex(int(cfg.BackgroundConfig.FillMode))
	}
	syncBackgroundEnabled()
	return container.NewVBox(content...)
}

// buildCircleSettings 构建“圆环设置”面板
func (w *RotaenoEditerWindow) buildCircleSettings() *fyne.Container {
	cfg := &w.config.VideoConfig.CircleConfig
	colorRows := w.colorRows(func() Color { return cfg.Color }, func(c Color) {
		cfg.Color = c
		w.applyConfig()
	})
	radiusRow, _ := w.numberRow("半径：", func() float64 {
		return cfg.Radius
	}, func(value float64) {
		cfg.Radius = value
		w.applyConfig()
	}, 0, 20000, "px")
	widthRow, _ := w.numberRow("宽度：", func() float64 {
		return cfg.Width
	}, func(value float64) {
		cfg.Width = value
		w.applyConfig()
	}, 0, 2000, "px")
	content := []fyne.CanvasObject{
		w.checkBox("启用圆环", cfg.Enable, func(checked bool) {
			cfg.Enable = checked
			w.applyConfig()
		}),
		w.checkBox("显示在视频上方（不勾选则显示在视频下方）", cfg.AboveVideo, func(checked bool) {
			cfg.AboveVideo = checked
			w.applyConfig()
		}),
		radiusRow,
		widthRow,
		widget.NewLabel("颜色（A 为透明度）："),
	}
	content = append(content, colorRows...)
	return container.NewVBox(content...)
}

// buildTrailSettings 构建“轨迹设置”面板
func (w *RotaenoEditerWindow) buildTrailSettings() *fyne.Container {
	cfg := &w.config.VideoConfig.TrailConfig
	colorRows := w.colorRows(func() Color { return cfg.Color }, func(c Color) {
		cfg.Color = c
		w.applyConfig()
	})
	radiusRow, _ := w.numberRow("起始半径：", func() float64 {
		return cfg.Radius
	}, func(value float64) {
		cfg.Radius = value
		w.applyConfig()
	}, 0, 20000, "px")
	maxRadiusRow, _ := w.numberRow("最大半径：", func() float64 {
		return cfg.MaxRadius
	}, func(value float64) {
		cfg.MaxRadius = value
		w.applyConfig()
	}, 0, 20000, "px")
	speedRow, _ := w.numberRow("扩散速度：", func() float64 {
		return cfg.Speed
	}, func(value float64) {
		cfg.Speed = value
		w.applyConfig()
	}, 0, 20000, "px/s")
	widthRow, _ := w.numberRow("线宽：", func() float64 {
		return cfg.Width
	}, func(value float64) {
		cfg.Width = value
		w.applyConfig()
	}, 0, 500, "px")
	content := []fyne.CanvasObject{
		w.checkBox("启用旋转轨迹", cfg.Enable, func(checked bool) {
			cfg.Enable = checked
			w.applyConfig()
		}),
		w.checkBox("显示在视频上方（不勾选则显示在视频下方）", cfg.AboveVideo, func(checked bool) {
			cfg.AboveVideo = checked
			w.applyConfig()
		}),
		radiusRow,
		maxRadiusRow,
		speedRow,
		widthRow,
		widget.NewLabel("颜色（A 为透明度）："),
	}
	content = append(content, colorRows...)
	return container.NewVBox(content...)
}

// buildAudioSettings 构建“音频可视化”面板
func (w *RotaenoEditerWindow) buildAudioSettings() *fyne.Container {
	cfg := &w.config.VideoConfig.AudioConfig
	w.audioRingBox = container.NewVBox()
	w.buttonAddAudioRing = widget.NewButton("添加一个音频环", func() {
		rings := cfg.Rings
		if len(rings) > 0 {
			rings = append(rings, rings[len(rings)-1])
		} else {
			rings = append(rings, defaultAudioRings()[0])
		}
		cfg.Rings = rings
		w.applyConfig()
		w.buildAudioRings()
	})
	w.addEditable(w.buttonAddAudioRing)
	w.buildAudioRings()
	return container.NewVBox(
		w.checkBox("启用音频可视化", cfg.Enable, func(checked bool) {
			cfg.Enable = checked
			w.applyConfig()
		}),
		w.buttonAddAudioRing,
		w.audioRingBox,
	)
}

// buildAudioRings 根据当前配置重新生成音频环的编辑界面。
// 这里创建的控件全部登记到 dynamicEditables，避免界面反复重建时静态列表无限增长。
func (w *RotaenoEditerWindow) buildAudioRings() {
	w.dynamicEditables = w.dynamicEditables[:0]
	w.audioRingBox.RemoveAll()
	w.editableTarget = &w.dynamicEditables
	defer func() {
		w.editableTarget = nil
	}()

	rings := &w.config.VideoConfig.AudioConfig.Rings
	if len(*rings) == 0 {
		w.audioRingBox.Add(widget.NewLabel("还没有任何音频环，点击上方按钮添加。"))
		return
	}
	items := make([]*widget.AccordionItem, 0, len(*rings))
	for index := range *rings {
		i := index
		ring := func() *AudioRingConfig {
			return &(*rings)[i]
		}
		radiusRow, _ := w.numberRow("半径：", func() float64 {
			return ring().Radius
		}, func(value float64) {
			ring().Radius = value
			w.applyConfig()
		}, -20000, 20000, "px")
		heightRow, _ := w.numberRow("高度（负值向内）：", func() float64 {
			return ring().Height
		}, func(value float64) {
			ring().Height = value
			w.applyConfig()
		}, -20000, 20000, "px")
		lowRow, _ := w.numberRow("最低频率：", func() float64 {
			return ring().LowHz
		}, func(value float64) {
			ring().LowHz = value
			w.applyConfig()
		}, 1, audioMaxHz, "Hz")
		highRow, _ := w.numberRow("最高频率：", func() float64 {
			return ring().HighHz
		}, func(value float64) {
			ring().HighHz = value
			w.applyConfig()
		}, 1, audioMaxHz, "Hz")
		// 频率分布方向跟着最低/最高频率放，因为这三项描述的都是“频率怎么铺在环上”
		clockwiseRadio := widget.NewRadioGroup([]string{"顺时针分布", "逆时针分布"}, nil)
		clockwiseRadio.Horizontal = true
		clockwiseRadio.OnChanged = func(selected string) {
			ring().Clockwise = selected == "顺时针分布"
			w.applyConfig()
		}
		if ring().Clockwise {
			clockwiseRadio.Selected = "顺时针分布"
		} else {
			clockwiseRadio.Selected = "逆时针分布"
		}
		w.addEditable(clockwiseRadio)
		segmentRow, _ := w.numberRow("分段数：", func() float64 {
			return float64(ring().Segments)
		}, func(value float64) {
			ring().Segments = int(value)
			w.applyConfig()
		}, 2, 720, "")
		angleRow, _ := w.numberRow("起始角度：", func() float64 {
			return ring().StartAngle
		}, func(value float64) {
			ring().StartAngle = value
			w.applyConfig()
		}, -3600, 3600, "度")
		rotateRow, _ := w.numberRow("旋转速度：", func() float64 {
			return ring().RotateSpeed
		}, func(value float64) {
			ring().RotateSpeed = value
			w.applyConfig()
		}, -3600, 3600, "度/秒")
		widthRow, _ := w.numberRow("线宽/柱宽：", func() float64 {
			return ring().Width
		}, func(value float64) {
			ring().Width = value
			w.applyConfig()
		}, 0, 500, "px")
		fallRow, _ := w.numberRow("缓降时长：", func() float64 {
			return ring().Fall
		}, func(value float64) {
			ring().Fall = value
			w.applyConfig()
		}, 0, 60, "秒(0=不缓降)")
		gainRow, _ := w.numberRow("音量增益：", func() float64 {
			return ring().Gain
		}, func(value float64) {
			ring().Gain = value
			w.applyConfig()
		}, 0.01, 100, "倍")
		// 显示类型用下拉框，方便以后加更多类型
		displaySelect := widget.NewSelect(audioDisplayNames, nil)
		displaySelect.OnChanged = func(selected string) {
			for index, name := range audioDisplayNames {
				if name == selected {
					ring().Display = index
				}
			}
			w.applyConfig()
		}
		displaySelect.SetSelectedIndex(ring().Display)
		w.addEditable(displaySelect)
		colorRows := w.colorRows(func() Color { return ring().Color }, func(c Color) {
			ring().Color = c
			w.applyConfig()
		})
		deleteButton := widget.NewButton("删除此环", func() {
			all := (*rings)
			if i < len(all) {
				// 用三下标切片避免删除时影响原数组
				(*rings) = append(all[:i:i], all[i+1:]...)
			}
			w.applyConfig()
			w.buildAudioRings()
		})
		w.addEditable(deleteButton)
		content := []fyne.CanvasObject{
			radiusRow, heightRow, lowRow, highRow,
			widget.NewLabel("频率分布方向："), clockwiseRadio,
			segmentRow, angleRow, rotateRow, widthRow, fallRow, gainRow,
			widget.NewLabel("显示类型："), displaySelect,
			widget.NewLabel("颜色（A 为透明度）："),
		}
		content = append(content, colorRows...)
		content = append(content, deleteButton)
		items = append(items, widget.NewAccordionItem(fmt.Sprintf("环 %d", i+1), container.NewVBox(content...)))
	}
	accordion := widget.NewAccordion(items...)
	accordion.Open(0)
	w.audioRingBox.Add(accordion)
}

// buildLayout 组装整个窗口
func (w *RotaenoEditerWindow) buildLayout() {
	// 顶部两排分类按钮
	var rows []fyne.CanvasObject
	for start := 0; start < len(configPanelNames); start += 3 {
		end := start + 3
		if end > len(configPanelNames) {
			end = len(configPanelNames)
		}
		buttons := []fyne.CanvasObject{}
		for index := start; index < end; index++ {
			i := index
			button := widget.NewButton(configPanelNames[i], func() {
				w.showPanel(i)
			})
			w.tabButtons = append(w.tabButtons, button)
			w.addEditable(button)
			buttons = append(buttons, button)
		}
		rows = append(rows, container.NewGridWithColumns(3, buttons...))
	}
	tabBox := container.NewVBox(rows...)

	w.buttonOutput = widget.NewButton("输出视频", func() {
		w.toggleOutput()
	})
	w.buttonOutput.Disable()

	w.containerConfig = container.NewBorder(tabBox, w.buttonOutput, nil, nil, w.scrollConfig)
	w.showPanel(0)

	split := container.NewHSplit(w.containerVideo, w.containerConfig)
	split.SetOffset(0.60)
	w.window.SetContent(container.NewBorder(nil, w.labelTips, nil, nil, split))
}

// showPanel 切换右侧显示的配置面板
func (w *RotaenoEditerWindow) showPanel(index int) {
	if index < 0 || index >= len(w.panels) {
		return
	}
	w.scrollConfig.Content = w.panels[index]
	w.scrollConfig.Refresh()
	for i, button := range w.tabButtons {
		if i == index {
			button.Disable()
		} else {
			w.enableIfUnlocked(button)
		}
	}
}

// ---------------------------------------------------------------- 选择文件

// reloadVideoForRotation 旋转方向改了以后按新方向重新解析视频。
// 四角色块的位置随旋转变化，所以角度必须重新读；时间戳和音频也一起重来，
// 整体只要几秒钟（时间戳走 packet 索引、音频是并行解码的）。
func (w *RotaenoEditerWindow) reloadVideoForRotation() {
	if w.config.InputFile == "" {
		return
	}
	w.restartReading("旋转方向已改变，正在重新解析视频…")
}

// selectVideo 选择要处理的视频
func (w *RotaenoEditerWindow) selectVideo() {
	fileOpen := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
		if err != nil {
			w.log.Error("open select video window failed: %s", err.Error())
			dialog.ShowError(fmt.Errorf("打开窗口失败"), w.window)
			return
		}
		if reader == nil {
			return // 用户取消选择
		}
		defer reader.Close()

		w.config.InputFile = pickedFilePath(reader)
		if mobileMedia {
			// 手机端输入文件是临时拷贝，默认输出名用选择器里的原文件名，别把临时前缀带进去
			inputName := reader.URI().Name()
			w.config.OutputFile = strings.TrimSuffix(inputName, filepath.Ext(inputName)) + "_edit.mp4"
		} else {
			w.config.OutputFile = strings.TrimSuffix(w.config.InputFile, filepath.Ext(w.config.InputFile)) + "_edit.mp4"
		}
		w.labelSelectedVideo.SetText(filepath.Base(w.config.InputFile))
		w.saveConfig()
		w.restartReading("正在解析视频…")
	}, w.window)
	fileOpen.SetFilter(storage.NewExtensionFileFilter([]string{".mp4", ".m4a", ".avi", ".wmv", ".mov", ".flv", ".mkv"}))
	if w.config.InputFile != "" {
		if defaultDir, err := storage.ListerForURI(storage.NewFileURI(filepath.Dir(w.config.InputFile))); err == nil {
			fileOpen.SetLocation(defaultDir)
		}
	}
	fileOpen.Show()
}

// stopVideo 停止解析当前视频
func (w *RotaenoEditerWindow) stopVideo() {
	w.videoManager.StopReading()
	w.buttonSelectVideo.SetText("选择视频")
	w.buttonSelectVideo.OnTapped = func() {
		w.selectVideo()
	}
	w.labelReadingStatus.SetText("已停止解析视频")
	w.progressReading.Hide()
	w.highlightSelectVideo(true)
}

// selectBackgroundPicture 选择背景图片
func (w *RotaenoEditerWindow) selectBackgroundPicture() {
	fileOpen := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
		if err != nil {
			w.log.Error("open get picture window failed: %s", err.Error())
			dialog.ShowError(fmt.Errorf("打开窗口失败"), w.window)
			return
		}
		if reader == nil {
			return
		}
		defer reader.Close()

		path := pickedFilePath(reader)
		w.config.VideoConfig.BackgroundConfig.FilePath = path
		w.labelSelectedPic.SetText(filepath.Base(path))
		w.videoManager.SetBackgroundImage(path)
		w.applyConfig()
	}, w.window)
	fileOpen.SetFilter(storage.NewExtensionFileFilter([]string{".png", ".jpg", ".jpeg", ".bmp"}))
	filePath := "."
	if len(w.config.VideoConfig.BackgroundConfig.FilePath) > 0 {
		filePath = filepath.Dir(w.config.VideoConfig.BackgroundConfig.FilePath)
	}
	if defaultDir, err := storage.ListerForURI(storage.NewFileURI(filePath)); err == nil {
		fileOpen.SetLocation(defaultDir)
	}
	fileOpen.Show()
}

// toggleOutput 处理输出按钮：没在输出时选择保存路径并开始输出，正在输出时请求中断
func (w *RotaenoEditerWindow) toggleOutput() {
	if w.videoManager.Outputing() {
		w.videoManager.StopOutput()
		w.labelOutputStatus.SetText("正在中断输出…")
		w.buttonOutput.Disable()
		return
	}
	w.selectOutput()
}

// pickedFilePath 把文件选择器返回的 URI 变成媒体层能用的本地文件路径。
// Android 的选择器给的是 content:// URI（不是磁盘路径），这时把内容拷到程序临时目录里再用。
func pickedFilePath(reader fyne.URIReadCloser) string {
	path := reader.URI().Path()
	if _, err := os.Stat(path); err == nil {
		return path
	}
	name := reader.URI().Name()
	if name == "" {
		name = "picked.bin"
	}
	dst := filepath.Join(os.TempDir(), fmt.Sprintf("rotaeno_%d_%s", time.Now().UnixNano(), name))
	out, err := os.Create(dst)
	if err != nil {
		return path
	}
	defer out.Close()
	if _, err := io.Copy(out, reader); err != nil {
		return path
	}
	return dst
}

// selectOutput 选择保存路径并开始输出
func (w *RotaenoEditerWindow) selectOutput() {
	if mobileMedia {
		// 部分 Android ROM 的文件管理器会忽略 EXTRA_TITLE，自己给文件起名字（例如递增的数字）。
		// 先用程序自己的输入框确定最终文件名，之后无论系统创建出什么名字，都以这个为准。
		defaultName := filepath.Base(w.config.OutputFile)
		if defaultName == "" || defaultName == "." {
			defaultName = "output.mp4"
		}
		entry := widget.NewEntry()
		entry.SetText(defaultName)
		content := container.NewVBox(widget.NewLabel("导出到手机时使用的文件名："), entry)
		dialog.NewCustomConfirm("输出文件名", "确定", "取消", content, func(ok bool) {
			if !ok {
				return
			}
			name := strings.TrimSpace(entry.Text)
			if name == "" {
				dialog.ShowError(errors.New("文件名不能为空"), w.window)
				return
			}
			if !strings.HasSuffix(strings.ToLower(name), ".mp4") {
				name += ".mp4"
			}
			w.desiredOutputName = name
			w.showSaveDialog()
		}, w.window).Show()
		return
	}
	w.showSaveDialog()
}

// showSaveDialog 打开系统的保存位置选择器；手机端使用 desiredOutputName 作为文件名
func (w *RotaenoEditerWindow) showSaveDialog() {
	saveDialog := dialog.NewFileSave(func(writer fyne.URIWriteCloser, err error) {
		// 手机端的保存回调可能在非 UI 线程触发；统一用 fyne.Do 回到主线程后再改界面
		fyne.Do(func() {
			if err != nil {
				w.log.Error("open save video window failed: %s", err.Error())
				dialog.ShowError(fmt.Errorf("打开窗口失败"), w.window)
				return
			}
			if writer == nil {
				return
			}
			if mobileMedia {
				// 手机端保存对话框给的是 content:// 的写入流，不能当文件路径：先输出到临时文件，
				// 输出完成后再把内容拷进用户选的位置（见后面 OutputChan 的处理）。
				path := filepath.Join(os.TempDir(), "rotaeno_output.mp4")
				w.pendingWriter = writer
				w.pendingName = w.desiredOutputName
				if w.pendingName == "" {
					w.pendingName = writer.URI().Name()
					if w.pendingName == "" {
						w.pendingName = "rotaeno_output.mp4"
					}
					if !strings.HasSuffix(strings.ToLower(w.pendingName), ".mp4") {
						w.pendingName += ".mp4"
					}
				}
				w.pendingURI = writer.URI().String()
				actualName := writer.URI().Name()
				if strings.HasPrefix(w.pendingURI, "content://") {
					if n, err := contentDisplayName(w.window, w.pendingURI); err == nil && n != "" {
						actualName = n
					}
				}
				w.pendingActualName = actualName
				w.pendingRename = w.pendingActualName != w.pendingName
				w.log.Info("output save: desired=%q actual=%q rename=%v", w.pendingName, w.pendingActualName, w.pendingRename)
				w.config.OutputFile = w.pendingName
				if err := w.videoManager.StartOutput(path); err != nil {
					w.pendingWriter = nil
					writer.Close()
					dialog.ShowError(err, w.window)
					return
				}
				w.lockEdit()
				w.buttonOutput.SetText("中断输出")
				w.buttonOutput.Enable()
				w.setScreenKeepOn(true)
				w.labelOutputStatus.SetText("正在输出视频…（请保持本页在前台）")
				return
			}
			path := writer.URI().Path()
			writer.Close()
			if !strings.HasSuffix(strings.ToLower(path), ".mp4") {
				// Fyne 的保存对话框会先按用户填的名字建一个空文件（0 字节）；
				// 真正要写的是加了 .mp4 的那个路径，把这个空文件删掉，免得留下一个大小 0 的残留
				os.Remove(path)
				path += ".mp4"
			}
			w.config.OutputFile = path
			if err := w.videoManager.StartOutput(path); err != nil {
				dialog.ShowError(err, w.window)
				return
			}
			w.lockEdit()
			w.buttonOutput.SetText("中断输出")
			w.buttonOutput.Enable()
			w.labelOutputStatus.SetText("正在输出视频…")
		})
	}, w.window)
	saveDialog.SetFilter(storage.NewExtensionFileFilter([]string{".mp4"}))
	if mobileMedia && w.desiredOutputName != "" {
		saveDialog.SetFileName(w.desiredOutputName)
	} else if w.config.OutputFile != "" {
		saveDialog.SetFileName(filepath.Base(w.config.OutputFile))
	}
	if w.config.OutputFile != "" && !mobileMedia {
		if defaultDir, err := storage.ListerForURI(storage.NewFileURI(filepath.Dir(w.config.OutputFile))); err == nil {
			saveDialog.SetLocation(defaultDir)
		}
	}
	saveDialog.Show()
}

// ---------------------------------------------------------------- 界面锁定

// setScreenKeepOn 手机端在输出 / 生成预览期间保持屏幕常亮。
// 屏幕熄灭后 App 会进入后台，Android（尤其国产 ROM）可能直接把进程回收掉，
// 表现就是“输出一段时间后自己闪退、没有任何 crash 日志”。
func (w *RotaenoEditerWindow) setScreenKeepOn(on bool) {
	if !mobileMedia {
		return
	}
	if app := fyne.CurrentApp(); app != nil && app.Driver() != nil {
		app.Driver().SetDisableScreenBlanking(on)
	}
}

// allEditables 返回所有需要在输出期间禁用的控件
func (w *RotaenoEditerWindow) allEditables() []fyne.Disableable {
	all := make([]fyne.Disableable, 0, len(w.editables)+len(w.dynamicEditables))
	all = append(all, w.editables...)
	all = append(all, w.dynamicEditables...)
	return all
}

// lockEdit 输出期间锁定除“中断输出”外的所有控件
func (w *RotaenoEditerWindow) lockEdit() {
	all := w.allEditables()
	w.lockedState = make([]bool, 0, len(all))
	for _, item := range all {
		w.lockedState = append(w.lockedState, item.Disabled())
		item.Disable()
	}
}

// unlockEdit 输出结束后恢复所有控件原来的可用状态
func (w *RotaenoEditerWindow) unlockEdit() {
	all := w.allEditables()
	for index, item := range all {
		if index < len(w.lockedState) && !w.lockedState[index] {
			item.Enable()
		}
	}
}

// ---------------------------------------------------------------- 后台更新

// formatTime 把秒数格式化成 mm:ss.mmm
func formatTime(seconds float64) string {
	if seconds < 0 {
		seconds = 0
	}
	minutes := int(seconds) / 60
	rest := seconds - float64(minutes)*60
	return fmt.Sprintf("%02d:%06.3f", minutes, rest)
}

// startUpdateLoops 启动把后台状态同步到界面的循环
func (w *RotaenoEditerWindow) startUpdateLoops() {
	// 预览图像
	go func() {
		for {
			select {
			case <-w.stopChan:
				return
			case info := <-w.videoManager.ImageChan:
				if info.Image == nil {
					continue
				}
				preview := info.Image
				text := formatTime(info.Time)
				fyne.Do(func() {
					w.videoImage.Image = preview
					w.videoImage.Refresh()
					w.labelCurrentTime.SetText(text)
				})
			}
		}
	}()

	// 解析进度
	go func() {
		for {
			select {
			case <-w.stopChan:
				return
			case info := <-w.videoManager.InfoChan:
				fyne.Do(func() {
					if w.videoManager.Outputing() {
						return // 输出期间不要动进度条，以免触发额外的预览渲染
					}
					// 进度条只开放「已经解析到的帧」，这样拖动进度条不会拖到还没解析的位置
					if info.TotalFrame > 0 {
						w.labelTotalFrame.SetText(strconv.Itoa(info.TotalFrame))
					}
					w.labelTotalTime.SetText(formatTime(info.TotalTime))
					w.sliderFrame.Max = float64(max(info.ReadFrame, 0))
					if info.ReadFrame >= 1 {
						if w.sliderFrame.Min < 1 {
							w.sliderFrame.Min = 1
						}
						if w.sliderFrame.Value < 1 {
							w.sliderFrame.SetValue(1)
						}
					}
					w.sliderFrame.Refresh()
					switch {
					case info.FailStatus != "":
						w.labelReadingStatus.SetText(info.FailStatus)
						w.progressReading.Hide()
						w.highlightSelectVideo(true)
					case info.Finished:
						w.labelReadingStatus.SetText("视频读取完成")
						if info.ReadFrame > 0 {
							w.labelTotalFrame.SetText(strconv.Itoa(info.ReadFrame))
						}
						w.progressReading.Hide()
						w.buttonSelectVideo.SetText("选择视频")
						w.buttonSelectVideo.OnTapped = func() {
							w.selectVideo()
						}
						w.highlightSelectVideo(false)
						w.enableIfUnlocked(w.buttonOutput)
						w.enableIfUnlocked(w.buttonPreview)
					default:
						percent := 0
						if info.TotalFrame > 0 {
							percent = info.ReadFrame * 100 / info.TotalFrame
							w.progressReading.SetValue(float64(info.ReadFrame) / float64(info.TotalFrame))
						}
						w.progressReading.Show()
						w.labelReadingStatus.SetText(fmt.Sprintf("正在解析视频：%d / %d（%d%%）",
							info.ReadFrame, info.TotalFrame, percent))
					}
					// 解析开始/结束都会影响“旋转原视频”和 HDR 设置的可用性
					w.refreshLoadingState()
				})
			}
		}
	}()

	// 输出进度
	go func() {
		for {
			select {
			case <-w.stopChan:
				return
			case info := <-w.videoManager.OutputChan:
				// 用 DoAndWait：界面没处理完上一帧时，输出进度会因 OutputChan 满了被丢弃，
				// 不会把每帧的大图片堆进 fyne.Do 的无界队列里把内存撑爆。
				fyne.DoAndWait(func() {
					defer func() {
						if recovered := recover(); recovered != nil {
							stack := debug.Stack()
							w.log.Error("output UI panic: %v\n%s", recovered, stack)
							fmt.Fprintf(os.Stderr, "output UI panic: %v\n%s\n", recovered, stack)
						}
					}()
					if info.Image != nil {
						w.videoImage.Image = info.Image
						w.videoImage.Refresh()
					}
					if !info.Done {
						if info.Preview {
							w.labelOutputStatus.SetText(fmt.Sprintf("正在生成预览：%d / %d 帧", info.Frame, info.Total))
							if info.Total > 0 {
								w.progressPreview.SetValue(float64(info.Frame) / float64(info.Total))
							}
						} else {
							w.labelOutputStatus.SetText(fmt.Sprintf("正在输出：%d / %d 帧", info.Frame, info.Total))
						}
						return
					}
					w.setScreenKeepOn(false)
					w.unlockEdit()
					w.buttonOutput.SetText("输出视频")
					w.buttonOutput.Enable()
					w.labelOutputStatus.SetText(info.Message)
					if info.Preview {
						w.progressPreview.Hide()
						if !info.Aborted && info.Output != "" {
							// 生成完了：打开窗口循环播放
							w.playPreview(info.Output)
						}
						return
					}
					if info.Output != "" {
						w.config.OutputFile = info.Output
					}
					if w.pendingWriter != nil {
						// 手机端：把临时文件的成片拷进用户选的位置，然后清理临时文件
						name := w.pendingName
						actualName := w.pendingActualName
						uri := w.pendingURI
						renameNeeded := w.pendingRename
						copyFailed := false
						if !info.Aborted && info.Output != "" {
							if f, err := os.Open(info.Output); err == nil {
								_, err = io.Copy(w.pendingWriter, f)
								f.Close()
								if err != nil {
									copyFailed = true
									w.labelOutputStatus.SetText(info.Message + "（写入所选位置失败）")
								} else {
									os.Remove(info.Output)
								}
							} else {
								copyFailed = true
								w.labelOutputStatus.SetText(info.Message + "（写入所选位置失败）")
							}
						}
						w.pendingWriter.Close()
						w.pendingWriter = nil
						if !info.Aborted && info.Output != "" && !copyFailed {
							finalName := name
							renameFailed := false
							if renameNeeded && name != "" {
								if strings.HasPrefix(uri, "content://") {
									newURI, err := renameContentURI(w.window, uri, name)
									if err != nil {
										w.log.Error("rename output failed: %s", err.Error())
									}
									// 不管 renameDocument 返回什么，都再查一次当前显示名：
									// 有的文件管理器其实已经改好了，但返回 null / 抛异常；
									// 也有文件管理器会自动再加编号，以实际名字为准。
									checkURI := newURI
									if checkURI == "" {
										checkURI = uri
									}
									if got, qerr := contentDisplayName(w.window, checkURI); qerr == nil && got != "" {
										finalName = got
										if got != name {
											renameFailed = true
										}
									} else if err != nil {
										renameFailed = true
									}
								} else if u, err := storage.ParseURI(uri); err == nil && u.Scheme() == "file" {
									oldPath := u.Path()
									newPath := filepath.Join(filepath.Dir(oldPath), name)
									if err := os.Rename(oldPath, newPath); err != nil {
										w.log.Error("rename output failed: %s", err.Error())
										if _, statErr := os.Stat(newPath); statErr == nil {
											finalName = name // 文件本来就叫这个名字
										} else {
											renameFailed = true
										}
									} else {
										finalName = name
									}
								} else {
									renameFailed = true
								}
								if renameFailed && actualName != "" {
									finalName = actualName
								}
							}
							w.config.OutputFile = finalName
							msg := fmt.Sprintf("输出完成：%s（%d 帧）", finalName, info.Frame)
							if renameFailed {
								msg += "（按所选文件名重命名失败）"
							}
							w.labelOutputStatus.SetText(msg)
							w.log.Info("output named: final=%q actual=%q renameFailed=%v", finalName, actualName, renameFailed)
						}
						w.pendingName, w.pendingActualName, w.pendingURI, w.pendingRename = "", "", "", false
					}
					w.log.Info("output finished: frame=%d total=%d aborted=%v message=%s",
						info.Frame, info.Total, info.Aborted, info.Message)
					w.saveConfig()
				})
			}
		}
	}()
}

// selectBackgroundVideo 选择背景视频（只读每一帧时间，不解码角度也不分析音频）
func (w *RotaenoEditerWindow) selectBackgroundVideo() {
	fileOpen := dialog.NewFileOpen(func(reader fyne.URIReadCloser, err error) {
		if err != nil {
			w.log.Error("open select background video window failed: %s", err.Error())
			dialog.ShowError(fmt.Errorf("打开窗口失败"), w.window)
			return
		}
		if reader == nil {
			return
		}
		defer reader.Close()
		path := pickedFilePath(reader)
		w.config.VideoConfig.BackgroundConfig.VideoPath = path
		w.labelSelectedBgVideo.SetText(filepath.Base(path))
		if err := w.videoManager.SetBackgroundVideo(path); err != nil {
			w.log.Error("load background video %s failed: %s", path, err.Error())
			dialog.ShowError(fmt.Errorf("加载背景视频失败：%s", err.Error()), w.window)
			return
		}
		w.applyConfig()
	}, w.window)
	fileOpen.SetFilter(storage.NewExtensionFileFilter([]string{".mp4", ".m4a", ".avi", ".wmv", ".mov", ".flv", ".mkv"}))
	if path := w.config.VideoConfig.BackgroundConfig.VideoPath; path != "" {
		if defaultDir, err := storage.ListerForURI(storage.NewFileURI(filepath.Dir(path))); err == nil {
			fileOpen.SetLocation(defaultDir)
		}
	}
	fileOpen.Show()
}

// openAlignGuide 显示“对齐向导”：左右各显示主视频、背景视频未做任何处理的画面，
// 各自拖到一个“应该是同一时刻”的帧，点确定后把两帧的时间差填进视频偏移。
func (w *RotaenoEditerWindow) openAlignGuide() {
	mainPath := w.config.InputFile
	bgPath := w.config.VideoConfig.BackgroundConfig.VideoPath
	if mainPath == "" || bgPath == "" {
		dialog.ShowInformation("对齐向导", "需要先选择主视频和背景视频。", w.window)
		return
	}
	mainMeta, err := probeVideo(mainPath)
	if err != nil {
		dialog.ShowError(fmt.Errorf("读取主视频信息失败：%s", err.Error()), w.window)
		return
	}
	bgMeta, err := probeVideo(bgPath)
	if err != nil {
		dialog.ShowError(fmt.Errorf("读取背景视频信息失败：%s", err.Error()), w.window)
		return
	}
	mainTimes := readOnlyTimes(mainPath, mainMeta.NbFrames)
	bgTimes := readOnlyTimes(bgPath, bgMeta.NbFrames)
	if len(mainTimes) == 0 || len(bgTimes) == 0 {
		dialog.ShowError(errors.New("读不到视频帧时间"), w.window)
		return
	}
	mainIndex, bgIndex := 0, 0
	mainImage := canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 16, 9)))
	mainImage.FillMode = canvas.ImageFillContain
	mainImage.SetMinSize(fyne.NewSize(400, 225))
	bgImage := canvas.NewImageFromImage(image.NewRGBA(image.Rect(0, 0, 16, 9)))
	bgImage.FillMode = canvas.ImageFillContain
	bgImage.SetMinSize(fyne.NewSize(400, 225))
	mainLabel := widget.NewLabel("")
	bgLabel := widget.NewLabel("")
	mainSeq, bgSeq := 0, 0
	loadMain := func(index int) {
		mainIndex = index
		mainLabel.SetText(fmt.Sprintf("第 %d 帧  %.3f 秒", index+1, mainTimes[index]))
		mainSeq++
		seq := mainSeq
		go func() {
			img, err := decodeRawFrameAt(mainPath, mainTimes[index])
			fyne.Do(func() {
				if seq != mainSeq {
					return // 已经拖到别的位置了，丢弃这次结果
				}
				if err != nil {
					w.log.Error("align guide: %s", err.Error())
					return
				}
				mainImage.Image = img
				mainImage.Refresh()
			})
		}()
	}
	loadBg := func(index int) {
		bgIndex = index
		bgLabel.SetText(fmt.Sprintf("第 %d 帧  %.3f 秒", index+1, bgTimes[index]))
		bgSeq++
		seq := bgSeq
		go func() {
			img, err := decodeRawFrameAt(bgPath, bgTimes[index])
			fyne.Do(func() {
				if seq != bgSeq {
					return
				}
				if err != nil {
					w.log.Error("align guide: %s", err.Error())
					return
				}
				bgImage.Image = img
				bgImage.Refresh()
			})
		}()
	}
	mainSlider := widget.NewSlider(0, float64(len(mainTimes)-1))
	mainSlider.Step = 1
	mainSlider.OnChanged = func(value float64) { loadMain(int(value)) }
	bgSlider := widget.NewSlider(0, float64(len(bgTimes)-1))
	bgSlider.Step = 1
	bgSlider.OnChanged = func(value float64) { loadBg(int(value)) }
	mainPrev := widget.NewButton("◀ -1帧", func() {
		if mainSlider.Value > 0 {
			mainSlider.SetValue(mainSlider.Value - 1)
		}
	})
	mainNext := widget.NewButton("+1帧 ▶", func() {
		if mainSlider.Value < mainSlider.Max {
			mainSlider.SetValue(mainSlider.Value + 1)
		}
	})
	mainPrev10 := widget.NewButton("◀ -10帧", func() {
		if mainSlider.Value > 10 {
			mainSlider.SetValue(mainSlider.Value - 10)
		} else {
			mainSlider.SetValue(0)
		}
	})
	mainNext10 := widget.NewButton("+10帧 ▶", func() {
		if mainSlider.Value < mainSlider.Max-9 {
			mainSlider.SetValue(mainSlider.Value + 10)
		} else {
			mainSlider.SetValue(mainSlider.Max)
		}
	})
	bgPrev := widget.NewButton("◀ -1帧", func() {
		if bgSlider.Value > 0 {
			bgSlider.SetValue(bgSlider.Value - 1)
		}
	})
	bgNext := widget.NewButton("+1帧 ▶", func() {
		if bgSlider.Value < bgSlider.Max {
			bgSlider.SetValue(bgSlider.Value + 1)
		}
	})
	bgPrev10 := widget.NewButton("◀ -10帧", func() {
		if bgSlider.Value > 10 {
			bgSlider.SetValue(bgSlider.Value - 10)
		} else {
			bgSlider.SetValue(0)
		}
	})
	bgNext10 := widget.NewButton("+10帧 ▶", func() {
		if bgSlider.Value < bgSlider.Max-9 {
			bgSlider.SetValue(bgSlider.Value + 10)
		} else {
			bgSlider.SetValue(bgSlider.Max)
		}
	})
	left := container.NewVBox(widget.NewLabel("主视频（选需要对齐的那一帧）"), mainImage, mainSlider,
		container.NewHBox(mainPrev10, mainPrev, mainNext, mainNext10, mainLabel))
	right := container.NewVBox(widget.NewLabel("背景视频（选对应的一帧）"), bgImage, bgSlider,
		container.NewHBox(bgPrev10, bgPrev, bgNext, bgNext10, bgLabel))
	content := container.NewHBox(left, right)
	dialog.NewCustomConfirm("对齐向导", "确定", "取消", content, func(ok bool) {
		if !ok {
			return
		}
		// 两帧是同一时刻：主视频时间 - 背景视频时间 就是背景视频的偏移
		offset := mainTimes[mainIndex] - bgTimes[bgIndex]
		w.config.VideoConfig.BackgroundConfig.VideoOffset = offset
		w.entryVideoOffset.SetText(strconv.FormatFloat(offset, 'f', -1, 64))
		w.applyConfig()
	}, w.window).Show()
	loadMain(mainIndex)
	loadBg(bgIndex)
}

// openPreviewDialog 点击“预览”按钮：让用户填要预览多少秒
func (w *RotaenoEditerWindow) openPreviewDialog() {
	entry := widget.NewEntry()
	entry.SetText("5")
	content := container.NewVBox(widget.NewLabel("从当前帧开始，预览多少秒？"), entry)
	dialog.NewCustomConfirm("预览", "确定", "取消", content, func(ok bool) {
		if !ok {
			return
		}
		seconds, err := strconv.ParseFloat(strings.TrimSpace(entry.Text), 64)
		if err != nil || seconds <= 0 {
			dialog.ShowError(errors.New("请输入大于 0 的秒数"), w.window)
			return
		}
		w.startPreview(seconds)
	}, w.window).Show()
}

// startPreview 从当前所在帧开始生成预览视频：桌面固定覆盖当前文件夹下的 preview.mp4；
// 手机端的工作目录不可写，放到应用临时目录（Fyne 的 TMPDIR，也就是 cache 目录）里。
func (w *RotaenoEditerWindow) startPreview(seconds float64) {
	var path string
	if mobileMedia {
		path = filepath.Join(os.TempDir(), "preview.mp4")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			dialog.ShowError(fmt.Errorf("无法创建预览目录：%s", err.Error()), w.window)
			return
		}
	} else {
		dir, err := os.Getwd()
		if err != nil {
			dialog.ShowError(err, w.window)
			return
		}
		path = filepath.Join(dir, "preview.mp4")
	}
	startFrame := int(w.sliderFrame.Value)
	if err := w.videoManager.StartPreview(path, startFrame, seconds); err != nil {
		dialog.ShowError(fmt.Errorf("无法开始预览：%s", err.Error()), w.window)
		return
	}
	w.setScreenKeepOn(true)
	w.lockEdit()
	w.buttonOutput.SetText("中断输出")
	w.buttonOutput.Enable()
	if mobileMedia {
		w.labelOutputStatus.SetText("正在生成预览…（请保持本页在前台）")
	} else {
		w.labelOutputStatus.SetText("正在生成预览…")
	}
	w.progressPreview.SetValue(0)
	w.progressPreview.Show()
}

// playPreview 预览生成完以后直接用系统默认播放器打开 preview.mp4。
// 不再弹自己的播放窗口，也不用 ffplay（因此完整版发布包也不需要再带 ffplay 了）。
func (w *RotaenoEditerWindow) playPreview(path string) {
	if mobileMedia {
		// 手机端没有 start / open 这些命令可调：先提示预览视频存在哪里
		dialog.ShowInformation("预览已生成", "预览视频保存在：\n"+path, w.window)
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// start 的第一个引号参数是窗口标题，不写的话带引号的路径会被当成标题
		cmd = exec.Command("cmd", "/c", "start", "", path)
	case "darwin":
		cmd = exec.Command("open", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	hideCommandWindow(cmd)
	if err := cmd.Start(); err != nil {
		w.log.Error("open preview video failed: %s", err.Error())
	}
}

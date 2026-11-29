package main

// 本文件是程序的页面配置与主函数所在位置。
//
// 界面分左右两部分：
// 左边是视频预览区（画面、进度条、时间、解析状态、输出状态），
// 右边是配置区，用顶部两排按钮切换“视频/背景/圆环/轨迹/裁切/音频”六个分类面板，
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
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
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
var configPanelNames = []string{"视频设置", "背景设置", "圆环设置", "轨迹设置", "裁切设置", "音频可视化"}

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

	// 启动时检查 ffmpeg 得到的错误信息，非空时会在窗口显示后弹窗提示
	toolError string
	// 没有找到中文字体：界面中文会显示成方块，需要提示用户
	fontMissing bool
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
//   - macOS：一律放在 ~/Library/Application Support/Rotaeno视频编辑器/。
//     因为 macOS 版本是 .app 包，往包里写文件会破坏代码签名（下次启动会被系统拦下）；
//   - 其它平台：和 Windows 一样优先放在程序目录。
func defaultConfigPath() string {
	if runtime.GOOS == "darwin" {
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

	timeRow := container.NewBorder(nil, nil, w.labelCurrentTime, w.labelTotalTime)
	frameRow := container.NewHBox(w.labelCurrentFrame, widget.NewLabel("/"), w.labelTotalFrame, w.labelReadingStatus)
	w.containerVideo = container.NewBorder(
		nil,
		container.NewVBox(
			container.NewBorder(timeRow, frameRow, w.buttonLeft, w.buttonRight, w.sliderFrame),
			w.progressReading,
			w.labelOutputStatus,
		),
		nil, nil,
		w.videoImage,
	)
}

// buildConfigPanels 构建右侧的六个配置面板
func (w *RotaenoEditerWindow) buildConfigPanels() {
	w.panels = []*fyne.Container{
		w.buildVideoSettings(),
		w.buildBackgroundSettings(),
		w.buildCircleSettings(),
		w.buildTrailSettings(),
		w.buildCutSettings(),
		w.buildAudioSettings(),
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

	shrinkRow, shrinkEntry := w.numberRow("自动缩放时长：", func() float64 {
		return cfg.VideoConfig.ShrinkTime
	}, func(value float64) {
		cfg.VideoConfig.ShrinkTime = value
		w.applyConfig()
	}, 0, 30, "s")
	if !cfg.VideoConfig.Shrink {
		shrinkEntry.Disable()
	}
	shrinkCheck := w.checkBox("视频开头结尾自动缩放", cfg.VideoConfig.Shrink, func(checked bool) {
		cfg.VideoConfig.Shrink = checked
		if checked {
			w.enableIfUnlocked(shrinkEntry)
		} else {
			shrinkEntry.Disable()
		}
		w.applyConfig()
	})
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

	return container.NewVBox(
		widthRow,
		heightRow,
		container.NewHBox(w.buttonSelectVideo, w.labelSelectedVideo),
		widget.NewLabel("旋转原视频："),
		rotateSelect,
		scaleRow,
		alphaRow,
		shrinkCheck,
		shrinkRow,
	)
}

// buildBackgroundSettings 构建“背景设置”面板。
// 背景固定是「一层纯色底 + 可选的一张背景图叠在上面」，
// 纯色底不提供透明度（最终视频没有透明通道），背景图可以单独调透明度和缩放方式。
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

	alphaRow, alphaEntry := w.numberRow("背景图透明度：", func() float64 {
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

	// 背景图相关的控件统一启用/禁用
	setImageEnabled := func(enabled bool) {
		if enabled {
			w.enableIfUnlocked(w.buttonSelectPic)
			w.enableIfUnlocked(fillSelect)
			w.enableIfUnlocked(alphaEntry)
			setFreeEnabled(cfg.BackgroundConfig.FillMode == BackGroundFillModeFree)
		} else {
			w.buttonSelectPic.Disable()
			fillSelect.Disable()
			alphaEntry.Disable()
			setFreeEnabled(false)
		}
	}

	imageCheck := w.checkBox("启用背景图（叠在纯色底上面）", cfg.BackgroundConfig.ImageEnable, func(checked bool) {
		cfg.BackgroundConfig.ImageEnable = checked
		setImageEnabled(checked)
		w.applyConfig()
	})

	content := []fyne.CanvasObject{
		widget.NewLabel("纯色底颜色："),
	}
	content = append(content, colorRows...)
	content = append(content,
		widget.NewSeparator(),
		imageCheck,
		container.NewHBox(w.buttonSelectPic, w.labelSelectedPic),
		alphaRow,
		widget.NewLabel("背景图缩放方式："),
		fillSelect,
		xRow,
		yRow,
		scaleRow,
	)

	// 依据当前配置初始化界面状态（回调里会顺带处理好各控件的可用状态）
	if int(cfg.BackgroundConfig.FillMode) >= 0 && int(cfg.BackgroundConfig.FillMode) < len(backgroundFillModeNames) {
		fillSelect.SetSelectedIndex(int(cfg.BackgroundConfig.FillMode))
	}
	setImageEnabled(cfg.BackgroundConfig.ImageEnable)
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
		speedRow,
		widthRow,
		widget.NewLabel("颜色（A 为透明度）："),
	}
	content = append(content, colorRows...)
	return container.NewVBox(content...)
}

// buildCutSettings 构建“裁切设置”面板
func (w *RotaenoEditerWindow) buildCutSettings() *fyne.Container {
	cfg := &w.config.VideoConfig.CutConfig
	radiusRow, _ := w.numberRow("半径：", func() float64 {
		return cfg.Radius
	}, func(value float64) {
		cfg.Radius = value
		w.applyConfig()
	}, 0, 20000, "px")
	return container.NewVBox(
		w.checkBox("启用裁切环（裁掉原视频超出圆环外的部分）", cfg.Enable, func(checked bool) {
			cfg.Enable = checked
			w.applyConfig()
		}),
		radiusRow,
	)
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
	w.labelReadingStatus.SetText("旋转方向已改变，正在重新解析视频…")
	w.buttonOutput.Disable()
	w.progressReading.SetValue(0)
	w.progressReading.Show()
	w.sliderFrame.Min = 0
	w.sliderFrame.SetValue(0)
	w.sliderFrame.Max = 0
	w.sliderFrame.Refresh()
	if err := w.videoManager.InitVideo(w.config.InputFile); err != nil {
		w.labelReadingStatus.SetText(err.Error())
		w.log.Error("reload video for rotation failed: %s", err.Error())
		return
	}
	w.buttonSelectVideo.SetText("停止解析")
	w.buttonSelectVideo.OnTapped = func() {
		w.stopVideo()
	}
	w.highlightSelectVideo(false)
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

		w.labelReadingStatus.SetText("正在解析视频…")
		w.buttonOutput.Disable()
		w.progressReading.SetValue(0)
		w.progressReading.Show()
		w.sliderFrame.Min = 0
		w.sliderFrame.SetValue(0)
		w.sliderFrame.Max = 0
		w.sliderFrame.Refresh()
		w.highlightSelectVideo(false)

		w.config.InputFile = reader.URI().Path()
		w.config.OutputFile = strings.TrimSuffix(w.config.InputFile, filepath.Ext(w.config.InputFile)) + "_edit.mp4"
		w.labelSelectedVideo.SetText(filepath.Base(w.config.InputFile))

		if err := w.videoManager.InitVideo(w.config.InputFile); err != nil {
			w.labelReadingStatus.SetText(err.Error())
			return
		}
		w.buttonSelectVideo.SetText("停止解析")
		w.buttonSelectVideo.OnTapped = func() {
			w.stopVideo()
		}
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

		path := reader.URI().Path()
		w.config.VideoConfig.BackgroundConfig.FilePath = path
		w.labelSelectedPic.SetText(filepath.Base(path))
		w.videoManager.SetBackgroundImage(path)
		w.videoManager.SetConfig(w.config.VideoConfig)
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

// selectOutput 选择保存路径并开始输出
func (w *RotaenoEditerWindow) selectOutput() {
	saveDialog := dialog.NewFileSave(func(writer fyne.URIWriteCloser, err error) {
		if err != nil {
			w.log.Error("open save video window failed: %s", err.Error())
			dialog.ShowError(fmt.Errorf("打开窗口失败"), w.window)
			return
		}
		if writer == nil {
			return
		}
		path := writer.URI().Path()
		writer.Close()
		if !strings.HasSuffix(strings.ToLower(path), ".mp4") {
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
	}, w.window)
	saveDialog.SetFilter(storage.NewExtensionFileFilter([]string{".mp4"}))
	if w.config.OutputFile != "" {
		saveDialog.SetFileName(filepath.Base(w.config.OutputFile))
		if defaultDir, err := storage.ListerForURI(storage.NewFileURI(filepath.Dir(w.config.OutputFile))); err == nil {
			saveDialog.SetLocation(defaultDir)
		}
	}
	saveDialog.Show()
}

// ---------------------------------------------------------------- 界面锁定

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
				fyne.Do(func() {
					if info.Image != nil {
						w.videoImage.Image = info.Image
						w.videoImage.Refresh()
					}
					if !info.Done {
						w.labelOutputStatus.SetText(fmt.Sprintf("正在输出：%d / %d 帧", info.Frame, info.Total))
						return
					}
					w.unlockEdit()
					w.buttonOutput.SetText("输出视频")
					w.buttonOutput.Enable()
					w.labelOutputStatus.SetText(info.Message)
					if info.Output != "" {
						w.config.OutputFile = info.Output
					}
					w.log.Info("output finished: frame=%d total=%d aborted=%v message=%s",
						info.Frame, info.Total, info.Aborted, info.Message)
				})
			}
		}
	}()
}

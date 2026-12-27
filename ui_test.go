package main

// 用 Fyne 的无头测试驱动验证界面能够正常构建、切换面板、增删音频环、锁定/解禁控件。
// 本文件不会打包进最终程序。

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
)

// saveImage 把任意 image.Image 保存成 png
func saveImage(t *testing.T, name string, img image.Image) {
	t.Helper()
	path := filepath.Join(testOutDir(), name)
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("创建 %s 失败: %s", path, err)
	}
	defer file.Close()
	if err := png.Encode(file, img); err != nil {
		t.Fatalf("编码 %s 失败: %s", path, err)
	}
	t.Logf("已保存 %s (%v)", path, img.Bounds())
}

// TestCapturePanels 用 Fyne 的软件渲染器把每个配置面板画成图片，
// 方便在没有显示器、也不方便截图的环境里检查界面排版
// （顺带能验证中文字体是否真的生效）。
func TestCapturePanels(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()

	// 用一个专门的配置文件，避免被其它测试用例改过的配置影响
	configPath := filepath.Join(testOutDir(), "ui_capture.json")
	os.Remove(configPath)

	w := new(RotaenoEditerWindow)
	w.setup(a, configPath)
	defer func() {
		w.videoManager.Stop()
		close(w.stopChan)
	}()

	w.window.Resize(fyne.NewSize(1100, 700))
	for index := range w.panels {
		w.showPanel(index)
		img := w.window.Canvas().Capture()
		if img == nil || img.Bounds().Dx() == 0 {
			t.Fatalf("第 %d 个面板截图失败", index)
		}
		saveImage(t, fmt.Sprintf("panel_%d_%s.png", index, configPanelNames[index]), img)
	}
}

// TestApplyConfigAutoSave 手机端关闭窗口 / 划掉进程时不一定触发 OnClosed，
// 所以参数一改就立刻落盘。这里验证 applyConfig 确实把配置写进了 config.json。
func TestApplyConfigAutoSave(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	path := filepath.Join(testOutDir(), "auto_save.json")
	os.Remove(path)
	w := new(RotaenoEditerWindow)
	w.setup(a, path)
	defer func() {
		w.videoManager.Stop()
		close(w.stopChan)
	}()

	w.config.VideoConfig.GlobalConfig.Width = 1280
	w.applyConfig()
	if got := loadEditerConfig(path).VideoConfig.GlobalConfig.Width; got != 1280 {
		t.Fatalf("applyConfig 后配置应该已经自动保存，读回来宽度是 %d", got)
	}
}

// TestOldConfigMigration 老版本的 config.json 结构完全不同，
// 读取后应该保留文件路径等基础信息，并把视频配置整体换成新的默认值。
func TestOldConfigMigration(t *testing.T) {
	path := filepath.Join(testOutDir(), "old_config.json")
	old := `{"inputFile":"a.mp4","outputFile":"b.mp4","logLevel":3,
	"videoConfig":{"backgroundConfig":{"backgroundType":0,"r":0,"g":0,"b":0},
	"videoConfig":{"scale":0.7,"enableShrink":false,"shrinkTime":0},
	"circleConfig":{"enable":false,"radius":700,"width":6}} }`
	if err := os.WriteFile(path, []byte(old), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := loadEditerConfig(path)
	if cfg.InputFile != "a.mp4" || cfg.LogLevel != 3 {
		t.Fatalf("基础字段没有保留: input=%s log=%d", cfg.InputFile, cfg.LogLevel)
	}
	if cfg.VideoConfig.GlobalConfig.Width != 1920 || cfg.VideoConfig.GlobalConfig.Height != 1080 {
		t.Fatalf("输出尺寸没有回落到默认值: %dx%d",
			cfg.VideoConfig.GlobalConfig.Width, cfg.VideoConfig.GlobalConfig.Height)
	}
	if len(cfg.VideoConfig.AudioConfig.Rings) == 0 {
		t.Fatal("音频环没有补上默认值")
	}
	if cfg.VideoConfig.CircleConfig.Radius <= 0 || cfg.VideoConfig.CutConfig.Radius <= 0 {
		t.Fatal("圆环/裁切环没有补上默认值")
	}
}

// TestAudioRingMigration 老版本音环参数是「最小半径 + 最大半径 + 方向反转」，
// 现在要迁移成「半径 + 高度 + 频率分布方向」。
func TestAudioRingMigration(t *testing.T) {
	path := filepath.Join(testOutDir(), "ring_config.json")
	old := `{"videoConfig":{"globalConfig":{"width":1920,"height":1080},
	"audioConfig":{"enable":true,"rings":[
	{"minRadius":700,"maxRadius":890,"lowHz":40,"highHz":8000,"segments":64,"reverse":true}]}}}`
	if err := os.WriteFile(path, []byte(old), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := loadEditerConfig(path)
	ring := cfg.VideoConfig.AudioConfig.Rings[0]
	if ring.Radius != 700 {
		t.Fatalf("半径迁移失败: %v", ring.Radius)
	}
	if ring.Height != 190 {
		t.Fatalf("高度应该等于 最大半径-最小半径: %v", ring.Height)
	}
	if ring.Clockwise {
		t.Fatal("reverse=true 应该迁移成逆时针分布")
	}
	if ring.MinRadius != 0 || ring.MaxRadius != 0 {
		t.Fatal("迁移后旧字段应该被清零")
	}
	if ring.Gain <= 0 {
		t.Fatalf("音量增益没有补上默认值: %v", ring.Gain)
	}
}

// TestStartupFailureReport 验证启动失败时确实会把原因写成文件。
// 发布版是没有控制台的窗口程序，启动失败时用户只能靠这个文件和消息框知道出了什么事。
func TestStartupFailureReport(t *testing.T) {
	const reason = "测试用启动失败原因"
	path := writeStartupFailure(reason + "\n")
	if path == "" {
		t.Fatal("启动失败时没能写出说明文件")
	}
	defer os.Remove(path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取启动失败说明失败: %s", err)
	}
	if !strings.Contains(string(data), reason) {
		t.Fatalf("启动失败说明里没有写入原因: %s", data)
	}
	t.Logf("启动失败说明写到 %s", path)
}

func TestBuildUI(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()

	w := new(RotaenoEditerWindow)
	w.setup(a, filepath.Join(testOutDir(), "ui_config.json"))
	defer func() {
		w.videoManager.Stop()
		close(w.stopChan)
	}()

	if w.buttonOutput == nil || w.sliderFrame == nil || w.videoImage == nil {
		t.Fatal("预览区控件没有构建出来")
	}
	if len(w.panels) != len(configPanelNames) {
		t.Fatalf("配置面板数量 %d != %d", len(w.panels), len(configPanelNames))
	}
	for index := range w.panels {
		if w.panels[index] == nil {
			t.Fatalf("第 %d 个面板为空", index)
		}
		w.showPanel(index)
	}
	if len(w.tabButtons) != len(configPanelNames) {
		t.Fatalf("分类按钮数量 %d != %d", len(w.tabButtons), len(configPanelNames))
	}
	t.Logf("静态可锁定控件 %d 个", len(w.editables))

	// 音频环的增删
	before := len(w.config.VideoConfig.AudioConfig.Rings)
	w.buttonAddAudioRing.OnTapped()
	if len(w.config.VideoConfig.AudioConfig.Rings) != before+1 {
		t.Fatalf("添加音频环失败：%d -> %d", before, len(w.config.VideoConfig.AudioConfig.Rings))
	}
	if len(w.dynamicEditables) == 0 {
		t.Fatal("音频环的控件没有被登记为可锁定控件")
	}
	// 删除第一个环
	rings := w.config.VideoConfig.AudioConfig.Rings
	w.config.VideoConfig.AudioConfig.Rings = append(rings[:0:0], rings[1:]...)
	w.buildAudioRings()
	if len(w.config.VideoConfig.AudioConfig.Rings) != before {
		t.Fatalf("删除音频环失败：%d", len(w.config.VideoConfig.AudioConfig.Rings))
	}

	// 界面的锁定与解禁
	w.showPanel(0)
	w.lockEdit()
	for _, item := range w.allEditables() {
		if !item.Disabled() {
			t.Fatal("锁定后仍有控件可用")
		}
	}
	w.unlockEdit()
	if !w.tabButtons[0].Disabled() {
		t.Fatal("当前选中的分类按钮应该保持禁用")
	}
	if w.tabButtons[1].Disabled() {
		t.Fatal("未选中的分类按钮应该恢复可用")
	}

	// 配置读写
	w.saveConfig()
	loaded := loadEditerConfig(w.configPath)
	if loaded.VideoConfig.GlobalConfig.Width != w.config.VideoConfig.GlobalConfig.Width {
		t.Fatal("配置保存后无法正确读回")
	}
	t.Logf("配置已保存到 %s", w.configPath)

	// 默认配置里背景图是启用的，所以“选择图片”等控件应当是可用状态
	if w.config.VideoConfig.BackgroundConfig.ImageEnable && w.buttonSelectPic.Disabled() {
		t.Fatal("背景图启用时“选择图片”按钮不应该被禁用")
	}

	// 布局尺寸检查：最小尺寸为 0 通常意味着某个容器没有正确放入内容
	size := w.window.Content().MinSize()
	t.Logf("界面最小尺寸 %.0fx%.0f", size.Width, size.Height)
	if size.Width <= 0 || size.Height <= 0 {
		t.Fatal("界面最小尺寸异常")
	}
	for index, panel := range w.panels {
		panelSize := panel.MinSize()
		if panelSize.Width <= 0 || panelSize.Height <= 0 {
			t.Fatalf("第 %d 个配置面板最小尺寸异常: %v", index, panelSize)
		}
	}
}

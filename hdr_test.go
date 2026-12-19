package main

// 本文件验证 HDR → SDR 的滤镜构造与界面提示（不依赖视频文件）。
//
// 背景：HDR（PQ/HLG）画面如果直接按 SDR 解释，整体会被压暗，
// 四角色块也跟着变暗，那个取角度的 128 阈值就判断不出来了 —— 旋转矫正随之失效。
// 这里检查滤镜串拼得对不对，以及面板顶部的说明文字。

import (
	"path/filepath"
	"strings"
	"testing"

	"fyne.io/fyne/v2/test"
)

// TestBuildHDRFilter 检查各种配置下拼出来的滤镜串
func TestBuildHDRFilter(t *testing.T) {
	// ffmpeg 不支持 zscale/tonemap 时一律不转换
	ffmpegSupportsHDR = false
	if got := buildHDRFilter(VideoConfig{HDRToSDR: true}, videoMeta{HDRTransfer: "smpte2084"}); got != "" {
		t.Fatalf("ffmpeg 不支持时不应该返回滤镜：%s", got)
	}
	ffmpegSupportsHDR = true
	defer func() { ffmpegSupportsHDR = false }()

	// 没勾选、也识别不到 → 不转换
	if got := buildHDRFilter(VideoConfig{}, videoMeta{}); got != "" {
		t.Fatalf("普通视频不应该转换：%s", got)
	}

	// 识别到 HDR：用元数据里的峰值亮度，不做 tonemap 压缩，也不强行指定输入色彩
	detected := buildHDRFilter(VideoConfig{HDRPeak: 1000, HDRAlgorithm: 3, HDRDesat: 2},
		videoMeta{HDRTransfer: "smpte2084", HDRPeak: 120})
	if !strings.Contains(detected, "npl=120") {
		t.Fatalf("识别到 HDR 时应该用元数据里的峰值亮度 120：%s", detected)
	}
	if strings.Contains(detected, "tonemap=") {
		t.Fatalf("识别到 HDR 时不应该额外做 tonemap：%s", detected)
	}
	if strings.Contains(detected, "tin=") {
		t.Fatalf("识别到 HDR 时不应该强行指定输入传输函数：%s", detected)
	}
	if !strings.HasSuffix(detected, ",format=yuv420p") {
		t.Fatalf("滤镜链末尾要转成 yuv420p：%s", detected)
	}

	// 识别不到但用户勾了：按 PQ + bt2020 强行解释，并用界面参数
	manual := buildHDRFilter(VideoConfig{HDRToSDR: true, HDRPeak: 203, HDRAlgorithm: 1, HDRDesat: 0.5},
		videoMeta{})
	for _, want := range []string{"tin=smpte2084", "pin=bt2020", "npl=203", "tonemap=tonemap=mobius", "desat=0.5"} {
		if !strings.Contains(manual, want) {
			t.Fatalf("手动模式的滤镜里缺少 %q：%s", want, manual)
		}
	}

	// 算法选“直接映射”时不应该出现 tonemap
	direct := buildHDRFilter(VideoConfig{HDRToSDR: true, HDRPeak: 203, HDRAlgorithm: 0}, videoMeta{})
	if strings.Contains(direct, "tonemap=") {
		t.Fatalf("直接映射不应该加 tonemap：%s", direct)
	}
}

// TestHDRStatusText 验证「HDR还原」那一系列顶部的说明文字：
// 自动还原时要说“已自动还原”，没识别出来时要提示可能需要手动还原。
func TestHDRStatusText(t *testing.T) {
	a := test.NewApp()
	defer a.Quit()
	w := new(RotaenoEditerWindow)
	w.setup(a, filepath.Join(testOutDir(), "hdr_ui.json"))
	defer func() {
		w.videoManager.Stop()
		close(w.stopChan)
	}()

	// 1. 还没加载视频
	w.config.InputFile = ""
	w.refreshHDRState()
	if !strings.Contains(w.labelHDRStatus.Text, "自动判断") {
		t.Fatalf("没加载视频时的提示不对：%s", w.labelHDRStatus.Text)
	}

	// 2. 识别到 HDR：说明里要出现“已自动还原”，勾选框勾上并禁用
	w.config.InputFile = "demo.mp4"
	w.videoManager.mutex.Lock()
	w.videoManager.meta.HDRTransfer = "smpte2084"
	w.videoManager.meta.HDRPeak = 120
	w.videoManager.mutex.Unlock()
	w.refreshHDRState()
	t.Logf("自动还原时：%s", w.labelHDRStatus.Text)
	if !strings.Contains(w.labelHDRStatus.Text, "已自动还原") {
		t.Fatalf("识别到 HDR 时应该提示已自动还原：%s", w.labelHDRStatus.Text)
	}
	if !strings.Contains(w.labelHDRStatus.Text, "120") {
		t.Fatalf("应该把读到的峰值亮度写进说明：%s", w.labelHDRStatus.Text)
	}
	if !w.checkHDR.Checked {
		t.Fatal("识别到 HDR 时勾选框应该是勾上的")
	}
	if !w.checkHDR.Disabled() {
		t.Fatal("识别到 HDR 时勾选框应该是禁用的")
	}

	// 3. 普通视频：提示可能需要手动还原，勾选框可用
	w.videoManager.mutex.Lock()
	w.videoManager.meta.HDRTransfer = ""
	w.videoManager.meta.HDRPeak = 0
	w.videoManager.mutex.Unlock()
	w.refreshHDRState()
	t.Logf("未识别时：%s", w.labelHDRStatus.Text)
	if !strings.Contains(w.labelHDRStatus.Text, "偏暗") {
		t.Fatalf("没识别到 HDR 时应该提示“画面偏暗时手动还原”：%s", w.labelHDRStatus.Text)
	}
	if w.checkHDR.Disabled() {
		t.Fatal("普通视频的 HDR 勾选框应该可用")
	}
}

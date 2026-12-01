package main

// 本文件验证 HDR → SDR 的滤镜构造与真实效果。
//
// 背景：HDR（PQ/HLG）画面如果直接按 SDR 解释，整体会被压暗，
// 四角色块也跟着变暗，那个取角度的 128 阈值就判断不出来了 —— 旋转矫正随之失效。
// 这里既检查滤镜串拼得对不对，也在有 HDR 测试视频时真跑一遍，确认色块能读回来。

import (
	"os"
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

// TestHDRVideo 用真实的 HDR 视频验证：还原之后四角色块的色值能回到 128 以上，
// 从而重新解析出旋转角度。没有 HDR 测试视频时跳过（它不在仓库里）。
func TestHDRVideo(t *testing.T) {
	const video = "HDR视频2.mp4"
	if _, err := os.Stat(video); err != nil {
		t.Skip("缺少 HDR视频2.mp4（需要手动放到项目目录）")
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)

	// 第一遍：假装 ffmpeg 不支持 HDR 转换，相当于“没做适配”的样子
	ffmpegSupportsHDR = false
	plain := NewRotaenoVideoManager(defaultVideoConfig(), newLog)
	if err := plain.InitVideo(video); err != nil {
		t.Fatalf("加载视频失败: %s", err)
	}
	waitReading(t, plain)
	plainNonZero, plainTotal := countNonZeroDegrees(plain)
	plain.Stop()
	t.Logf("不做还原：非零角度 %d / %d 帧", plainNonZero, plainTotal)

	// 第二遍：正常开启 HDR 还原
	ffmpegSupportsHDR = true
	defer func() { ffmpegSupportsHDR = false }()
	m := NewRotaenoVideoManager(defaultVideoConfig(), newLog)
	if err := m.InitVideo(video); err != nil {
		t.Fatalf("加载视频失败: %s", err)
	}
	defer m.Stop()
	waitReading(t, m)

	m.mutex.Lock()
	transfer := m.meta.HDRTransfer
	peak := m.meta.HDRPeak
	m.mutex.Unlock()
	nonZero, total := countNonZeroDegrees(m)
	t.Logf("HDR 还原后：非零角度 %d / %d 帧（识别到 %s，峰值 %.0f nits）", nonZero, total, transfer, peak)

	if transfer == "" {
		t.Fatal("这个视频应该能被识别成 HDR（传输函数 PQ/HLG）")
	}
	if peak <= 0 {
		t.Fatal("没能从 mp4 里读出峰值亮度")
	}
	if nonZero <= plainNonZero {
		t.Fatalf("HDR 还原没有改善角度识别：%d（还原后）<= %d（还原前）", nonZero, plainNonZero)
	}
	if nonZero < total/2 {
		t.Fatalf("HDR 还原后角度仍然读不出来：只有 %d / %d 帧非零", nonZero, total)
	}
}

// countNonZeroDegrees 统计解析出的角度里有多少帧是“真的在转”
func countNonZeroDegrees(m *RotaenoVideoManager) (int, int) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	count := 0
	for _, degree := range m.degrees {
		if degree > degreeEpsilon {
			count++
		}
	}
	return count, len(m.degrees)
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

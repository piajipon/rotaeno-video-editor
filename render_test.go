package main

// 本文件是开发期使用的渲染/输出测试，只在 `go test` 时参与编译，不会打包进最终程序。
//
// 用法（需要在 rotaeno_video_editer_new 目录下，且目录里有 Stargazer.mp4）：
//
//	go test -run TestBuildUI -v          # 界面构建（无头，不需要视频）
//	go test -run TestDegreeData -v       # 检查四角色块解析出的角度是否合理
//	go test -run TestRenderFrames -v     # 渲染若干帧，人工检查效果
//	go test -run TestRenderVariants -v   # 渲染各种配置组合的效果
//	go test -run TestOutputShort -v      # 输出前 90 帧，验证编码链路
//	ROTAENO_FULL_OUTPUT=1 go test -run TestOutputFull -v   # 输出整段视频（耗时较长）
//
// 生成的图片会写到 ROTAENO_TEST_OUT 环境变量指定的目录，默认是系统临时目录。

import (
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testOutDir 返回测试输出目录
func testOutDir() string {
	dir := os.Getenv("ROTAENO_TEST_OUT")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "rotaeno_test")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		panic(err)
	}
	return dir
}

// waitReading 等待视频解析完成
func waitReading(t *testing.T, m *RotaenoVideoManager) {
	t.Helper()
	deadline := time.After(15 * time.Minute)
	for {
		select {
		case info := <-m.InfoChan:
			if info.FailStatus != "" {
				t.Fatalf("读取视频失败: %s", info.FailStatus)
			}
			if info.Finished {
				t.Logf("解析完成，共 %d 帧", info.ReadFrame)
				if info.ReadFrame <= 0 {
					t.Fatal("解析完成后可预览帧数为 0")
				}
				return
			}
		case <-deadline:
			t.Fatal("等待视频解析超时")
		}
	}
}

// loadTestVideo 加载测试视频并返回管理器
func loadTestVideo(t *testing.T, name string) *RotaenoVideoManager {
	t.Helper()
	// 测试用的录屏体积很大（几百 MB），没有随仓库分发。
	// 缺文件时直接跳过，保证在干净的 clone 上跑 go test 不会一片红。
	if _, err := os.Stat(name); err != nil {
		t.Skipf("缺少测试视频 %s（需要手动放到项目目录后才会执行）", name)
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), DEBUG)
	cfg := defaultVideoConfig()
	normalizeVideoConfig(&cfg)
	m := NewRotaenoVideoManager(cfg, newLog)
	if err := m.InitVideo(name); err != nil {
		m.Stop()
		t.Fatalf("加载视频失败: %s", err)
	}
	waitReading(t, m)
	return m
}

// writePNG 把图像保存成 png
func writePNG(t *testing.T, name string, img image.Image) {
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
	t.Logf("已保存 %s", path)
}

// TestDegreeData 检查时间戳与旋转角度是否都解析出来并且足够平滑
func TestDegreeData(t *testing.T) {
	m := loadTestVideo(t, "Stargazer.mp4")
	defer m.Stop()

	m.mutex.Lock()
	defer m.mutex.Unlock()
	if len(m.degrees) != len(m.times) {
		t.Fatalf("角度帧数 %d != 时间戳帧数 %d", len(m.degrees), len(m.times))
	}
	if m.startFrame < 0 || m.endFrame <= m.startFrame {
		t.Fatalf("首尾有效帧异常: start=%d end=%d", m.startFrame, m.endFrame)
	}
	nonzero := 0
	maxDelta := 0.0
	for index := 1; index < len(m.degrees); index++ {
		if m.degrees[index] > degreeEpsilon {
			nonzero++
		}
		delta := math.Abs(m.degrees[index] - m.degrees[index-1])
		if delta > math.Pi {
			delta = 2*math.Pi - delta
		}
		if delta > maxDelta {
			maxDelta = delta
		}
	}
	t.Logf("有效角度帧 %d/%d，最大帧间角度变化 %.1f 度", nonzero, len(m.degrees), maxDelta*180/math.Pi)
	if nonzero < len(m.degrees)/2 {
		t.Fatal("大部分帧的角度都是 0，四角色块可能没有被正确解析")
	}
	// 60fps 下即使是高速旋转也不该出现离谱的跳变，这里用 90 度作为兜底阈值
	if maxDelta > math.Pi/2 {
		t.Fatalf("帧间角度变化过大：%.1f 度", maxDelta*180/math.Pi)
	}
	t.Logf("首帧时间 %.3f，末帧时间 %.3f，视频时长 %.3f",
		m.times[0], m.times[len(m.times)-1], m.meta.Duration)
}

// TestRenderFrames 渲染若干帧并保存成图片，便于人工检查效果
func TestRenderFrames(t *testing.T) {
	m := loadTestVideo(t, "Stargazer.mp4")
	defer m.Stop()

	m.mutex.Lock()
	total := len(m.times)
	m.mutex.Unlock()

	for _, frame := range []int{1, 60, 300, 900, 2000, 5000} {
		if frame > total {
			continue
		}
		start := time.Now()
		img := m.renderFrame(frame, nil)
		if img == nil {
			t.Fatalf("渲染帧 %d 失败", frame)
		}
		t.Logf("渲染帧 %d 用时 %v", frame, time.Since(start))
		writePNG(t, fmt.Sprintf("frame_%05d.png", frame), img)
	}
}

// TestRenderNoVideo 验证还没加载视频时也能渲染出背景和圆环（不是一片灰）
func TestRenderNoVideo(t *testing.T) {
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), DEBUG)
	cfg := defaultVideoConfig()
	normalizeVideoConfig(&cfg)
	m := NewRotaenoVideoManager(cfg, newLog)
	defer m.Stop()

	img := m.renderFrame(0, nil)
	if img == nil {
		t.Fatal("未加载视频时渲染失败")
	}
	if img.Bounds().Dx() != cfg.GlobalConfig.Width || img.Bounds().Dy() != cfg.GlobalConfig.Height {
		t.Fatalf("画面尺寸不对: %v", img.Bounds())
	}
	// 圆环是白色描边，统计一下亮像素，确认圆环真的画上去了
	bright := 0
	for i := 0; i < len(img.Pix); i += 4 {
		if img.Pix[i] > 200 && img.Pix[i+1] > 200 && img.Pix[i+2] > 200 {
			bright++
		}
	}
	t.Logf("未加载视频时画面里的亮像素占比 %.4f", float64(bright)/float64(img.Bounds().Dx()*img.Bounds().Dy()))
	if bright < 1000 {
		t.Fatal("未加载视频时圆环没有画出来")
	}
	writePNG(t, "novideo.png", img)
}

// TestRenderVariants 用不同配置渲染，便于人工对比各种效果
func TestRenderVariants(t *testing.T) {
	m := loadTestVideo(t, "Stargazer.mp4")
	defer m.Stop()

	m.mutex.Lock()
	start := m.startFrame
	m.mutex.Unlock()
	t.Logf("游戏开始帧 %d", start+1)

	// 1. 开启自动缩放，观察片头缩放过程
	cfg := defaultVideoConfig()
	cfg.VideoConfig.Shrink = true
	cfg.VideoConfig.ShrinkTime = 2
	m.SetConfig(cfg)
	for offset := 0; offset <= 150; offset += 30 {
		frame := start + offset
		if frame < 1 {
			frame = 1
		}
		writePNG(t, fmt.Sprintf("shrink_%05d.png", frame), m.renderFrame(frame, nil))
	}

	// 2. 音频柱形图模式（36 段，方便肉眼检查最后一段是不是落在 350° 而不是 360°）
	cfg = defaultVideoConfig()
	for i := range cfg.AudioConfig.Rings {
		cfg.AudioConfig.Rings[i].Display = AudioDisplayBar
		cfg.AudioConfig.Rings[i].Segments = 36
		cfg.AudioConfig.Rings[i].Width = 10
	}
	m.SetConfig(cfg)
	writePNG(t, "bar_05000.png", m.renderFrame(5000, nil))

	// 2b. 同样的 36 段，折线模式，检查首尾是否连成一个真正的环
	cfg = defaultVideoConfig()
	for i := range cfg.AudioConfig.Rings {
		cfg.AudioConfig.Rings[i].Segments = 36
	}
	m.SetConfig(cfg)
	writePNG(t, "line36_05000.png", m.renderFrame(5000, nil))

	// 3. 圆环与轨迹画在视频下方
	cfg = defaultVideoConfig()
	cfg.CircleConfig.AboveVideo = false
	cfg.TrailConfig.AboveVideo = false
	m.SetConfig(cfg)
	writePNG(t, "below_05000.png", m.renderFrame(5000, nil))

	// 4. 背景图叠在纯色底上 + 关闭裁切环
	cfg = defaultVideoConfig()
	cfg.BackgroundConfig.ImageEnable = true
	cfg.BackgroundConfig.ImageAlpha = 200
	cfg.BackgroundConfig.Color = Color{R: 30, G: 10, B: 60, A: 255}
	cfg.BackgroundConfig.FilePath = "background1.jpg"
	cfg.CutConfig.Enable = false
	cfg.VideoConfig.Scale = 0.5
	m.SetBackgroundImage("background1.jpg")
	m.SetConfig(cfg)
	writePNG(t, "background_05000.png", m.renderFrame(5000, nil))
}

// runOutput 启动输出并等待结束，返回统计信息
func runOutput(t *testing.T, m *RotaenoVideoManager, outPath string) time.Duration {
	t.Helper()
	os.Remove(outPath)
	start := time.Now()
	if err := m.StartOutput(outPath); err != nil {
		t.Fatalf("开始输出失败: %s", err)
	}
	deadline := time.After(70 * time.Minute)
	for {
		select {
		case info := <-m.OutputChan:
			if !info.Done {
				continue
			}
			if info.Frame == 0 {
				t.Fatalf("输出失败: %s", info.Message)
			}
			t.Logf("输出结束: %s", info.Message)
			return time.Since(start)
		case <-deadline:
			t.Fatal("等待输出超时")
		}
	}
}

// checkOutput 用 ffprobe 检查输出文件
func checkOutput(t *testing.T, outPath string) {
	t.Helper()
	cmd := exec.Command(ffprobePath(), "-v", "error", "-show_entries",
		"stream=codec_type,codec_name,width,height,nb_frames,r_frame_rate,duration", "-of", "csv=p=0", outPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe 失败: %s, %s", err, out)
	}
	t.Logf("输出视频信息:\n%s", out)
	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("输出文件不存在: %s", err)
	}
	t.Logf("输出文件大小 %.1f MB", float64(info.Size())/1024/1024)
	if info.Size() < 1024 {
		t.Fatal("输出文件太小，编码可能失败")
	}
}

// TestVFRVideoFrame 验证旧版本无法显示画面的可变帧率视频现在能正常出图。
// enginStart.mp4 是可变帧率视频，旧代码取 pts_time 时会带上逗号，导致 -ss 参数非法。
func TestVFRVideoFrame(t *testing.T) {
	if _, err := os.Stat("enginStart.mp4"); err != nil {
		t.Skip("缺少 enginStart.mp4")
	}
	m := loadTestVideo(t, "enginStart.mp4")
	defer m.Stop()

	previous := []byte{}
	for _, frame := range []int{1, 100, 5000} {
		img, err := m.GetImageByFrame(frame)
		if err != nil {
			t.Fatalf("读取第 %d 帧失败: %s", frame, err)
		}
		if img.Bounds().Dx() != m.meta.Width || img.Bounds().Dy() != m.meta.Height {
			t.Fatalf("第 %d 帧尺寸 %v 与视频尺寸 %dx%d 不一致",
				frame, img.Bounds(), m.meta.Width, m.meta.Height)
		}
		bright := 0
		for i := 0; i < len(img.Pix); i += 4 {
			if img.Pix[i] > 24 || img.Pix[i+1] > 24 || img.Pix[i+2] > 24 {
				bright++
			}
		}
		rate := float64(bright) / float64(img.Bounds().Dx()*img.Bounds().Dy())
		t.Logf("第 %d 帧非黑像素占比 %.3f", frame, rate)
		if rate < 0.01 {
			t.Fatalf("第 %d 帧几乎是全黑的，取帧可能失败", frame)
		}
		if len(previous) > 0 && string(previous) == string(img.Pix) {
			t.Fatalf("第 %d 帧与上一帧完全相同，定位取帧可能有问题", frame)
		}
		previous = img.Pix
	}
	rendered := m.renderFrame(5000, nil)
	if rendered == nil {
		t.Fatal("渲染帧失败")
	}
	writePNG(t, "vfr_05000.png", rendered)
}

// TestOutputInterrupt 验证输出可以被中断，并且不会留下半成品文件
func TestOutputInterrupt(t *testing.T) {
	m := loadTestVideo(t, "Stargazer.mp4")
	defer m.Stop()

	outPath := filepath.Join(testOutDir(), "interrupt.mp4")
	os.Remove(outPath)
	if err := m.StartOutput(outPath); err != nil {
		t.Fatalf("开始输出失败: %s", err)
	}
	// 等输出真的开始跑起来再中断
	deadline := time.After(60 * time.Second)
	for {
		select {
		case info := <-m.OutputChan:
			if info.Done {
				t.Fatalf("输出还没开始就结束了: %s", info.Message)
			}
			if info.Frame >= 30 {
				goto stop
			}
		case <-deadline:
			t.Fatal("等待输出开始超时")
		}
	}
stop:
	m.StopOutput()
	deadline = time.After(120 * time.Second)
	for {
		select {
		case info := <-m.OutputChan:
			if !info.Done {
				continue
			}
			if !info.Aborted {
				t.Fatalf("中断后应该报告被中断，实际: %s", info.Message)
			}
			t.Logf("中断成功，已输出 %d 帧: %s", info.Frame, info.Message)
			if m.Outputing() {
				t.Fatal("中断后仍然处于输出状态")
			}
			if _, err := os.Stat(outPath); err == nil {
				t.Fatal("中断后不应该留下输出文件")
			}
			if _, err := os.Stat(outPath + ".tmp.mp4"); err == nil {
				t.Fatal("中断后不应该留下临时文件")
			}
			return
		case <-deadline:
			t.Fatal("等待中断超时")
		}
	}
}

// TestOutputTimingAuto 验证输出帧率模式是自动判断的，而且每帧只编码一次：
// 固定帧率视频按平均帧率输出就精确；可变帧率视频会返回每一帧的时间，
// 由 patchMP4VideoTimes 写进容器，保证逐帧时间与原视频一致。
func TestOutputTimingAuto(t *testing.T) {
	// 固定帧率：60fps，间隔只在 16/17ms 之间抖动（时间基刻度的正常现象）
	cfr := make([]float64, 0, 120)
	for i := 0; i < 120; i++ {
		cfr = append(cfr, float64(i)*0.016667)
	}
	fps, total, edges := computeOutputTiming(cfr, 120*0.016667)
	t.Logf("固定帧率：fps=%.2f 总帧数=%d", fps, total)
	if total != 120 {
		t.Fatalf("总帧数应该等于原视频帧数 120，实际 %d", total)
	}
	if edges != nil {
		t.Fatal("固定帧率视频不应该走逐帧改写时间的流程")
	}
	if fps < 59 || fps > 61 {
		t.Fatalf("固定帧率视频的帧率不对: %.2f", fps)
	}
	if diff := math.Abs(float64(total)/fps - 120*0.016667); diff > 0.05 {
		t.Fatalf("固定帧率视频的总时长偏差过大: %.4fs", diff)
	}

	// 可变帧率：间隔在 10ms / 30ms 之间跳变
	vfr := make([]float64, 0, 120)
	current := 0.0
	for i := 0; i < 120; i++ {
		vfr = append(vfr, current)
		if i%3 == 0 {
			current += 0.03
		} else {
			current += 0.01
		}
	}
	fps, total, edges = computeOutputTiming(vfr, current)
	t.Logf("可变帧率：fps=%.2f 总帧数=%d", fps, total)
	if total != 120 {
		t.Fatalf("每帧只编码一次，总帧数应该等于原视频帧数，实际 %d", total)
	}
	if edges == nil {
		t.Fatal("可变帧率视频应该返回逐帧时间表")
	}
	// 时间表必须逐帧对得上原视频，并且最后一项是结束时间
	if len(edges) != len(vfr)+1 {
		t.Fatalf("时间表长度应该是帧数+1，实际 %d", len(edges))
	}
	for i := range vfr {
		if diff := math.Abs(edges[i] - (vfr[i] - vfr[0])); diff > 1e-9 {
			t.Fatalf("第 %d 帧的时间不对: %v != %v", i, edges[i], vfr[i]-vfr[0])
		}
	}
	if diff := math.Abs(edges[len(edges)-1] - (current - vfr[0])); diff > 1e-9 {
		t.Fatalf("最后一帧的结束时间不对: %v", edges[len(edges)-1])
	}

	// 模拟 enginStart.mp4 那种 13~30ms 抖动的可变帧率
	jitter := make([]float64, 0, 4000)
	current = 0
	for i := 0; i < 4000; i++ {
		jitter = append(jitter, current)
		switch i % 3 {
		case 0:
			current += 0.013256
		case 1:
			current += 0.015800
		default:
			current += 0.030000
		}
	}
	fps, total, edges = computeOutputTiming(jitter, current)
	t.Logf("抖动可变帧率：fps=%.2f 总帧数=%d 时间表长度=%d", fps, total, len(edges))
	if total != len(jitter) {
		t.Fatalf("总帧数应该等于原视频帧数，实际 %d", total)
	}
	if edges == nil || len(edges) != len(jitter)+1 {
		t.Fatal("抖动可变帧率的时间表不对")
	}
}


// TestOutputRotated 用竖屏录制 + 旋转 90° 的视频输出一小段，验证顺序解码那条链路
// 也正确套用了旋转（否则画面会错位/花屏）。
func TestOutputRotated(t *testing.T) {
	if _, err := os.Stat("enginStart.mp4"); err != nil {
		t.Skip("缺少 enginStart.mp4")
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)
	cfg := defaultVideoConfig()
	cfg.VideoConfig.Rotate = 90
	normalizeVideoConfig(&cfg)
	m := NewRotaenoVideoManager(cfg, newLog)
	if err := m.InitVideo("enginStart.mp4"); err != nil {
		t.Fatalf("加载视频失败: %s", err)
	}
	defer m.Stop()
	waitReading(t, m)

	m.mutex.Lock()
	if len(m.times) > 60 {
		m.times = m.times[:60]
		m.degrees = m.degrees[:60]
	}
	m.mutex.Unlock()

	outPath := filepath.Join(testOutDir(), "rotated.mp4")
	cost := runOutput(t, m, outPath)
	t.Logf("旋转后的 60 帧输出用时 %v", cost)
	checkOutput(t, outPath)
}

// TestVideoRotation 验证「旋转原视频」：图像要被转过来，四角色块也要从转正后的画面里读。
// enginStart.mp4 是 1080x2414 的竖屏录制（录制时画面转了 90°）。
func TestVideoRotation(t *testing.T) {
	if _, err := os.Stat("enginStart.mp4"); err != nil {
		t.Skip("缺少 enginStart.mp4")
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)

	// 1. 不旋转：画面还是 1080x2414
	cfg := defaultVideoConfig()
	normalizeVideoConfig(&cfg)
	plain := NewRotaenoVideoManager(cfg, newLog)
	defer plain.Stop()
	if err := plain.InitVideo("enginStart.mp4"); err != nil {
		t.Fatalf("加载视频失败: %s", err)
	}
	waitReading(t, plain)
	img, err := plain.GetImageByFrame(100)
	if err != nil {
		t.Fatalf("读取原方向画面失败: %s", err)
	}
	t.Logf("不旋转时画面尺寸 %v", img.Bounds())
	if img.Bounds().Dx() != 1080 || img.Bounds().Dy() != 2414 {
		t.Fatalf("不旋转时尺寸不对: %v", img.Bounds())
	}

	// 2. 顺时针旋转 90°：画面宽高互换，角度也按旋转后的画面解析
	cfg = defaultVideoConfig()
	cfg.VideoConfig.Rotate = 90
	normalizeVideoConfig(&cfg)
	rotated := NewRotaenoVideoManager(cfg, newLog)
	if err := rotated.InitVideo("enginStart.mp4"); err != nil {
		t.Fatalf("加载视频失败: %s", err)
	}
	defer rotated.Stop()
	waitReading(t, rotated)

	img, err = rotated.GetImageByFrame(100)
	if err != nil {
		t.Fatalf("读取旋转后画面失败: %s", err)
	}
	t.Logf("旋转 90° 后画面尺寸 %v", img.Bounds())
	if img.Bounds().Dx() != 2414 || img.Bounds().Dy() != 1080 {
		t.Fatalf("旋转 90° 后尺寸应该宽高互换: %v", img.Bounds())
	}
	rotated.mutex.Lock()
	degreeCount := len(rotated.degrees)
	rotated.mutex.Unlock()
	if degreeCount == 0 {
		t.Fatal("旋转后没有解析出角度，说明四角色块读取失败了")
	}
	// 对比一下两种方向下角度的“像不像真实旋转”：统计非零帧占比和帧间最大跳变
	for _, item := range []struct {
		name string
		m    *RotaenoVideoManager
	}{{"不旋转", plain}, {"旋转90", rotated}} {
		item.m.mutex.Lock()
		nonzero := 0
		maxDelta := 0.0
		for i := 1; i < len(item.m.degrees); i++ {
			if item.m.degrees[i] > degreeEpsilon {
				nonzero++
			}
			delta := math.Abs(item.m.degrees[i] - item.m.degrees[i-1])
			if delta > math.Pi {
				delta = 2*math.Pi - delta
			}
			if delta > maxDelta {
				maxDelta = delta
			}
		}
		item.m.mutex.Unlock()
		t.Logf("%s：非零角度帧 %d/%d，帧间最大跳变 %.1f 度", item.name, nonzero, degreeCount, maxDelta*180/math.Pi)
	}
	writePNG(t, "rotate90_05000.png", rotated.renderFrame(5000, nil))
}

// TestOutputFullVFR 整段输出一个可变帧率视频（enginStart.mp4），
// 重点验证视频时长和音轨时长一致——之前的实现会把视频压短几十秒。
func TestOutputFullVFR(t *testing.T) {
	if os.Getenv("ROTAENO_FULL_OUTPUT") == "" {
		t.Skip("需要设置 ROTAENO_FULL_OUTPUT=1 才会执行整段输出")
	}
	if _, err := os.Stat("enginStart.mp4"); err != nil {
		t.Skip("缺少 enginStart.mp4")
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)
	cfg := defaultVideoConfig()
	normalizeVideoConfig(&cfg)
	m := NewRotaenoVideoManager(cfg, newLog)
	if err := m.InitVideo("enginStart.mp4"); err != nil {
		t.Fatalf("加载视频失败: %s", err)
	}
	defer m.Stop()
	waitReading(t, m)

	outPath := filepath.Join(testOutDir(), "full_vfr.mp4")
	cost := runOutput(t, m, outPath)
	t.Logf("整段输出用时 %v", cost)

	// 逐帧校验：每一帧的显示时间都必须等于原视频那一帧的时间
	m.mutex.Lock()
	want := make([]float64, len(m.times))
	copy(want, m.times)
	m.mutex.Unlock()
	for i := range want {
		want[i] -= want[0]
	}
	verifyFrameTimes(t, outPath, want)

	cmd := exec.Command(ffprobePath(), "-v", "error",
		"-show_entries", "stream=codec_type,duration,nb_frames,r_frame_rate",
		"-of", "csv=p=0", outPath)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe 失败: %s, %s", err, out)
	}
	t.Logf("输出视频信息:\n%s", out)

	// 解析各流时长，视频不能比音频短（否则就是播放速度被压快了）
	videoDuration := 0.0
	audioDuration := 0.0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ",")
		for _, field := range fields {
			if value, err := strconv.ParseFloat(field, 64); err == nil && value > 1 {
				if strings.HasPrefix(line, "video") && videoDuration == 0 {
					videoDuration = value
				}
				if strings.HasPrefix(line, "audio") && audioDuration == 0 {
					audioDuration = value
				}
			}
		}
	}
	t.Logf("视频时长 %.3fs，音频时长 %.3fs", videoDuration, audioDuration)
	if videoDuration <= 0 || audioDuration <= 0 {
		t.Fatal("没能解析出音视频时长")
	}
	if diff := math.Abs(videoDuration - audioDuration); diff > 0.5 {
		t.Fatalf("音视频时长相差 %.3fs，视频速度不正确", diff)
	}
}

// verifyFrameTimes 逐帧比对输出视频的显示时间和期望值。
// 用 packet 而不是 frame 来取时间，不需要解码，几万帧也很快。
func verifyFrameTimes(t *testing.T, path string, want []float64) {
	t.Helper()
	cmd := exec.Command(ffprobePath(), "-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "packet=pts_time",
		"-of", "default=noprint_wrappers=1:nokey=1", path)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("读取输出帧时间失败: %s", err)
	}
	fields := strings.Fields(string(out))
	if len(fields) != len(want) {
		t.Fatalf("输出帧数 %d 和期望帧数 %d 不一致", len(fields), len(want))
	}
	worst := 0.0
	for i, field := range fields {
		value, err := strconv.ParseFloat(field, 64)
		if err != nil {
			t.Fatalf("解析第 %d 帧时间失败: %s", i, err)
		}
		// 允许 1 个 1/90000 时间基刻度的误差（约 11 微秒）
		diff := math.Abs(value - want[i])
		if diff > worst {
			worst = diff
		}
		if diff > 1.0/90000 {
			t.Fatalf("第 %d 帧时间不对：输出 %.6f，期望 %.6f（差 %.6fs）", i, value, want[i], diff)
		}
	}
	t.Logf("逐帧时间校验通过：%d 帧，最大误差 %.2f 微秒", len(fields), worst*1e6)
}

// TestOutputVFRExact 验证可变帧率输出「每一帧的显示时间都等于原视频」。
func TestOutputVFRExact(t *testing.T) {
	if _, err := os.Stat("enginStart.mp4"); err != nil {
		t.Skip("缺少 enginStart.mp4")
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)
	cfg := defaultVideoConfig()
	normalizeVideoConfig(&cfg)
	m := NewRotaenoVideoManager(cfg, newLog)
	if err := m.InitVideo("enginStart.mp4"); err != nil {
		t.Fatalf("加载视频失败: %s", err)
	}
	defer m.Stop()
	waitReading(t, m)

	// 截取前 200 帧（含 13/16/30ms 三种间隔，足够暴露累积误差）
	const count = 200
	m.mutex.Lock()
	m.times = m.times[:count]
	m.degrees = m.degrees[:count]
	want := make([]float64, count)
	copy(want, m.times)
	m.mutex.Unlock()
	for i := range want {
		want[i] -= want[0]
	}

	outPath := filepath.Join(testOutDir(), "vfr_exact.mp4")
	cost := runOutput(t, m, outPath)
	t.Logf("输出 %d 帧用时 %v", count, cost)
	verifyFrameTimes(t, outPath, want)
}

// TestOutputShort 只输出前 90 帧，验证编码链路是否正常
func TestOutputShort(t *testing.T) {
	m := loadTestVideo(t, "Stargazer.mp4")
	defer m.Stop()

	m.mutex.Lock()
	if len(m.times) > 90 {
		m.times = m.times[:90]
		m.degrees = m.degrees[:90]
	}
	m.mutex.Unlock()

	outPath := filepath.Join(testOutDir(), "short.mp4")
	cost := runOutput(t, m, outPath)
	t.Logf("90 帧输出用时 %v", cost)
	checkOutput(t, outPath)
}

// TestOutputFull 输出整段视频，用于验证长时间输出与音画同步（耗时较长）
func TestOutputFull(t *testing.T) {
	if os.Getenv("ROTAENO_FULL_OUTPUT") == "" {
		t.Skip("需要设置 ROTAENO_FULL_OUTPUT=1 才会执行整段输出")
	}
	m := loadTestVideo(t, "Stargazer.mp4")
	defer m.Stop()

	outPath := filepath.Join(testOutDir(), "full.mp4")
	cost := runOutput(t, m, outPath)
	t.Logf("整段输出用时 %v", cost)
	checkOutput(t, outPath)
}

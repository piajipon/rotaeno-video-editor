package main

// 时间线映射的单元测试：不依赖真实视频，直接构造两个时间表来验证就近取帧和“以谁为准”。

import (
	"path/filepath"
	"testing"
)

func TestTimelineMapping(t *testing.T) {
	// nearestFrameIndex：最近的帧；刚好在正中间时取后一帧；超出 [0, 时长] 返回 -1
	times := []float64{0, 0.5, 1.0}
	if got := nearestFrameIndex(times, 0.1, 1.2); got != 0 {
		t.Fatalf("0.1 最近应是第 0 帧，得到 %d", got)
	}
	if got := nearestFrameIndex(times, 0.4, 1.2); got != 1 {
		t.Fatalf("0.4 最近应是第 1 帧，得到 %d", got)
	}
	if got := nearestFrameIndex(times, 1.3, 1.2); got != -1 {
		t.Fatalf("超出时长应返回 -1，得到 %d", got)
	}
	if got := nearestFrameIndex(times, -0.1, 1.2); got != -1 {
		t.Fatalf("负时间应返回 -1，得到 %d", got)
	}

	m := &RotaenoVideoManager{log: NewLog(filepath.Join(testOutDir(), "test.log"), INFO)}
	m.config = defaultVideoConfig()
	normalizeVideoConfig(&m.config)
	m.config.BackgroundConfig.VideoEnable = true
	m.config.BackgroundConfig.VideoPath = "bg.mp4"
	m.config.BackgroundConfig.VideoOffset = 0.25
	m.times = []float64{0, 0.5, 1.0, 1.5}
	m.degrees = []float64{0, 0.1, 0.2, 0.3}
	m.meta.Duration = 2.0
	// 背景视频只有 1.2 秒（0 / 0.25 / 0.75 / 1.0 四帧）
	m.bg = &backgroundVideo{path: "bg.mp4", times: []float64{0, 0.25, 0.75, 1.0}, meta: videoMeta{Duration: 1.2}}
	m.tlFinal = true

	// 以主视频为准：时间线就是主视频的；背景视频按 主视频时间 - 偏移 就近取帧
	m.rebuildTimelineLocked()
	if len(m.tlTimes) != 4 || m.tlTimes[3] != 1.5 {
		t.Fatalf("以主视频为准时时间线应为 m.times，得到 %v", m.tlTimes)
	}
	wantBg := []int{-1, 1, 2, -1}
	for k, want := range wantBg {
		if m.tlBg[k] != want || m.tlMain[k] != k {
			t.Fatalf("第 %d 帧映射错误：main=%d bg=%d（bg 期望 %d）", k, m.tlMain[k], m.tlBg[k], want)
		}
	}

	// 以背景视频为准：时间线是背景视频的（只有 1.2 秒），主视频按 背景视频时间 + 偏移 取帧
	m.config.BackgroundConfig.TimelineFrom = 1
	m.rebuildTimelineLocked()
	if len(m.tlTimes) != 4 || m.tlTimes[1] != 0.25 {
		t.Fatalf("以背景视频为准时时间线应换成背景视频的，得到 %v", m.tlTimes)
	}
	wantMain := []int{1, 1, 2, 3}
	for k, want := range wantMain {
		if m.tlMain[k] != want || m.tlBg[k] != k {
			t.Fatalf("第 %d 帧映射错误：main=%d（期望 %d） bg=%d", k, m.tlMain[k], want, m.tlBg[k])
		}
		if m.tlDegrees[k] != m.degrees[want] {
			t.Fatalf("第 %d 帧角度没有跟着主视频帧映射：%v", k, m.tlDegrees[k])
		}
	}

	// 取消启用背景视频后（界面会同时把 TimelineFrom 置 0），回到主视频时间线
	m.config.BackgroundConfig.TimelineFrom = 0
	m.config.BackgroundConfig.VideoEnable = false
	m.rebuildTimelineLocked()
	if len(m.tlTimes) != 4 || m.tlTimes[3] != 1.5 || m.tlBg[1] != -1 {
		t.Fatalf("关闭背景视频后应回到纯主视频时间线：%v %v", m.tlTimes, m.tlBg)
	}
}

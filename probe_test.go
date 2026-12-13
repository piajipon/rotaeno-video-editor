package main

// 本文件测试「视频自带旋转标记」的处理。
//
// 手机录的视频常常是「竖着存 + 一个 90° 旋转标记」（Display Matrix），
// 播放器读到标记会自动转正。程序现在不再传 -noautorotate，ffmpeg 会先按标记转正，
// 所以：
//   1. 解析出的宽高必须是「转正之后」的尺寸（否则算每帧字节数会错、预览会花）；
//   2. 用户再选「旋转原视频」是在这个基础上叠加的。

import (
	"image"
	"os"
	"path/filepath"
	"testing"
)

// TestProbeRotatedVideo 带 90° 旋转标记的视频，宽高要按转正后的尺寸算
func TestProbeRotatedVideo(t *testing.T) {
	// engineStart.mp4：手机录制，存储 1080x2414（竖）+ 90° 旋转标记，实际是横屏
	const video = "engineStart.mp4"
	if _, err := os.Stat(video); err != nil {
		t.Skip("缺少 engineStart.mp4（需要手动放到项目目录）")
	}
	meta, err := probeVideo(video)
	if err != nil {
		t.Fatalf("解析失败: %s", err)
	}
	t.Logf("解析结果: %dx%d rotation=%d", meta.Width, meta.Height, meta.Rotation)
	if meta.Rotation != 90 {
		t.Fatalf("应该识别到 90° 旋转标记，实际 %d", meta.Rotation)
	}
	if meta.Width != 2414 || meta.Height != 1080 {
		t.Fatalf("宽高应该是转正后的 2414x1080，实际 %dx%d", meta.Width, meta.Height)
	}
}

// TestRotateStacksOnAutorotate 解码出来的帧要和 meta 尺寸一致；
// 再选「旋转原视频」时，是在自动转正的基础上再转一次。
func TestRotateStacksOnAutorotate(t *testing.T) {
	const video = "engineStart.mp4"
	if _, err := os.Stat(video); err != nil {
		t.Skip("缺少 engineStart.mp4（需要手动放到项目目录）")
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)

	cases := []struct {
		name       string
		rotate     int
		wantWidth  int
		wantHeight int
	}{
		{"不额外旋转：跟随旋转标记转正", 0, 2414, 1080},
		{"手动再逆时针转 90°：叠加后回到竖的", 270, 1080, 2414},
	}
	for _, item := range cases {
		cfg := defaultVideoConfig()
		normalizeVideoConfig(&cfg)
		cfg.VideoConfig.Rotate = item.rotate
		m := NewRotaenoVideoManager(cfg, newLog)
		if err := m.InitVideo(video); err != nil {
			m.Stop()
			t.Fatalf("%s：加载失败 %s", item.name, err)
		}
		// 只解第一帧看看尺寸，拿到就结束（不用等整段解析完）
		var frameWidth, frameHeight int
		err := m.streamVideoFrames(func(index int, img *image.RGBA) bool {
			frameWidth, frameHeight = img.Bounds().Dx(), img.Bounds().Dy()
			return false
		})
		m.Stop()
		if err != nil {
			t.Fatalf("%s：解码失败 %s", item.name, err)
		}
		t.Logf("%s：帧尺寸 %dx%d", item.name, frameWidth, frameHeight)
		if frameWidth != item.wantWidth || frameHeight != item.wantHeight {
			t.Fatalf("%s：帧尺寸应该是 %dx%d，实际 %dx%d",
				item.name, item.wantWidth, item.wantHeight, frameWidth, frameHeight)
		}
	}
}

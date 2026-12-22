package main

// 本文件是**不依赖视频文件**的测试：渲染一帧没有视频时的画面（背景 + 圆环）。
// 涉及视频的渲染/输出测试需要几百 MB 的录屏素材，已从仓库中移除，
// 保证干净的 clone 上跑 `go test ./...` 不会一片红、也不用到处 skip。
//
// 输出目录用环境变量 ROTAENO_TEST_OUT 指定，默认是系统临时目录。

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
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

// TestRenderNoVideo 验证还没加载视频时也能渲染出背景和圆环（不是一片灰）
func TestRenderNoVideo(t *testing.T) {
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), DEBUG)
	cfg := defaultVideoConfig()
	normalizeVideoConfig(&cfg)
	m := NewRotaenoVideoManager(cfg, newLog)
	defer m.Stop()

	img := m.renderFrame(0, nil, nil)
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

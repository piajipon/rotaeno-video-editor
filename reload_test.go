package main

// 本文件测试“重新解析视频”时的状态机。
//
// 背景：改「旋转原视频」和点 HDR 设置的「确定」都会重新解析视频，两者都要让界面
// 临时禁用这些控件。界面是看 ReadingVideo() 判断的，所以这个标志必须在整段解析
// 期间保持 true——包括 InitVideo 里同步探测 ffprobe 的那几百毫秒。

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"fyne.io/fyne/v2/test"
)

// TestReloadKeepsReading 重新解析时要一直处于“读取中”，直到新的解析真正结束。
// 没有测试视频时跳过（它们不在仓库里）。
func TestReloadKeepsReading(t *testing.T) {
	video := ""
	for _, name := range []string{"HDR视频2.mp4", "Stargazer.mp4", "enginStart.mp4"} {
		if _, err := os.Stat(name); err == nil {
			video = name
			break
		}
	}
	if video == "" {
		t.Skip("缺少测试视频（需要手动放到项目目录）")
	}
	t.Logf("用 %s 测试", video)
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)
	m := NewRotaenoVideoManager(defaultVideoConfig(), newLog)
	defer m.Stop()

	if err := m.InitVideo(video); err != nil {
		t.Fatalf("第一次加载失败: %s", err)
	}
	m.StopReading()
	for index := 0; index < 200 && m.ReadingVideo(); index++ {
		time.Sleep(50 * time.Millisecond)
	}

	// 把状态摆成“上一轮已经解析完”的样子（真实场景里这时用户点了确定或改旋转）
	m.mutex.Lock()
	m.readingVideo = false
	m.timesDone = true
	m.degreesDone = true
	m.audioDone = true
	m.mutex.Unlock()

	// 重新解析：探测期间不能被状态循环判成“已经完成”。
	// 用一个很密的轮询盯住 ReadingVideo，抓“中途掉成 false”的瞬间。
	dropped := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		// 先等 InitVideo 把 readingVideo 置成 true（探测开始）
		for !m.ReadingVideo() {
			select {
			case <-done:
				return
			default:
			}
			time.Sleep(time.Millisecond)
		}
		for {
			select {
			case <-done:
				return
			default:
			}
			if !m.ReadingVideo() {
				dropped <- "探测期间 ReadingVideo 掉成了 false"
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	err := m.InitVideo(video)
	close(done)
	if err != nil {
		t.Fatalf("重新加载失败: %s", err)
	}
	select {
	case reason := <-dropped:
		t.Fatalf("%s：界面会提前解禁“旋转原视频”和 HDR 设置", reason)
	default:
	}
	if !m.ReadingVideo() {
		t.Fatal("重新解析刚发起，ReadingVideo 却是 false")
	}
	// 探测窗口里状态循环会转好几圈，这里再观察一会儿
	for index := 0; index < 12; index++ {
		time.Sleep(50 * time.Millisecond)
		if !m.ReadingVideo() {
			t.Fatalf("重新解析第 %d 次检查时 ReadingVideo 变成了 false", index+1)
		}
	}
}

// TestApplyHDREntersReading HDR 设置里点“确定”后，要当作视频读取中处理：
// 界面上的「旋转原视频」和 HDR 设置都临时禁用，解析结束再放开。
// 没有测试视频时跳过（它们不在仓库里）。
func TestApplyHDREntersReading(t *testing.T) {
	video := ""
	for _, name := range []string{"HDR视频2.mp4", "Stargazer.mp4", "enginStart.mp4"} {
		if _, err := os.Stat(name); err == nil {
			video = name
			break
		}
	}
	if video == "" {
		t.Skip("缺少测试视频（需要手动放到项目目录）")
	}
	a := test.NewApp()
	defer a.Quit()
	w := new(RotaenoEditerWindow)
	w.setup(a, filepath.Join(testOutDir(), "apply_hdr.json"))
	defer func() {
		w.videoManager.Stop()
		close(w.stopChan)
	}()

	// 先把视频读完，回到“用户可以点确定”的状态
	w.config.InputFile = video
	if err := w.videoManager.InitVideo(video); err != nil {
		t.Fatalf("加载失败: %s", err)
	}
	w.videoManager.StopReading()
	for index := 0; index < 300 && w.videoManager.ReadingVideo(); index++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // 让状态循环把“已完成”的状态刷出来
	w.refreshLoadingState()

	// 点确定
	w.applyHDRSetting()
	if !w.videoManager.ReadingVideo() {
		t.Fatal("点确定后应当重新解析视频")
	}
	if !w.selectRotate.Disabled() {
		t.Fatal("点确定后“旋转原视频”应当被临时禁用")
	}
	if !w.checkHDR.Disabled() {
		t.Fatal("点确定后 HDR 设置应当被临时禁用")
	}

	// 解析结束（这里直接停掉）后要能再用
	w.videoManager.StopReading()
	for index := 0; index < 300 && w.videoManager.ReadingVideo(); index++ {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	w.refreshLoadingState()
	if w.selectRotate.Disabled() {
		t.Fatal("解析结束后“旋转原视频”应当恢复可用")
	}
}

package main

// 本文件是「解析进度必须逐步推进」的回归测试。
//
// 历史问题：音频频谱原先要等时间戳全部读完才开始计算，而可预览帧数取的是
// 「时间戳 / 角度 / 频谱」三者的最小值，于是整个时间戳阶段进度一直是 0，
// 直到音频算完才突然跳到 100%（157 秒的视频要卡 34 秒）。
// 现在三路并行（并且时间戳改用 packet 索引，速度提升两个数量级），
// 这里检查进度在解析过程中确实出现过中间值。

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReadingProgressAdvances 采样解析进度，要求出现过多次中间值而不是 0 → 100%
func TestReadingProgressAdvances(t *testing.T) {
	// 测试用的录屏不随仓库分发，缺文件时直接跳过
	if _, err := os.Stat("Stargazer.mp4"); err != nil {
		t.Skip("缺少 Stargazer.mp4（需要手动放到项目目录后才会执行）")
	}
	newLog := NewLog(filepath.Join(testOutDir(), "test.log"), INFO)
	cfg := defaultVideoConfig()
	normalizeVideoConfig(&cfg)
	m := NewRotaenoVideoManager(cfg, newLog)
	defer m.Stop()

	begin := time.Now()
	if err := m.InitVideo("Stargazer.mp4"); err != nil {
		t.Fatal(err)
	}
	middle := 0
	lastRead := -1
	var total int
	for {
		time.Sleep(150 * time.Millisecond)
		m.mutex.Lock()
		readFrame := m.readFrame
		total = m.meta.FrameCount
		times := len(m.times)
		degrees := len(m.degrees)
		spectrum := len(m.spectrum)
		done := m.timesDone && m.degreesDone && (m.audioDone || !m.meta.HasAudio)
		m.mutex.Unlock()

		if readFrame != lastRead {
			t.Logf("%5.1fs  readFrame=%5d / %d  (times=%d degrees=%d spectrum=%d)",
				time.Since(begin).Seconds(), readFrame, total, times, degrees, spectrum)
			lastRead = readFrame
		}
		if readFrame > 0 && readFrame < total {
			middle++
		}
		if done {
			if readFrame != total {
				t.Fatalf("解析完成时可预览帧数 %d != 总帧数 %d", readFrame, total)
			}
			break
		}
		if time.Since(begin) > 3*time.Minute {
			t.Fatal("解析超时")
		}
	}
	t.Logf("解析总耗时 %v，进度出现中间值 %d 次", time.Since(begin), middle)
	if middle < 3 {
		t.Fatal("解析过程中进度几乎没有出现中间值，可能又卡在 0 了")
	}
}

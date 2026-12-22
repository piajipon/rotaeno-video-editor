package main

// 本文件负责“时间线”：把主视频（有角度、有音频频谱）和背景视频（只有时间）对齐到同一条时间轴上。
//
// 默认以主视频为准：输出帧数、每帧时间就是主视频的；对每一帧按“背景视频时间 = 主视频时间 - 偏移”
// 找到背景视频里最近的一帧。
// 选了「以背景视频为准」后反过来：帧数、每帧时间按背景视频来，主视频的帧按
// “主视频时间 = 背景视频时间 + 偏移”就近取；超出范围的帧就不画那个视频。
//
// 解析出来的主视频原始数据（times / degrees / spectrum）一直保留着不动，这里只是提前算好映射，
// 所以切换“以谁为准”或改偏移都不需要重新解析主视频。

import "sort"

// nearestFrameIndex 在递增的时间表里找最接近 t 的那一帧；t 超出 [0, duration] 返回 -1（不显示）
func nearestFrameIndex(times []float64, t, duration float64) int {
	if len(times) == 0 || t < 0 || t > duration {
		return -1
	}
	i := sort.SearchFloat64s(times, t)
	if i <= 0 {
		return 0
	}
	if i >= len(times) {
		return len(times) - 1
	}
	if t-times[i-1] < times[i]-t {
		return i - 1
	}
	return i
}

// rebuildTimelineLocked 根据当前配置和两个视频的状态重新生成时间线（调用前必须持有 m.mutex）。
func (m *RotaenoVideoManager) rebuildTimelineLocked() {
	bg := m.bg
	bgCfg := m.config.BackgroundConfig
	bgOn := bg != nil && bgCfg.VideoEnable && bgCfg.VideoPath == bg.path
	mainOn := len(m.times) > 0
	if !m.tlFinal {
		if len(m.times) == 0 && bgOn {
			// 主视频还没加载、只有背景视频：先按背景视频自己的时间线走
			n := len(bg.times)
			m.tlTimes = bg.times
			m.tlMain = make([]int, n)
			m.tlBg = make([]int, n)
			m.tlDegrees = make([]float64, n)
			for k := 0; k < n; k++ {
				m.tlMain[k] = -1
				m.tlBg[k] = k
			}
			m.tlFromBg = true
			return
		}
		// 解析还没结束：先按主视频自己的帧号走（预览只能看到已经解析出来的帧）
		m.tlFromBg = false
		m.tlTimes = m.times
		m.tlMain = make([]int, len(m.times))
		m.tlBg = make([]int, len(m.times))
		m.tlDegrees = m.degrees
		for i := range m.tlMain {
			m.tlMain[i] = i
			m.tlBg[i] = -1
		}
		return
	}
	// 以哪个视频为准：选的那个没加载时，实际按已经加载的那个来
	fromBg := bgCfg.TimelineFrom == 1 && bgOn
	if !fromBg && !mainOn && bgOn {
		// 主视频还没加载，只能按背景视频
		fromBg = true
	}
	m.tlFromBg = fromBg
	if fromBg {
		n := len(bg.times)
		m.tlTimes = bg.times
		m.tlMain = make([]int, n)
		m.tlBg = make([]int, n)
		m.tlDegrees = make([]float64, n)
		for k := 0; k < n; k++ {
			m.tlBg[k] = k
			idx := nearestFrameIndex(m.times, bg.times[k]+bgCfg.VideoOffset, m.meta.Duration)
			m.tlMain[k] = idx
			if idx >= 0 && idx < len(m.degrees) {
				m.tlDegrees[k] = m.degrees[idx]
			}
		}
		return
	}
	n := len(m.times)
	m.tlTimes = m.times
	m.tlMain = make([]int, n)
	m.tlBg = make([]int, n)
	m.tlDegrees = m.degrees
	for k := 0; k < n; k++ {
		m.tlMain[k] = k
		m.tlBg[k] = -1
		if bgOn {
			m.tlBg[k] = bg.indexAt(m.times[k] - bgCfg.VideoOffset)
		}
	}
}

// SetBackgroundVideo 加载用户选中的背景视频（只读每帧时间，不解码角度也不分析音频）。
// 路径写进配置由调用方负责；这里只管把视频读进来并重建时间线。
func (m *RotaenoVideoManager) SetBackgroundVideo(path string) error {
	bg, err := loadBackgroundVideo(path, m.log)
	if err != nil {
		return err
	}
	m.mutex.Lock()
	m.bg = bg
	m.rebuildTimelineLocked()
	m.updateReadFrameLocked()
	m.mutex.Unlock()
	m.requestDraw()
	return nil
}

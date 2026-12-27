package main

// 本文件负责音频相关的全部处理：
// 1. 用 ffmpeg 把原视频的音轨解码成单声道 16 位 PCM（在内存里，不落地成文件）；
// 2. 对每一帧画面所在的时间点做一次短时傅里叶变换，把频谱压缩成若干个对数分布的频带；
// 3. 把每一帧、每个频带的能量保存下来，供音频可视化随时读取。
//
// 之所以要把频谱压缩成固定数量的频带保存，是因为界面上的音频环参数（最低/最高频率、
// 分段数）随时会被用户改动，如果直接保存 FFT 原始结果，内存占用会非常大；
// 保存成 256 个对数频带后，任意频率范围都能从中插值出来，内存占用只有约 1KB/帧。

import (
	"encoding/binary"
	"io"
	"math"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"gonum.org/v1/gonum/dsp/fourier"
)

const (
	// 解码音频时统一重采样的采样率
	audioSampleRate = 44100
	// 每一帧做 FFT 的窗口长度（采样点），越大低频分辨率越高，但时间分辨率越低
	audioFFTSize = 4096
	// 频谱压缩后保留的对数频带数量
	audioBandNum = 256
	// 对数频带覆盖的最低频率
	audioMinHz = 20.0
	// 对数频带覆盖的最高频率
	audioMaxHz = 20000.0
	// 计算频带能量时每次批量处理多少帧，用于让界面能边解析边预览
	audioBatchFrames = 256
)

// 音频分析相关的全局预计算数据，只初始化一次
var (
	audioWindowOnce sync.Once
	// Hann 窗，用于减少频谱泄漏
	audioWindow []float64
	// 每个对数频带的中心频率所对应的 FFT bin 下标
	audioBandBin []int
)

// initAudioTables 预计算 Hann 窗和频带映射表
func initAudioTables() {
	audioWindowOnce.Do(func() {
		audioWindow = make([]float64, audioFFTSize)
		half := audioFFTSize - 1
		for i := range audioWindow {
			audioWindow[i] = 0.5 * (1 - math.Cos(2*math.Pi*float64(i)/float64(half)))
		}
		audioBandBin = make([]int, audioBandNum)
		ratio := audioMaxHz / audioMinHz
		for b := 0; b < audioBandNum; b++ {
			// 取每个频带的几何中心频率
			center := audioMinHz * math.Pow(ratio, (float64(b)+0.5)/audioBandNum)
			bin := int(math.Round(center * float64(audioFFTSize) / audioSampleRate))
			if bin < 0 {
				bin = 0
			}
			if bin > audioFFTSize/2 {
				bin = audioFFTSize / 2
			}
			audioBandBin[b] = bin
		}
	})
}

// readAudio 解码原视频的音轨并按帧计算频谱。
// 它和「读角度」「读时间戳」是并行启动的：先把整段音轨解码成 PCM（这一步不需要时间戳），
// 再一边等时间戳一边逐帧算频谱，这样音频进度不会拖在时间戳后面。
func (m *RotaenoVideoManager) readAudio() {
	m.log.Debug("enter readAudio")
	defer m.log.Debug("exit readAudio")
	defer func() {
		m.mutex.Lock()
		m.readingAudio = false
		m.audioDone = true
		m.mutex.Unlock()
	}()

	if !m.meta.HasAudio {
		m.log.Info("video has no audio stream, skip audio analyze")
		return
	}
	samples := m.decodeAudioSamples()
	if samples == nil {
		return
	}
	m.analyzeSpectrum(samples)
}

// decodeAudioSamples 把整段音轨解码成单声道 16bit PCM。
// 失败或被中断时返回 nil。
func (m *RotaenoVideoManager) decodeAudioSamples() []int16 {
	if mobileMedia {
		return mobileDecodeAudioSamples(m)
	}
	start := time.Now()
	cmd := exec.Command(
		ffmpegPath(),
		"-v", "error",
		"-i", m.filePath,
		"-map", "0:a:0",
		"-vn",
		"-ac", "1",
		"-ar", strconv.Itoa(audioSampleRate),
		"-acodec", "pcm_s16le",
		"-f", "s16le",
		"pipe:1",
	)
	hideCommandWindow(cmd)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.log.Error("get audio stdout pipe failed: %s", err.Error())
		m.setFailStatus("读取音频失败")
		return nil
	}
	if err := cmd.Start(); err != nil {
		m.log.Error("start ffmpeg for audio failed: %s", err.Error())
		m.setFailStatus("读取音频失败")
		return nil
	}

	data, err := io.ReadAll(stdout)
	if err != nil {
		m.log.Error("read audio data failed: %s", err.Error())
	}
	if err := cmd.Wait(); err != nil {
		m.log.Error("ffmpeg for audio end with error: %s", err.Error())
	}
	if m.stopRequested() {
		return nil
	}

	// s16le -> []int16，直接用 int16 保存可以把内存占用压到一半
	sampleCount := len(data) / 2
	samples := make([]int16, sampleCount)
	for i := 0; i < sampleCount; i++ {
		samples[i] = int16(binary.LittleEndian.Uint16(data[i*2:]))
	}
	m.log.Info("get %d audio samples (%.3fs) in %v, duration %.3fs",
		sampleCount, float64(sampleCount)/audioSampleRate, time.Since(start),
		float64(sampleCount)/audioSampleRate)
	return samples
}

// analyzeSpectrum 逐帧计算频谱频带能量。
// 时间戳是边解析边到的，这里算完当前能算的帧就等一会儿再继续，
// 直到时间戳全部读完并且所有帧都算过为止。
func (m *RotaenoVideoManager) analyzeSpectrum(samples []int16) {
	initAudioTables()

	fft := fourier.NewFFT(audioFFTSize)
	window := make([]float64, audioFFTSize)
	coeff := make([]complex128, audioFFTSize/2+1)
	analyzed := 0
	for {
		if m.stopRequested() {
			return
		}
		m.mutex.Lock()
		times := m.times
		timesDone := m.timesDone
		m.mutex.Unlock()
		available := len(times)
		if analyzed >= available {
			if timesDone {
				break
			}
			// 时间戳还没读到这里，等一会儿再看
			time.Sleep(20 * time.Millisecond)
			continue
		}

		end := min(available, analyzed+audioBatchFrames)
		bands := make([][]float32, 0, end-analyzed)
		maxEnergy := 0.0
		for frame := analyzed; frame < end; frame++ {
			start := int(times[frame] * audioSampleRate)
			for i := 0; i < audioFFTSize; i++ {
				index := start + i
				if index < 0 || index >= len(samples) {
					window[i] = 0
				} else {
					window[i] = float64(samples[index]) / 32768 * audioWindow[i]
				}
			}
			coeff = fft.Coefficients(coeff, window)
			band := make([]float32, audioBandNum)
			for b := 0; b < audioBandNum; b++ {
				c := coeff[audioBandBin[b]]
				power := real(c)*real(c) + imag(c)*imag(c)
				band[b] = float32(power)
				if power > maxEnergy {
					maxEnergy = power
				}
			}
			bands = append(bands, band)
		}
		// 批量写回，避免频繁加锁；频谱下标必须和帧号一一对应，所以只能按顺序追加
		m.mutex.Lock()
		m.spectrum = append(m.spectrum, bands...)
		if maxEnergy > m.audioMaxEnergy {
			m.audioMaxEnergy = maxEnergy
		}
		m.updateReadFrameLocked()
		m.mutex.Unlock()
		analyzed = end
	}
	m.log.Info("audio spectrum analyze finished with %d frames, max energy %.3f", analyzed, m.audioMaxEnergy)
}

// ensureAudioValues 保证音频可视化所需的每帧数值已经计算到 frames 帧。
// 衰减是逐帧递推的，所以必须按顺序算；返回 true 表示缓存可用。
func (m *RotaenoVideoManager) ensureAudioValues(frames int) bool {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	rings := m.config.AudioConfig.Rings
	if len(rings) == 0 {
		return false
	}
	if m.audioValueVersion != m.configVersion {
		m.audioValues = make([][][]float32, len(rings))
		m.audioValueFrames = 0
		m.audioValueVersion = m.configVersion
	}
	if frames > len(m.times) {
		frames = len(m.times)
	}
	if frames > len(m.spectrum) {
		frames = len(m.spectrum)
	}
	if m.audioValues[0] != nil && m.audioValueFrames >= frames {
		return true
	}
	if len(m.audioValues) != len(rings) {
		m.audioValues = make([][][]float32, len(rings))
	}
	maxEnergy := m.audioMaxEnergy
	if maxEnergy <= 0 {
		maxEnergy = 1
	}
	from := 0
	if len(m.audioValues[0]) > 0 {
		from = len(m.audioValues[0])
	}
	for id := range rings {
		ring := &rings[id]
		// 预先算出每个分段覆盖的频带范围
		bandLow := make([]int, ring.Segments+1)
		logLow := math.Log(ring.LowHz)
		logHigh := math.Log(ring.HighHz)
		logMin := math.Log(audioMinHz)
		logScale := audioBandNum / (math.Log(audioMaxHz) - logMin)
		for i := 0; i <= ring.Segments; i++ {
			hz := math.Exp(logLow + (logHigh-logLow)*float64(i)/float64(ring.Segments))
			bandLow[i] = int((math.Log(hz) - logMin) * logScale)
			if bandLow[i] < 0 {
				bandLow[i] = 0
			}
			if bandLow[i] >= audioBandNum {
				bandLow[i] = audioBandNum - 1
			}
		}
		// 缓降：从满高度匀速落回 0 需要 Fall 秒，所以每秒下落 1/Fall。
		// Fall 为 0 表示不缓降，直接跟着当前响度走。
		dropPerSecond := 0.0
		if ring.Fall > 0 {
			dropPerSecond = 1 / ring.Fall
		}
		gain := ring.Gain
		values := m.audioValues[id]
		if len(values) == 0 {
			values = make([][]float32, 0, frames+64)
		}
		for frame := from; frame < frames; frame++ {
			row := make([]float32, ring.Segments)
			var prev []float32
			if frame > 0 && frame-1 < len(values) {
				prev = values[frame-1]
			}
			dt := 0.0
			if frame > 0 {
				dt = m.times[frame] - m.times[frame-1]
			}
			for i := 0; i < ring.Segments; i++ {
				b0 := bandLow[i]
				b1 := bandLow[i+1]
				if b1 <= b0 {
					b1 = b0 + 1
				}
				value := float32(loudnessToHeight(float64(segmentValue(m.spectrum[frame], b0, b1, maxEnergy)), gain))
				if prev != nil && dropPerSecond > 0 && dt > 0 {
					drop := float32(dropPerSecond * dt)
					if prev[i]-drop > value {
						value = prev[i] - drop
					}
				}
				if value < 0 {
					value = 0
				}
				if value > 1 {
					value = 1
				}
				row[i] = value
			}
			values = append(values, row)
		}
		m.audioValues[id] = values
	}
	m.audioValueFrames = frames
	return true
}

// segmentValue 计算某个分段（频带 b0 到 b1）的相对响度，结果在 0~1 之间。
// 用开方来压缩动态范围，让小音量也能看出起伏。
func segmentValue(band []float32, b0, b1 int, maxEnergy float64) float32 {
	sum := 0.0
	count := 0
	for b := b0; b < b1 && b < len(band); b++ {
		sum += float64(band[b])
		count++
	}
	if count == 0 {
		return 0
	}
	avg := sum / float64(count)
	value := math.Sqrt(avg) / math.Sqrt(maxEnergy)
	return float32(math.Min(value, 1))
}

// loudnessToHeight 把 0~1 的响度换算成 0~1 的高度比例。
// 先把响度按对数曲线铺到 0~1（低频小声也能看见一点起伏），再乘上「音量增益」；
// 增益大于 1 时同样的响度会更高，算出来超过满高度就按满高度处理。
func loudnessToHeight(rate, gain float64) float64 {
	if rate <= 0 {
		return 0
	}
	// ln(1 + 9x) / ln(10) 在 x=1 时等于 1、x→0 时趋于 0，是在 0~1 上的一条对数曲线
	value := math.Log(1+9*rate) / math.Log(10) * gain
	if value > 1 {
		return 1
	}
	return value
}

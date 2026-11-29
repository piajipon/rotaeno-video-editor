package main

// 本文件负责把渲染好的画面编码成最终视频，对应需求第 9、11 条以及进阶需求第 1 条。
//
// 旧的实现有好几个问题：自带 main 函数、没能把原视频的音频混进去、写 PNG 到临时目录再
// 用 concat 合成（占用大量磁盘且很慢）、中断后无法清理。这里全部重写：
// 1. 画面直接以原始 RGBA 通过管道喂给 ffmpeg，没有中间文件，内存占用基本恒定；
// 2. 原视频的音轨先完整提取成临时 m4a（优先直接复制，失败才重编码），再混流进输出；
// 3. 固定帧率视频按平均帧率输出；勾选“精确保留帧时间”时，用一个足够细的时间栅格
//    表示每一帧的真实时长，从而保留可变帧率视频的帧时间；
// 4. 输出过程随时可以中断，中断时会杀掉 ffmpeg、清理临时文件，不会留下损坏的视频。

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// 输出视频的编码质量，数值越小画质越好、文件越大
	outputCRF = 20
	// 输出视频的编码速度预设
	outputPreset = "medium"
)

// OutputInfo 是输出进度信息
type OutputInfo struct {
	// 已经输出的帧数
	Frame int
	// 需要输出的总帧数
	Total int
	// 当前输出到的画面，用于在预览框里实时显示
	Image *image.RGBA
	// 是否已经结束
	Done bool
	// 是否被用户中断
	Aborted bool
	// 结束时的提示信息
	Message string
	// 输出文件路径
	Output string
}

// lockedBuffer 是线程安全的字节缓冲，用来收集 ffmpeg 的错误输出
type lockedBuffer struct {
	mutex sync.Mutex
	buf   bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mutex.Lock()
	defer b.mutex.Unlock()
	return b.buf.String()
}

// videoEncoder 是通过管道接收原始 RGBA 画面的编码器
type videoEncoder struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stderr    *lockedBuffer
	width     int
	height    int
	frameSize int
	frames    int
	closed    bool
	// 最终输出路径
	outputPath string
	// 真正的写入路径（成功后重命名）
	tempPath string
	// 可变帧率视频的时间表：每一帧的开始时间 + 最后一帧的结束时间（秒）。
	// 非空时编码完成后会改写 MP4 里的时间表，让每帧的显示时间和原视频完全一致。
	frameEdges []float64
}

// newVideoEncoder 启动 ffmpeg 编码进程。
// frameEdges 非空表示原视频是可变帧率：编码时关掉 B 帧（保证解码顺序就是显示顺序），
// 编码完成后再用 patchMP4VideoTimes 把每帧时长精确改写成原视频的时间。
// 返回的 frameEdges 为 nil 时就是普通的固定帧率输出。
func newVideoEncoder(width, height int, fps float64, audioPath, outputPath string, frameEdges []float64) (*videoEncoder, error) {
	tempPath := outputPath + ".tmp.mp4"
	args := []string{
		"-y",
		"-v", "error",
		// 输入 0：从标准输入读取原始 RGBA 帧
		"-f", "rawvideo",
		"-pix_fmt", "rgba",
		"-s", fmt.Sprintf("%dx%d", width, height),
		"-r", strconv.FormatFloat(fps, 'f', 6, 64),
		"-i", "pipe:0",
	}
	if audioPath != "" {
		args = append(args, "-i", audioPath)
	}
	args = append(args, "-map", "0:v:0")
	if audioPath != "" {
		// 原视频的音频完整保留，不做裁切
		args = append(args, "-map", "1:a:0")
	}
	args = append(args,
		"-c:v", "libx264",
		"-preset", outputPreset,
		"-crf", strconv.Itoa(outputCRF),
		"-pix_fmt", "yuv420p",
	)
	if frameEdges != nil {
		// 不用 B 帧：这样解码顺序 == 显示顺序，改写 stts 之后每帧的显示时间就是 stts 累加值，
		// 不需要再处理 ctts 里的重排偏移。时间基固定 1/90000，和 MP4 源视频一致，
		// 改写后的帧时间可以精确还原原值。
		args = append(args, "-bf", "0", "-video_track_timescale", "90000")
	}
	args = append(args, "-movflags", "+faststart")
	if audioPath != "" {
		args = append(args, "-c:a", "copy")
	}
	args = append(args, tempPath)

	cmd := exec.Command(ffmpegPath(), args...)
	hideCommandWindow(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &videoEncoder{
		cmd:        cmd,
		stdin:      stdin,
		stderr:     stderr,
		width:      width,
		height:     height,
		frameSize:  width * height * 4,
		outputPath: outputPath,
		tempPath:   tempPath,
		frameEdges: frameEdges,
	}, nil
}

// WriteFrame 写入一帧画面
func (e *videoEncoder) WriteFrame(img *image.RGBA) error {
	if e.closed {
		return errors.New("编码器已经关闭")
	}
	if len(img.Pix) != e.frameSize {
		return fmt.Errorf("画面尺寸不匹配：期望 %d 字节，实际 %d 字节", e.frameSize, len(img.Pix))
	}
	if _, err := e.stdin.Write(img.Pix); err != nil {
		return fmt.Errorf("写入画面失败: %w, ffmpeg: %s", err, e.stderr.String())
	}
	e.frames++
	return nil
}

// Close 结束编码。success 为 false 时会杀掉进程并删除半成品
func (e *videoEncoder) Close(success bool) error {
	if e.closed {
		return nil
	}
	e.closed = true
	if !success {
		if e.cmd.Process != nil {
			e.cmd.Process.Kill()
		}
		e.cmd.Wait()
		os.Remove(e.tempPath)
		return errors.New("输出被中断")
	}
	e.stdin.Close()
	done := make(chan error, 1)
	go func() {
		done <- e.cmd.Wait()
	}()
	select {
	case err := <-done:
		if err != nil {
			os.Remove(e.tempPath)
			return fmt.Errorf("ffmpeg 编码失败: %w, %s", err, e.stderr.String())
		}
	case <-time.After(3 * time.Minute):
		if e.cmd.Process != nil {
			e.cmd.Process.Kill()
		}
		os.Remove(e.tempPath)
		return errors.New("ffmpeg 编码超时")
	}
	// 可变帧率视频：把容器里的每帧时间改写成原视频的真实时间
	if e.frameEdges != nil {
		if err := patchMP4VideoTimes(e.tempPath, e.frameEdges); err != nil {
			os.Remove(e.tempPath)
			return fmt.Errorf("写入每帧时间失败: %w", err)
		}
	}
	// 写入成功后才把临时文件改名成最终文件，避免中断时覆盖用户已有的视频
	os.Remove(e.outputPath)
	if err := os.Rename(e.tempPath, e.outputPath); err != nil {
		return fmt.Errorf("重命名输出文件失败: %w", err)
	}
	return nil
}

// StartOutput 开始输出视频，真正的编码在后台进行
func (m *RotaenoVideoManager) StartOutput(outputFile string) error {
	m.mutex.Lock()
	if m.outputing {
		m.mutex.Unlock()
		return errors.New("正在输出视频")
	}
	finished := m.timesDone && m.degreesDone && (m.audioDone || !m.meta.HasAudio)
	if !finished {
		m.mutex.Unlock()
		return errors.New("视频还没有解析完成")
	}
	if len(m.times) < 2 {
		m.mutex.Unlock()
		return errors.New("没有可输出的画面")
	}
	m.outputing = true
	m.mutex.Unlock()
	atomic.StoreInt32(&m.outputStop, 0)
	go m.runOutput(outputFile)
	return nil
}

// StopOutput 请求中断输出
func (m *RotaenoVideoManager) StopOutput() {
	atomic.StoreInt32(&m.outputStop, 1)
}

// Outputing 返回当前是否正在输出
func (m *RotaenoVideoManager) Outputing() bool {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return m.outputing
}

// outputStopped 返回输出是否已经被请求中断
func (m *RotaenoVideoManager) outputStopped() bool {
	return atomic.LoadInt32(&m.outputStop) != 0
}

// sendOutputProgress 推送输出进度。界面来不及处理就丢弃，保证不会拖慢输出速度
func (m *RotaenoVideoManager) sendOutputProgress(info OutputInfo) {
	select {
	case m.OutputChan <- info:
	default:
	}
}

// sendOutputFinal 推送最终结果。
// 这里会先清掉输出状态再发消息：界面收到结果后会立刻解禁按钮，
// 此时管理器必须已经不在输出状态，否则用户马上再点输出会被“正在输出视频”挡住。
func (m *RotaenoVideoManager) sendOutputFinal(info OutputInfo) {
	m.mutex.Lock()
	m.outputing = false
	m.mutex.Unlock()
	info.Done = true
	select {
	case m.OutputChan <- info:
	case <-time.After(5 * time.Second):
	}
}

// runOutput 是输出流程的主体
func (m *RotaenoVideoManager) runOutput(outputFile string) {
	defer func() {
		// 兜底：无论怎么退出都不要卡在“正在输出”状态
		m.mutex.Lock()
		m.outputing = false
		m.mutex.Unlock()
	}()

	m.mutex.Lock()
	times := append([]float64(nil), m.times...)
	duration := m.meta.Duration
	hasAudio := m.meta.HasAudio
	width := m.config.GlobalConfig.Width
	height := m.config.GlobalConfig.Height
	inputFile := m.filePath
	m.mutex.Unlock()

	if duration <= 0 {
		duration = lastFrameEnd(times)
	}
	fps, total, frameEdges := computeOutputTiming(times, duration)
	m.log.Info("start output: %dx%d fps=%.4f frames=%d variable=%v audio=%v",
		width, height, fps, total, frameEdges != nil, hasAudio)

	tempDir, err := os.MkdirTemp("", "rotaeno_output")
	if err != nil {
		m.sendOutputFinal(OutputInfo{Done: true, Message: "创建临时目录失败: " + err.Error()})
		return
	}
	defer os.RemoveAll(tempDir)

	audioPath := ""
	if hasAudio {
		audioPath, err = extractAudio(inputFile, tempDir)
		if err != nil {
			m.log.Error("extract audio failed: %s", err.Error())
			m.sendOutputFinal(OutputInfo{Done: true, Message: "提取原始音频失败: " + err.Error()})
			return
		}
	}

	encoder, err := newVideoEncoder(width, height, fps, audioPath, outputFile, frameEdges)
	if err != nil {
		m.log.Error("start encoder failed: %s", err.Error())
		m.sendOutputFinal(OutputInfo{Done: true, Message: "启动编码器失败: " + err.Error()})
		return
	}

	// 按顺序解码原视频，逐帧渲染并写入编码器（每帧只写一次）
	written := 0
	frameIndex := 0
	aborted := false
	var writeErr error
	streamErr := m.streamVideoFrames(func(index int, src *image.RGBA) bool {
		if m.outputStopped() {
			aborted = true
			return false
		}
		if index >= total {
			return false
		}
		frame := index + 1
		frameIndex = frame
		img := m.renderFrame(frame, src)
		if img == nil {
			return true
		}
		if err := encoder.WriteFrame(img); err != nil {
			writeErr = err
			return false
		}
		written++
		m.sendOutputProgress(OutputInfo{Frame: written, Total: total, Image: img})
		return true
	})

	if writeErr != nil {
		encoder.Close(false)
		m.log.Error("write frame failed: %s", writeErr.Error())
		m.sendOutputFinal(OutputInfo{Done: true, Frame: written, Total: total, Message: "写入画面失败: " + writeErr.Error()})
		return
	}
	if streamErr != nil {
		encoder.Close(false)
		m.sendOutputFinal(OutputInfo{Done: true, Frame: written, Total: total, Message: "读取视频失败: " + streamErr.Error()})
		return
	}
	if aborted || m.outputStopped() {
		encoder.Close(false)
		m.log.Info("output aborted at frame %d/%d", written, total)
		m.sendOutputFinal(OutputInfo{Done: true, Frame: written, Total: total, Aborted: true, Message: "输出已中断"})
		return
	}
	if written == 0 {
		encoder.Close(false)
		m.sendOutputFinal(OutputInfo{Done: true, Message: "没有输出任何画面"})
		return
	}
	if err := encoder.Close(true); err != nil {
		m.log.Error("close encoder failed: %s", err.Error())
		m.sendOutputFinal(OutputInfo{Done: true, Frame: written, Total: total, Message: "输出失败: " + err.Error()})
		return
	}
	m.log.Info("output finished: %s frames=%d (video frames decoded: %d)", outputFile, written, frameIndex)
	m.sendOutputFinal(OutputInfo{
		Done:   true,
		Frame:  written,
		Total:  total,
		Output: outputFile,
		Message: fmt.Sprintf("输出完成：%s（%d 帧）", filepath.Base(outputFile), written),
	})
}

// lastFrameEnd 在拿不到容器时长时，用最后一帧时间加一个平均帧间隔估算视频结尾
func lastFrameEnd(times []float64) float64 {
	n := len(times)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return times[0] + 1.0/60
	}
	return times[n-1] + (times[n-1] - times[0])/float64(n-1)
}

// computeOutputTiming 计算输出的平均帧率、总帧数，并判断是否需要按原视频逐帧改写时间。
//
// 每一帧都只编码一次（不重复写帧），因此总帧数永远等于原视频帧数：
//   - 固定帧率视频：帧间隔本来就一致，按平均帧率输出就是精确的，不需要额外处理；
//   - 可变帧率视频：返回 frameEdges（每帧开始时间 + 最后一帧结束时间），
//     编码完成后由 patchMP4VideoTimes 把这些时间严格写进容器的 stts，
//     于是每一帧的显示时间和原视频完全相同，音画不会错位。
//
// 判定方法是看相邻帧间隔的波动：固定帧率视频的时间戳在时间基里只会落在相邻的一两个刻度上
// （比如 60fps 在 1/90000 时间基里是 1500/1501），波动远小于 2 毫秒；
// 可变帧率的间隔差异会大得多。
func computeOutputTiming(times []float64, duration float64) (float64, int, []float64) {
	n := len(times)
	if n == 0 {
		return 60, 0, nil
	}
	// 容器时长应该和最后一帧的结束时间基本一致；不一致时（尾部有静音、或者只渲染了一部分帧）
	// 以帧时间为准，避免算出的帧率离谱
	end := lastFrameEnd(times)
	if duration <= times[n-1] || duration > end+1 {
		duration = end
	}
	average := float64(n) / duration
	if average < 1 {
		average = 1
	}
	if average > 240 {
		average = 240
	}

	variable := false
	if n >= 3 {
		minDelta := math.Inf(1)
		maxDelta := 0.0
		for i := 1; i < n; i++ {
			delta := times[i] - times[i-1]
			if delta < minDelta {
				minDelta = delta
			}
			if delta > maxDelta {
				maxDelta = delta
			}
		}
		tolerance := math.Max(0.002, minDelta*0.1)
		variable = maxDelta-minDelta > tolerance
	}
	if !variable {
		return average, n, nil
	}

	// 每帧的开始时间（相对第一帧）+ 最后一帧的结束时间
	edges := make([]float64, n+1)
	for i := 0; i < n; i++ {
		edges[i] = times[i] - times[0]
	}
	edges[n] = duration - times[0]
	if edges[n] <= edges[n-1] {
		edges[n] = edges[n-1] + (edges[n-1]-edges[0])/float64(n-1)
	}
	return average, n, edges
}

// extractAudio 把原视频的音轨完整提取成临时文件。
// 优先直接复制音轨（不损失质量），失败时再重编码成 AAC。
func extractAudio(input, tempDir string) (string, error) {
	output := filepath.Join(tempDir, "audio.m4a")
	cmd := exec.Command(
		ffmpegPath(),
		"-y",
		"-v", "error",
		"-i", input,
		"-map", "0:a:0",
		"-vn",
		"-c:a", "copy",
		"-f", "mp4",
		output,
	)
	hideCommandWindow(cmd)
	if err := cmd.Run(); err == nil {
		if info, err := os.Stat(output); err == nil && info.Size() > 0 {
			return output, nil
		}
	}
	os.Remove(output)
	cmd = exec.Command(
		ffmpegPath(),
		"-y",
		"-v", "error",
		"-i", input,
		"-map", "0:a:0",
		"-vn",
		"-c:a", "aac",
		"-b:a", "192k",
		"-f", "mp4",
		output,
	)
	hideCommandWindow(cmd)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w, %s", err, stderr.String())
	}
	if info, err := os.Stat(output); err != nil || info.Size() == 0 {
		return "", errors.New("音频文件为空")
	}
	return output, nil
}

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
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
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
	// 是否是“预览”输出（只输出一段，界面要按预览的方式处理）
	Preview bool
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
	mob        *mobileVideoEncoder // 手机端走 cgo 编码器，这个非空时下面的 cmd/stdin 都不用了
}

// newVideoEncoder 启动 ffmpeg 编码进程。
// frameEdges 非空表示原视频是可变帧率：编码时关掉 B 帧（保证解码顺序就是显示顺序），
// 编码完成后再用 patchMP4VideoTimes 把每帧时长精确改写成原视频的时间。
// 返回的 frameEdges 为 nil 时就是普通的固定帧率输出。
func newVideoEncoder(width, height int, fps float64, audioPath, outputPath string, frameEdges []float64) (*videoEncoder, error) {
	if mobileMedia {
		return newMobileVideoEncoder(width, height, fps, audioPath, outputPath, frameEdges)
	}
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
	if e.mob != nil {
		return e.mob.writeFrame(img)
	}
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
	if e.mob != nil {
		return e.mob.close(success)
	}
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
	go m.runOutput(outputFile, 0, 0, false)
	return nil
}

// StartPreview 从时间线的 startFrame（从 1 开始）开始，向后输出 seconds 秒的预览视频。
// 和正式输出走同一套流程（同样的画面、音量），只是范围限定在 [startFrame, endFrame)，
// 并且不会超过视频结尾。
func (m *RotaenoVideoManager) StartPreview(outputFile string, startFrame int, seconds float64) error {
	m.mutex.Lock()
	if m.outputing {
		m.mutex.Unlock()
		return errors.New("正在输出视频")
	}
	finished := m.timesDone && m.degreesDone && (m.audioDone || !m.meta.HasAudio)
	if !finished {
		m.mutex.Unlock()
		return errors.New("主视频还没有加载完")
	}
	times := m.times
	if m.tlFinal && len(m.tlTimes) > 0 {
		times = m.tlTimes
	}
	if len(times) < 2 {
		m.mutex.Unlock()
		return errors.New("没有可预览的画面")
	}
	if startFrame < 1 {
		startFrame = 1
	}
	if startFrame > len(times) {
		startFrame = len(times)
	}
	endTime := times[startFrame-1] + seconds
	to := startFrame
	for to < len(times) && times[to] < endTime {
		to++
	}
	if to <= startFrame {
		to = startFrame + 1
		if to > len(times) {
			to = len(times)
		}
	}
	m.outputing = true
	m.mutex.Unlock()
	atomic.StoreInt32(&m.outputStop, 0)
	go m.runOutput(outputFile, startFrame-1, to, true)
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

// runOutput 是输出流程的主体。
// fromIndex / toIndex 是时间线上的帧下标范围（左闭右开），toIndex<=fromIndex 表示整段输出；
// preview 为 true 时这是「预览」输出（只输出开头一段），进度和结束后的处理跟正式输出不同。
func (m *RotaenoVideoManager) runOutput(outputFile string, fromIndex, toIndex int, preview bool) {
	defer func() {
		// 后台输出协程里万一 panic，不能让它直接带走整个 App：记日志并把错误发回界面
		if recovered := recover(); recovered != nil {
			stack := debug.Stack()
			m.log.Error("output panic: %v\n%s", recovered, stack)
			fmt.Fprintf(os.Stderr, "output panic: %v\n%s\n", recovered, stack)
			m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Message: fmt.Sprintf("输出异常: %v", recovered)})
		}
		// 兜底：无论怎么退出都不要卡在“正在输出”状态
		m.mutex.Lock()
		m.outputing = false
		m.mutex.Unlock()
	}()

	m.mutex.Lock()
	// 输出按照时间线来：以主视频为准时就是主视频的帧；以背景视频为准时是背景视频的帧
	times := append([]float64(nil), m.times...)
	if m.tlFinal && len(m.tlTimes) > 0 {
		times = append([]float64(nil), m.tlTimes...)
	}
	fromBg := m.tlFromBg
	bg := m.bg
	bgOn := bg != nil && m.config.BackgroundConfig.VideoEnable && m.config.BackgroundConfig.VideoPath == bg.path
	duration := m.meta.Duration
	if fromBg && bg != nil {
		duration = bg.meta.Duration
	}
	hasMainAudio := m.meta.HasAudio
	hasBgAudio := bg != nil && bg.meta.HasAudio
	width := m.config.GlobalConfig.Width
	height := m.config.GlobalConfig.Height
	inputFile := m.filePath
	offset := m.config.BackgroundConfig.VideoOffset
	mainVolume := m.config.VideoConfig.Volume
	bgVolume := m.config.BackgroundConfig.VideoVolume
	mainFrames := append([]int(nil), m.tlMain...)
	bgFrames := append([]int(nil), m.tlBg...)
	mainTimes := append([]float64(nil), m.times...)
	steps := make([]string, 0, 2)
	if hdr := buildHDRFilter(m.config.VideoConfig, m.meta); hdr != "" {
		steps = append(steps, hdr)
	}
	rotate := m.config.VideoConfig.Rotate
	mainRotation := m.meta.Rotation
	if !mobileMedia {
		// 手机端没有把 transpose 滤镜放进 steps：旋转由 mobileNewFrameReader 解码后在 Go 里做，
		// 这里再放一遍会转两次。steps 里只留 HDR 还原。
		if filter := rotateFilter(rotate); filter != "" {
			steps = append(steps, filter)
		}
	}
	mainW, mainH := m.meta.Width, m.meta.Height
	bgW, bgH, bgPath := 0, 0, ""
	if bg != nil {
		bgPath = bg.path
		bgW, bgH = bg.meta.Width, bg.meta.Height
	}
	m.mutex.Unlock()
	if rotate == 90 || rotate == 270 {
		mainW, mainH = mainH, mainW
	}

	if toIndex <= fromIndex || toIndex > len(times) {
		fromIndex, toIndex = 0, len(times)
	}
	if duration <= 0 {
		duration = lastFrameEnd(times)
	}
	// 只输出某一段时（预览），时长按这一段的起点/终点算
	if fromIndex > 0 || toIndex < len(times) {
		if toIndex < len(times) {
			duration = times[toIndex] - times[fromIndex]
		} else {
			duration = duration - times[fromIndex]
		}
	}
	// computeOutputTiming 假定时间从 0 开始算，所以片段要减掉起点时间
	segTimes := make([]float64, toIndex-fromIndex)
	for i := range segTimes {
		segTimes[i] = times[fromIndex+i] - times[fromIndex]
	}
	fps, total, frameEdges := computeOutputTiming(segTimes, duration)
	m.log.Info("start output: %dx%d fps=%.4f frames=%d variable=%v audio=%v bg=%v fromBg=%v offset=%.3f preview=%v range=%d~%d",
		width, height, fps, total, frameEdges != nil, hasMainAudio, bgOn, fromBg, offset, preview, fromIndex, toIndex)

	tempDir, err := os.MkdirTemp("", "rotaeno_output")
	if err != nil {
		m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Message: "创建临时目录失败: " + err.Error()})
		return
	}
	defer os.RemoveAll(tempDir)

	audioPath := ""
	if hasMainAudio || (bgOn && hasBgAudio) {
		audioPath, err = m.buildOutputAudio(tempDir, mainVolume, bgVolume, offset, fromBg, duration, times[fromIndex], bgPath, bgOn && hasBgAudio)
		if err != nil {
			m.log.Error("build audio failed: %s", err.Error())
			m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Message: "处理音频失败: " + err.Error()})
			return
		}
	}

	encoder, err := newVideoEncoder(width, height, fps, audioPath, outputFile, frameEdges)
	if err != nil {
		m.log.Error("start encoder failed: %s", err.Error())
		m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Message: "启动编码器失败: " + err.Error()})
		return
	}

	// 这次输出用到的第一个主视频帧、第一个背景视频帧：解码器直接 -ss 跳到它们所在的时间，
	// 从中间开始预览时不用把前面的帧全部解码一遍。
	mainBase, bgBase := -1, -1
	for k := fromIndex; k < toIndex; k++ {
		if mainBase < 0 && k < len(mainFrames) && mainFrames[k] >= 0 {
			mainBase = mainFrames[k]
		}
		if bgBase < 0 && k < len(bgFrames) && bgFrames[k] >= 0 {
			bgBase = bgFrames[k]
		}
		if mainBase >= 0 && bgBase >= 0 {
			break
		}
	}
	// 主视频和背景视频各开一个顺序解码器：时间线里的帧号单调不减，按需向前取帧即可。
	// 从第 0 帧开始的不加 -ss（和以前完全一样）；要从中间开始才跳。
	var mainReader *frameReader
	if mainBase >= 0 {
		mainSeek := 0.0
		if mainBase > 0 {
			mainSeek = mainTimes[mainBase]
		}
		// 传进去的 rotate 是「画面最终要顺时针转多少度」：meta.Rotation 是 ffprobe 的显示矩阵角度
		// （和 ffmpeg 自己 get_rotation() 的方向相反），所以要先把自动旋转换算成 (360-meta.Rotation)%360。
		mainReader, err = newFrameReader(inputFile, mainW, mainH, strings.Join(steps, ","), mainSeek, ((360-mainRotation)%360+rotate)%360)
		if err != nil {
			encoder.Close(false)
			m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Message: "读取主视频失败: " + err.Error()})
			return
		}
		defer mainReader.close()
	}
	var bgReader *frameReader
	if bgOn && bgBase >= 0 {
		bgSeek := 0.0
		if bgBase > 0 {
			bgSeek = bg.times[bgBase]
		}
		bgReader, err = newFrameReader(bgPath, bgW, bgH, "", bgSeek, (360-bg.meta.Rotation)%360)
		if err != nil {
			encoder.Close(false)
			m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Message: "读取背景视频失败: " + err.Error()})
			return
		}
		defer bgReader.close()
	}
	m.log.Info("seek: mainBase=%d bgBase=%d", mainBase, bgBase)

	// 逐帧渲染并写入编码器（每帧只写一次）
	written := 0
	aborted := false
	var writeErr error
	for k := 0; k < total; k++ {
		if m.outputStopped() {
			aborted = true
			break
		}
		var src, bgSrc *image.RGBA
		index := fromIndex + k
		if mainReader != nil && index < len(mainFrames) && mainFrames[index] >= 0 {
			src = mainReader.frame(mainFrames[index] - mainBase)
		}
		if bgReader != nil && index < len(bgFrames) && bgFrames[index] >= 0 {
			bgSrc = bgReader.frame(bgFrames[index] - bgBase)
		}
		img := m.renderFrame(index+1, src, bgSrc)
		if img == nil {
			continue
		}
		if err := encoder.WriteFrame(img); err != nil {
			writeErr = err
			break
		}
		written++
		m.sendOutputProgress(OutputInfo{Frame: written, Total: total, Image: img, Preview: preview})
		// 手机端每 120 帧往日志 / logcat 记一次内存，方便排查输出一段时间后被系统杀掉的问题
		if mobileMedia && written%120 == 0 {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			rss := ""
			if data, err := os.ReadFile("/proc/self/status"); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if strings.HasPrefix(line, "VmRSS:") {
						rss = " " + strings.TrimSpace(line)
						break
					}
				}
			}
			msg := fmt.Sprintf("output progress: frame=%d/%d heap=%.1fMB sys=%.1fMB%s", written, total,
				float64(ms.HeapAlloc)/(1024*1024), float64(ms.Sys)/(1024*1024), rss)
			m.log.Info("%s", msg)
			fmt.Fprintln(os.Stderr, msg)
		}
	}

	if writeErr != nil {
		encoder.Close(false)
		m.log.Error("write frame failed: %s", writeErr.Error())
		m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Frame: written, Total: total, Message: "写入画面失败: " + writeErr.Error()})
		return
	}
	if aborted || m.outputStopped() {
		encoder.Close(false)
		m.log.Info("output aborted at frame %d/%d", written, total)
		m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Frame: written, Total: total, Aborted: true, Message: "输出已中断"})
		return
	}
	if written == 0 {
		encoder.Close(false)
		m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Message: "没有输出任何画面"})
		return
	}
	if err := encoder.Close(true); err != nil {
		m.log.Error("close encoder failed: %s", err.Error())
		m.sendOutputFinal(OutputInfo{Preview: preview, Done: true, Frame: written, Total: total, Message: "输出失败: " + err.Error()})
		return
	}
	m.log.Info("output finished: %s frames=%d", outputFile, written)
	m.sendOutputFinal(OutputInfo{
		Preview: preview,
		Done:    true,
		Frame:   written,
		Total:   total,
		Output:  outputFile,
		Message: fmt.Sprintf("输出完成：%s（%d 帧）", filepath.Base(outputFile), written),
	})
}

// buildOutputAudio 生成输出用的音轨（临时 m4a）。
// 只有主视频一路音轨、音量 100%、以主视频为准时直接复制原音轨（和以前完全一样）；
// 其余情况按「以谁为准」把两路音频对齐后混合：
//   - 以主视频为准：主视频音频从 0 开始，背景视频的音频晚「偏移」秒（偏移为负就是提前）；
//   - 以背景视频为准：背景视频音频从 0 开始，主视频的音频晚「-偏移」秒。
//
// 落在输出时间范围之外的部分用 atrim 裁掉，按各自音量缩放（volume）再混合（amix normalize=0 只相加不衰减）。
func (m *RotaenoVideoManager) buildOutputAudio(tempDir string, mainVolume, bgVolume, offset float64, fromBg bool, duration, fromTime float64, bgPath string, bgHasAudio bool) (string, error) {
	if mobileMedia {
		return m.mobileBuildOutputAudio(tempDir, mainVolume, bgVolume, offset, fromBg, duration, fromTime, bgPath, bgHasAudio)
	}
	output := filepath.Join(tempDir, "audio.m4a")
	if !fromBg && mainVolume == 1 && !bgHasAudio && m.meta.HasAudio && fromTime == 0 {
		return extractAudio(m.filePath, tempDir)
	}
	// 每一路音频在输出时间轴上的起点（秒），负数表示它的开头会被输出截掉
	type audioTrack struct {
		path   string
		volume float64
		start  float64
	}
	var tracks []audioTrack
	if m.meta.HasAudio {
		start := 0.0
		if fromBg {
			start = -offset
		}
		tracks = append(tracks, audioTrack{m.filePath, mainVolume, start - fromTime})
	}
	if bgHasAudio {
		start := offset
		if fromBg {
			start = 0
		}
		tracks = append(tracks, audioTrack{bgPath, bgVolume, start - fromTime})
	}
	if len(tracks) == 0 {
		return "", nil
	}
	args := []string{"-y", "-v", "error"}
	filters := make([]string, 0, len(tracks)+1)
	labels := ""
	for i, track := range tracks {
		args = append(args, "-i", track.path)
		from := math.Max(0, -track.start)
		length := duration - math.Max(0, track.start)
		if length <= 0 {
			continue
		}
		chain := fmt.Sprintf("[%d:a:0]atrim=start=%.6f:duration=%.6f,asetpts=PTS-STARTPTS,volume=%.4f", i, from, length, track.volume)
		if track.start > 0 {
			chain += fmt.Sprintf(",adelay=all=1:delays=%d", int(math.Round(track.start*1000)))
		}
		label := fmt.Sprintf("[a%d]", i)
		filters = append(filters, chain+label)
		labels += label
	}
	if labels == "" {
		return "", nil
	}
	if len(filters) == 1 {
		filters = append(filters, labels+"anull[aout]")
	} else {
		filters = append(filters, fmt.Sprintf("%samix=inputs=%d:duration=longest:normalize=0[aout]", labels, len(filters)))
	}
	args = append(args, "-filter_complex", strings.Join(filters, ";"), "-map", "[aout]", "-vn", "-c:a", "aac", "-b:a", "192k", "-f", "mp4", output)
	cmd := exec.Command(ffmpegPath(), args...)
	hideCommandWindow(cmd)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w, %s", err, stderr.String())
	}
	return output, nil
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
	return times[n-1] + (times[n-1]-times[0])/float64(n-1)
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
	if mobileMedia {
		return mobileExtractAudio(input, tempDir)
	}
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

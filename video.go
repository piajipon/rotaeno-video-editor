package main

// 本文件是视频加载以及图像处理调度的主要逻辑，包含：
// 1. 探测视频信息（分辨率、帧数、时长、是否带音轨）；
// 2. 并行解析每一帧的时间戳、角落色块表示的旋转角度，以及音频频谱；
// 3. 按帧渲染预览画面，并做请求合并（只处理最后一次拖动请求）与结果缓存；
// 4. 输出视频时的顺序解码。
//
// 关于“部分视频无法显示图像”的问题（对应需求第 1 条）：
// 旧代码用 `ffprobe -of csv=print_section=0` 取 pts_time，输出的每一行在可变帧率视频里会
// 带上逗号（例如 "5.000000,"），这个字符串被直接当成 `-ss` 的参数传给 ffmpeg，导致
// “Invalid duration for option ss” 而取不到任何图像。现在改成 `default=nokey=1` 取纯数字，
// 并且由代码自己按微秒截断格式化时间，彻底避免该问题，同时也顺带支持了可变帧率视频。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ffmpegSupportsHDR 记录随包的 ffmpeg 是否支持 HDR 转换要用的 zscale / tonemap 滤镜。
// 由 checkTools 在启动时探测一次；不支持时就退回不转换（日志里会说一声）。
var ffmpegSupportsHDR bool

// buildHDRFilter 生成把 HDR 画面还原成 SDR 的滤镜串，返回空串表示不转换。
//
// 用的是一条常见的 ffmpeg 色调映射链：
//
//	zscale(PQ/HLG → 线性，峰值按 npl) → 转 bt709 原色 → tonemap 压缩动态范围
//	→ 转回 bt709 + 8bit
//
// npl（峰值亮度）决定整体亮度：取视频内容的实际峰值时，画面和色块都是正常亮度；
// 取值偏大会整体发暗（HDR 视频里色块读不出角度就是这个原因）。
func buildHDRFilter(cfg VideoConfig, meta videoMeta) string {
	detected := meta.HDRTransfer != ""
	if !detected && !cfg.HDRToSDR {
		return ""
	}
	if !ffmpegSupportsHDR {
		return ""
	}
	// 能识别出 HDR 类型时按 mp4 里的数据针对性还原：峰值用内容峰值，不做额外压缩
	peak := cfg.HDRPeak
	algorithm := ""
	desat := 0.0
	if detected {
		if meta.HDRPeak > 0 {
			peak = meta.HDRPeak
		}
	} else if cfg.HDRAlgorithm >= 0 && cfg.HDRAlgorithm < len(hdrAlgorithmFilters) {
		algorithm = hdrAlgorithmFilters[cfg.HDRAlgorithm]
		desat = cfg.HDRDesat
	}
	if peak <= 0 {
		peak = 203
	}
	// 识别不到类型时（元数据缺失或写成 SDR），按 PQ + bt2020 强行解释——
	// 用户既然勾了这个开关，就说明他知道这是 HDR 素材
	input := ""
	if !detected {
		input = "tin=smpte2084:pin=bt2020:"
	}
	filter := fmt.Sprintf("zscale=%st=linear:npl=%g,format=gbrpf32le,zscale=p=bt709", input, peak)
	if algorithm != "" {
		filter += fmt.Sprintf(",tonemap=tonemap=%s:desat=%g", algorithm, desat)
	}
	return filter + ",zscale=t=bt709:m=bt709:r=tv,format=yuv420p"
}

// ReadingVideo 返回当前是否有视频正在解析
func (m *RotaenoVideoManager) ReadingVideo() bool {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return m.readingVideo
}

// HDRInfo 返回当前视频的 HDR 信息：
// 识别到的传输函数（空字符串表示不是 HDR）和内容峰值亮度（nits，0 表示没读到元数据）
func (m *RotaenoVideoManager) HDRInfo() (string, float64) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return m.meta.HDRTransfer, m.meta.HDRPeak
}

// 判定“这一帧画面在旋转中”的角度阈值
const degreeEpsilon = 1e-5

// 预览缓存最多保留多少帧，缓存过大会占用太多内存
const frameCacheLimit = 12

// 视频基础信息
type videoMeta struct {
	Width      int
	Height     int
	FrameCount int
	Duration   float64
	FPS        float64
	HasAudio   bool
	// 容器里明确写出的帧数（nb_frames），拿不到时为 0。
	// FrameCount 在拿不到 nb_frames 时会用「时长 × 帧率」估算，所以需要单独记一份。
	NbFrames int
	// 视频自带的旋转标记（0/90/180/270）。非 0 时 ffmpeg 解码会先按它把画面转正，
	// 而 Width/Height 已经是转正后的尺寸；用户再选「旋转原视频」就是在这基础上叠加。
	Rotation int
	// HDR 相关：从 mp4 里读到的色彩信息。
	// HDRTransfer 非空（PQ 或 HLG）表示这是一个能识别出来的 HDR 视频；
	// HDRPeak 是内容的峰值亮度（nits），用来做针对性还原。
	HDRTransfer string
	HDRPeak     float64
}

// VideoReadingInfo 是视频解析进度信息
type VideoReadingInfo struct {
	// 已经可以预览的帧数
	ReadFrame int
	// 预计总帧数
	TotalFrame int
	// 是否已经全部解析完成
	Finished bool
	// 解析失败的原因
	FailStatus string
	// 已解析到的时长
	TotalTime float64
}

// ImageInfo 是送给界面预览的图像
type ImageInfo struct {
	Image *image.RGBA
	Time  float64
	Frame int
}

// RotaenoVideoManager 管理视频的解析、渲染与输出
type RotaenoVideoManager struct {
	mutex      sync.Mutex
	imageMutex sync.Mutex
	log        *Log

	config RotaenoVideoConfig
	// 配置版本号，配置一变就会自增，用于让各种缓存失效
	configVersion int

	filePath   string
	meta       videoMeta
	background *image.RGBA
	// 原尺寸的背景图
	backgroundRaw *image.RGBA
	// 背景缓存对应的配置版本
	backgroundVersion int

	// 解析结果
	times   []float64
	degrees []float64
	// 可以预览的帧数
	readFrame int

	// 解析状态
	readingVideo  bool
	readingTime   bool
	readingDegree bool
	readingAudio  bool
	audioDone     bool
	timesDone     bool
	degreesDone   bool
	failStatus    string
	// 解析中断标记
	readStop int32

	// 自动缩放所需的首尾有效帧
	startFrame int
	endFrame   int

	// 音频频谱：每一帧 audioBandNum 个频带的能量
	spectrum       [][]float32
	audioMaxEnergy float64
	// 音频可视化每一帧每个分段的数值，按配置版本缓存
	audioValues       [][][]float32
	audioValueFrames  int
	audioValueVersion int

	// 预览帧缓存（配置一变就整体清空，渲染完成时还会再校验一次版本）
	cache      map[int]*image.RGBA
	cacheOrder []int

	// 当前预览帧（从 1 开始）
	currentFrame int

	// 输出状态
	outputing  bool
	outputStop int32

	ImageChan  chan ImageInfo
	InfoChan   chan VideoReadingInfo
	OutputChan chan OutputInfo
	drawChan   chan struct{}
	stopChan   chan struct{}

	loops int
}

// NewRotaenoVideoManager 创建一个视频管理器
func NewRotaenoVideoManager(config RotaenoVideoConfig, log *Log) *RotaenoVideoManager {
	m := &RotaenoVideoManager{
		ImageChan:     make(chan ImageInfo, 1),
		InfoChan:      make(chan VideoReadingInfo),
		OutputChan:    make(chan OutputInfo, 1),
		drawChan:      make(chan struct{}, 1),
		stopChan:      make(chan struct{}, 8),
		cache:         make(map[int]*image.RGBA),
		config:        config,
		log:           log,
		startFrame:    -1,
		endFrame:      -1,
		configVersion: 1,
	}
	go m.drawLoop()
	go m.statusLoop()
	if len(config.BackgroundConfig.FilePath) > 0 {
		m.SetBackgroundImage(config.BackgroundConfig.FilePath)
	}
	return m
}

// Stop 停止所有后台循环
func (m *RotaenoVideoManager) Stop() {
	m.StopReading()
	m.StopOutput()
	// 循环数量不确定（可能还没起来），多发几个信号，多发也不会阻塞
	for i := 0; i < 8; i++ {
		select {
		case m.stopChan <- struct{}{}:
		default:
		}
	}
}

// ---------------------------------------------------------------- 工具函数

// exeDir 返回可执行文件所在目录，用于定位随程序分发的 ffmpeg
func exeDir() string {
	path, err := os.Executable()
	if err == nil {
		return filepath.Dir(path)
	}
	wd, _ := os.Getwd()
	return wd
}

// toolPath 查找 ffmpeg/ffprobe：
// 优先使用可执行文件旁边的 ffmpeg 目录（发布版就是这个布局：Windows 是 exe 旁边的
// ffmpeg\，macOS 是 .app 包内 Contents/MacOS/ffmpeg/），
// 其次当前工作目录下的 ffmpeg、各平台的打包源目录（windows\ffmpeg、darwin\<架构>\ffmpeg），
// 最后回退到系统 PATH，尽量保证在任何机器上都能直接运行。
func toolPath(name string) string {
	candidates := []string{
		filepath.Join(exeDir(), "ffmpeg", toolName(name)),
		filepath.Join(exeDir(), "ffmpeg", name),
	}
	if wd, err := os.Getwd(); err == nil {
		// 直接在仓库根目录跑时用打包源目录里的 ffmpeg；
		// darwin 下分架构放（darwin/x86_64/ffmpeg、darwin/arm64/ffmpeg），目录名和 Mach-O 的一致
		macArch := runtime.GOARCH
		if macArch == "amd64" {
			macArch = "x86_64"
		}
		candidates = append(candidates,
			filepath.Join(wd, "ffmpeg", toolName(name)),
			filepath.Join(wd, "ffmpeg", name),
			filepath.Join(wd, "windows", "ffmpeg", toolName(name)),
			filepath.Join(wd, "windows", "ffmpeg", name),
			filepath.Join(wd, "darwin", macArch, "ffmpeg", toolName(name)),
			filepath.Join(wd, "darwin", macArch, "ffmpeg", name),
			filepath.Join(wd, "darwin", "ffmpeg", toolName(name)),
			filepath.Join(wd, "darwin", "ffmpeg", name),
		)
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	return name
}

// toolName 返回某个工具在本平台的默认文件名（Windows 带 .exe，其它平台不带）
func toolName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// ffmpegPath 返回 ffmpeg 的路径
func ffmpegPath() string {
	return toolPath("ffmpeg")
}

// ffprobePath 返回 ffprobe 的路径
func ffprobePath() string {
	return toolPath("ffprobe")
}

// checkTools 检查 ffmpeg / ffprobe 是否可用，并返回它们的版本信息（写进日志）。
// 这两个外部程序是程序能正常工作的前提，缺失时要在界面上给出明确提示，
// 而不是让用户对着一片黑色的预览框发呆。
func checkTools() ([]string, error) {
	versions := make([]string, 0, 2)
	for _, name := range []string{"ffmpeg", "ffprobe"} {
		path := toolPath(name)
		cmd := exec.Command(path, "-version")
		hideCommandWindow(cmd)
		output, err := cmd.Output()
		if err != nil {
			return versions, fmt.Errorf(
				"无法运行 %s（尝试的路径：%s）。\n\n请把完整的 ffmpeg 放到程序所在目录的 ffmpeg 文件夹里，"+
					"里面需要有 ffmpeg.exe 和 ffprobe.exe。\n注意必须是完整版，精简版缺少 crop/hstack 等滤镜会导致画面无法解析。",
				name, path)
		}
		firstLine := strings.SplitN(strings.TrimSpace(string(output)), "\n", 2)[0]
		versions = append(versions, fmt.Sprintf("%s | %s | %s", name, firstLine, path))
	}
	// 顺便确认这份 ffmpeg 带不带 HDR 还原要用的 zscale / tonemap 滤镜（只查一次）
	filters := exec.Command(toolPath("ffmpeg"), "-hide_banner", "-filters")
	hideCommandWindow(filters)
	if output, err := filters.Output(); err == nil {
		text := string(output)
		ffmpegSupportsHDR = strings.Contains(text, " zscale ") && strings.Contains(text, " tonemap ")
	}
	versions = append(versions, fmt.Sprintf("hdr filters | zscale+tonemap=%v", ffmpegSupportsHDR))
	return versions, nil
}

// stopRequested 返回解析是否已经被请求中断
func (m *RotaenoVideoManager) stopRequested() bool {
	return atomic.LoadInt32(&m.readStop) != 0
}

// setFailStatus 记录解析失败原因
func (m *RotaenoVideoManager) setFailStatus(reason string) {
	m.mutex.Lock()
	if m.failStatus == "" {
		m.failStatus = reason
	}
	m.mutex.Unlock()
}

// requestDraw 请求重绘当前帧，重复请求会被合并
func (m *RotaenoVideoManager) requestDraw() {
	select {
	case m.drawChan <- struct{}{}:
	default:
	}
}

// ---------------------------------------------------------------- 视频探测

// probeVideo 用 ffprobe 读取视频基础信息
func probeVideo(path string) (videoMeta, error) {
	var meta videoMeta
	cmd := exec.Command(
		ffprobePath(),
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		path,
	)
	hideCommandWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return meta, fmt.Errorf("ffprobe 执行失败: %w", err)
	}
	var probe struct {
		Streams []struct {
			CodecType    string `json:"codec_type"`
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			NbFrames     string `json:"nb_frames"`
			AvgFrameRate string `json:"avg_frame_rate"`
			RFrameRate   string `json:"r_frame_rate"`
			Duration     string `json:"duration"`
			// HDR 判断要靠传输函数（PQ/HLG），峰值亮度看内容亮度元数据；
			// 旋转标记在 side_data 的 Display Matrix 里，老文件写在 tags 的 rotate 上
			ColorTransfer string `json:"color_transfer"`
			Tags          struct {
				Rotate string `json:"rotate"`
			} `json:"tags"`
			SideDataList []struct {
				SideDataType string `json:"side_data_type"`
				Rotation     int    `json:"rotation"`
				MaxContent   int    `json:"max_content"`
				MaxLuminance string `json:"max_luminance"`
			} `json:"side_data_list"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &probe); err != nil {
		return meta, fmt.Errorf("解析 ffprobe 输出失败: %w", err)
	}
	meta.FPS = 0
	for _, stream := range probe.Streams {
		switch stream.CodecType {
		case "video":
			if meta.Width == 0 {
				meta.Width = stream.Width
				meta.Height = stream.Height
				// 手机录的视频常常是「竖着存 + 一个 90° 旋转标记」：播放器读到标记会自动转正，
				// 我们解码时也不再加 -noautorotate，所以 ffmpeg 同样会先转正。
				// 转 90°/270° 之后画面的宽高是互换的，这里把 Width/Height 也换成转正后的尺寸，
				// 后面算每帧字节数、渲染、适配画面才对得上。
				rotation := 0
				for _, side := range stream.SideDataList {
					if side.SideDataType == "Display Matrix" {
						rotation = side.Rotation
						break
					}
				}
				if rotation == 0 && stream.Tags.Rotate != "" {
					// 老文件用 tags 里的 rotate（字符串），没有 side_data
					if value, err := strconv.Atoi(stream.Tags.Rotate); err == nil {
						rotation = value
					}
				}
				meta.Rotation = ((rotation % 360) + 360) % 360
				if meta.Rotation%180 == 90 {
					meta.Width, meta.Height = meta.Height, meta.Width
				}
				meta.FPS = parseRational(stream.AvgFrameRate)
				if meta.FPS <= 0 {
					meta.FPS = parseRational(stream.RFrameRate)
				}
				if count, err := strconv.Atoi(stream.NbFrames); err == nil && count > 0 {
					meta.FrameCount = count
					// 记下容器里明确给出的帧数：读取时间戳时用它校验 packet 数量和帧数是否一致
					meta.NbFrames = count
				}
				// HDR：PQ(smpte2084) / HLG(arib-std-b67) 都是 HDR 传输函数
				if stream.ColorTransfer == "smpte2084" || stream.ColorTransfer == "arib-std-b67" {
					meta.HDRTransfer = stream.ColorTransfer
				}
				// 峰值亮度优先用「内容亮度」MaxCLL（视频实际用到的最亮值），
				// 没有这个元数据时再退回「母版最大亮度」（那是显示器能力，不是内容亮度，
				// 拿它当 npl 会让整个画面明显偏暗）
				for _, side := range stream.SideDataList {
					if side.MaxContent > 0 {
						meta.HDRPeak = float64(side.MaxContent)
						break
					}
				}
				if meta.HDRPeak <= 0 {
					for _, side := range stream.SideDataList {
						if value := parseRational(side.MaxLuminance); value > 0 {
							meta.HDRPeak = value
							break
						}
					}
				}
				if duration, err := strconv.ParseFloat(stream.Duration, 64); err == nil {
					meta.Duration = duration
				}
			}
		case "audio":
			meta.HasAudio = true
		}
	}
	if meta.Duration <= 0 {
		if duration, err := strconv.ParseFloat(probe.Format.Duration, 64); err == nil {
			meta.Duration = duration
		}
	}
	if meta.Width == 0 || meta.Height == 0 {
		return meta, errors.New("视频没有可用的画面")
	}
	if meta.FPS <= 0 {
		meta.FPS = 60
	}
	if meta.FrameCount <= 0 && meta.Duration > 0 {
		meta.FrameCount = int(math.Round(meta.Duration * meta.FPS))
	}
	if meta.FrameCount <= 0 {
		return meta, errors.New("无法确定视频帧数")
	}
	return meta, nil
}

// parseRational 解析 ffprobe 里 "60/1"、"10000000/10000" 这类分数形式的数值
func parseRational(text string) float64 {
	parts := strings.Split(text, "/")
	if len(parts) != 2 {
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return 0
		}
		return value
	}
	num, err1 := strconv.ParseFloat(parts[0], 64)
	den, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || den == 0 {
		return 0
	}
	return num / den
}

// ---------------------------------------------------------------- 视频解析

// InitVideo 开始解析一个视频，解析在后台进行
func (m *RotaenoVideoManager) InitVideo(filePath string) error {
	m.mutex.Lock()
	if m.readingVideo {
		m.mutex.Unlock()
		return errors.New("已有视频在解析")
	}
	// 探测是同步的，大文件要几百毫秒，这期间状态循环还在按 150ms 跑。
	// 所以必须先把上一轮的进度和“解析完成”标记一起清掉：否则循环会看到上一轮残留的
	// timesDone/degreesDone/audioDone 全是 true，误判成“这一轮已经解析完”，
	// 把 readingVideo 置回 false —— 界面上“旋转原视频”和 HDR 设置就不会被禁用，
	// 而且之后没有任何地方会把它置回 true。
	m.readingVideo = true
	m.readFrame = 0
	m.currentFrame = 0
	m.startFrame = -1
	m.endFrame = -1
	m.failStatus = ""
	m.timesDone = false
	m.degreesDone = false
	m.audioDone = false
	m.mutex.Unlock()

	meta, err := probeVideo(filePath)
	if err != nil {
		m.mutex.Lock()
		m.readingVideo = false
		m.mutex.Unlock()
		m.log.Error("probe video %s failed: %s", filePath, err.Error())
		return errors.New("解析视频失败")
	}
	m.log.Info("video meta: %dx%d frames=%d fps=%.3f duration=%.3f audio=%v rotation=%d（已按显示方向）",
		meta.Width, meta.Height, meta.FrameCount, meta.FPS, meta.Duration, meta.HasAudio, meta.Rotation)

	m.mutex.Lock()
	m.filePath = filePath
	m.meta = meta
	m.times = make([]float64, 0, meta.FrameCount)
	m.degrees = make([]float64, 0, meta.FrameCount)
	m.spectrum = make([][]float32, 0, meta.FrameCount)
	m.audioValues = nil
	m.audioValueFrames = 0
	m.audioMaxEnergy = 0
	// 没有音轨时直接当成音频已解析完，避免进度一直卡在 0
	m.audioDone = !meta.HasAudio
	m.readingTime = true
	m.readingDegree = true
	m.readingAudio = meta.HasAudio
	m.cache = make(map[int]*image.RGBA)
	m.cacheOrder = m.cacheOrder[:0]
	m.configVersion++
	m.mutex.Unlock()
	atomic.StoreInt32(&m.readStop, 0)

	// 三路并行：角度（要解码整段画面）、时间戳（只读容器索引，很快）、音频（解码音轨 + 频谱）
	go m.readDegrees()
	go m.readTimestamps()
	if m.meta.HasAudio {
		go m.readAudio()
	}
	return nil
}

// StopReading 请求中断当前视频的解析
func (m *RotaenoVideoManager) StopReading() {
	m.mutex.Lock()
	if !m.readingVideo {
		m.mutex.Unlock()
		return
	}
	m.mutex.Unlock()
	atomic.StoreInt32(&m.readStop, 1)
	m.log.Debug("request stop reading")
}

// addDegreeLocked 追加一帧角度并更新首尾有效帧，调用前必须持有锁
func (m *RotaenoVideoManager) addDegreeLocked(degree float64) {
	index := len(m.degrees)
	m.degrees = append(m.degrees, degree)
	if degree > degreeEpsilon {
		if m.startFrame < 0 {
			m.startFrame = index
		}
		m.endFrame = index
	}
}

// readDegrees 解析每一帧四个角落的色块，得到该帧的旋转角度
func (m *RotaenoVideoManager) readDegrees() {
	m.log.Debug("enter readDegrees")
	defer m.log.Debug("exit readDegrees")
	defer func() {
		m.mutex.Lock()
		m.readingDegree = false
		m.degreesDone = true
		m.updateReadFrameLocked()
		m.mutex.Unlock()
	}()

	const cornerSize = 10
	// 只把四个角的 10x10 区域裁出来拼成一张 20x20 的小图，大幅减少传输的数据量。
	// 视频自带旋转标记时 ffmpeg 会先把画面转正（滤镜图拿到的 iw/ih 就是转正后的尺寸），
	// 用户又选了「旋转原视频」的话再叠加一层，所以读到的色块永远是「最终画面」的四个角。
	// HDR 还原必须排在裁角前面：色块读的就是还原之后的亮度。
	// 注意：这里必须把滤镜的输出显式 -map 出来，否则 ffmpeg 会直接输出原始画面。
	m.mutex.Lock()
	steps := make([]string, 0, 2)
	if hdr := buildHDRFilter(m.config.VideoConfig, m.meta); hdr != "" {
		steps = append(steps, hdr)
	}
	if rotate := rotateFilter(m.config.VideoConfig.Rotate); rotate != "" {
		steps = append(steps, rotate)
	}
	m.mutex.Unlock()
	source := "[0:v]"
	if len(steps) > 0 {
		source = "[0:v]" + strings.Join(steps, ",") + ","
	}
	filter := fmt.Sprintf(
		"%ssplit=4[c0][c1][c2][c3];"+
			"[c0]crop=%d:%d:0:0[tl];[c1]crop=%d:%d:iw-%d:0[tr];"+
			"[c2]crop=%d:%d:0:ih-%d[bl];[c3]crop=%d:%d:iw-%d:ih-%d[br];"+
			"[tl][tr]hstack=inputs=2[top];[bl][br]hstack=inputs=2[bottom];[top][bottom]vstack=inputs=2[corner]",
		source,
		cornerSize, cornerSize,
		cornerSize, cornerSize, cornerSize,
		cornerSize, cornerSize, cornerSize,
		cornerSize, cornerSize, cornerSize, cornerSize,
	)
	cmd := exec.Command(
		ffmpegPath(),
		"-v", "error",
		"-i", m.filePath,
		"-an",
		"-fps_mode", "passthrough",
		"-filter_complex", filter,
		"-map", "[corner]",
		"-f", "rawvideo",
		"-pix_fmt", "rgb24",
		"pipe:1",
	)
	hideCommandWindow(cmd)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.log.Error("get degree stdout pipe failed: %s", err.Error())
		m.setFailStatus("读取视频图像失败")
		return
	}
	if err := cmd.Start(); err != nil {
		m.log.Error("start ffmpeg for degree failed: %s", err.Error())
		m.setFailStatus("读取视频图像失败")
		return
	}

	const outputSize = cornerSize * 2
	buffer := make([]byte, outputSize*outputSize*3)
	for {
		if m.stopRequested() {
			cmd.Process.Kill()
			return
		}
		if _, err := io.ReadFull(stdout, buffer); err != nil {
			if err != io.EOF && err != io.ErrUnexpectedEOF {
				m.log.Error("read corner buffer failed: %s", err.Error())
			}
			break
		}
		degree := getDegreeFromBuffer(buffer, outputSize, outputSize, 3)
		m.mutex.Lock()
		m.addDegreeLocked(degree)
		m.updateReadFrameLocked()
		count := len(m.degrees)
		limit := m.meta.FrameCount + 100
		m.mutex.Unlock()
		// 防御：输出的帧数明显多于预期时说明滤镜/解码出了问题，直接停下
		if count > limit {
			m.log.Error("read too many corner frames (%d > %d), abort", count, limit)
			cmd.Process.Kill()
			break
		}
	}
	if err := cmd.Wait(); err != nil {
		m.log.Warn("ffmpeg for degree end with error: %s, stderr: %s", err.Error(), stderr.String())
	}
	m.mutex.Lock()
	count := len(m.degrees)
	m.mutex.Unlock()
	m.log.Info("read %d frame degrees", count)
}

// readTimestamps 读取每一帧的时间戳。
// 优先用 packet 的 pts（不需要解码，比逐帧解析快两个数量级），
// 数量对不上时再退回逐帧解析。
func (m *RotaenoVideoManager) readTimestamps() {
	m.log.Debug("enter readTimestamps")
	defer m.log.Debug("exit readTimestamps")
	defer func() {
		m.mutex.Lock()
		m.readingTime = false
		m.timesDone = true
		m.fillMissingTimesLocked()
		m.updateReadFrameLocked()
		count := len(m.times)
		m.mutex.Unlock()
		m.log.Info("read %d frame timestamps", count)
	}()

	if m.readPacketTimestamps() {
		return
	}
	m.readFrameTimestamps()
}

// readPacketTimestamps 用 packet 的 pts 一次性拿到所有帧的时间。
// mp4/h264 这类容器里一个 packet 正好对应一帧，packet 的 pts 就是该帧的显示时间，
// 但 packet 是按解码顺序排列的（有 B 帧时不单调），所以拿到后要排序。
//
// 注意：带 edit list 的文件（剪辑/录屏软件常见）里会有一部分 packet 被标成“不显示”
// （flags 里的 D）——比如开头的几十帧预卷、或者末尾多出来的一帧。ffmpeg 解码时
// 根本不会输出它们，时间列表里必须一起跳过，否则后面的每一帧时间都会整体错位
// （表现为画面比声音慢半拍到半秒多，而且越往后面越明显）。
// 数量对不上时返回 false，交给逐帧解析兜底。
func (m *RotaenoVideoManager) readPacketTimestamps() bool {
	if m.meta.NbFrames <= 0 {
		return false
	}
	start := time.Now()
	cmd := exec.Command(
		ffprobePath(),
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "packet=pts_time,flags",
		"-of", "csv=p=0",
		m.filePath,
	)
	hideCommandWindow(cmd)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.log.Error("get packet stdout pipe failed: %s", err.Error())
		return false
	}
	if err := cmd.Start(); err != nil {
		m.log.Error("start ffprobe for packets failed: %s", err.Error())
		return false
	}
	times := make([]float64, 0, m.meta.NbFrames)
	discarded := 0
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		fields := strings.Split(strings.TrimSpace(scanner.Text()), ",")
		if len(fields) < 2 {
			continue
		}
		if strings.Contains(fields[1], "D") {
			// 被 edit list 标记为不显示的帧，解码时不会出来
			discarded++
			continue
		}
		value, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		times = append(times, value)
	}
	cmd.Wait()
	if m.stopRequested() {
		return true
	}
	if len(times)+discarded != m.meta.NbFrames {
		m.log.Warn("packet count %d + discarded %d != nb_frames %d, fallback to frame scan",
			len(times), discarded, m.meta.NbFrames)
		return false
	}
	sort.Float64s(times)
	if len(times) == 0 {
		m.log.Warn("no displayed packet, fallback to frame scan")
		return false
	}
	m.mutex.Lock()
	m.times = append(m.times, times...)
	// 容器里的 nb_frames 把那些“不显示”的预卷帧也算进去了，真正的帧数是过滤后的数量。
	// 这里不改正的话，后面补齐时间戳、进度、输出帧数都会按错的数量来，时间表会再次错位。
	m.meta.FrameCount = len(times)
	m.updateReadFrameLocked()
	m.mutex.Unlock()
	m.log.Info("read %d frame timestamps from packets in %v (discarded %d)",
		len(times), time.Since(start), discarded)
	return true
}

// readFrameTimestamps 逐帧读取 pts_time（最准确但很慢，需要逐帧解码），
// 边读边追加，这样界面上的进度可以跟着往前走。
func (m *RotaenoVideoManager) readFrameTimestamps() {
	start := time.Now()
	cmd := exec.Command(
		ffprobePath(),
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "frame=pts_time",
		"-of", "default=noprint_wrappers=1:nokey=1",
		m.filePath,
	)
	hideCommandWindow(cmd)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.log.Error("get time stdout pipe failed: %s", err.Error())
		m.setFailStatus("读取时间戳失败")
		return
	}
	if err := cmd.Start(); err != nil {
		m.log.Error("start ffprobe for time failed: %s", err.Error())
		m.setFailStatus("读取时间戳失败")
		return
	}
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		if m.stopRequested() {
			cmd.Process.Kill()
			return
		}
		text := strings.TrimSpace(scanner.Text())
		if text == "" || text == "N/A" {
			continue
		}
		value, err := strconv.ParseFloat(text, 64)
		if err != nil {
			m.log.Warn("parse frame time [%s] failed: %s", text, err.Error())
			continue
		}
		m.mutex.Lock()
		m.times = append(m.times, value)
		m.updateReadFrameLocked()
		m.mutex.Unlock()
	}
	if err := cmd.Wait(); err != nil {
		m.log.Warn("ffprobe for time end with error: %s, stderr: %s", err.Error(), stderr.String())
	}
	// 逐帧扫出来的数量才是真正能解码出来的帧数（容器写的 nb_frames 可能偏大）
	m.mutex.Lock()
	if len(m.times) > 0 {
		m.meta.FrameCount = len(m.times)
	}
	m.mutex.Unlock()
	m.log.Info("frame scan finished in %v", time.Since(start))
}

// fillMissingTimesLocked 时间戳数量不足时用平均帧率补齐，保证下标能和角度对齐
func (m *RotaenoVideoManager) fillMissingTimesLocked() {
	if len(m.times) == 0 {
		return
	}
	delta := 0.0
	if token := 1 / m.meta.FPS; token > 0 {
		delta = token
	}
	if len(m.times) > 1 {
		delta = (m.times[len(m.times)-1] - m.times[0]) / float64(len(m.times)-1)
	}
	if delta <= 0 {
		delta = 1.0 / 60
	}
	last := m.times[len(m.times)-1]
	for len(m.times) < m.meta.FrameCount {
		last += delta
		m.times = append(m.times, last)
	}
}

// updateReadFrameLocked 重新计算可以预览的帧数
func (m *RotaenoVideoManager) updateReadFrameLocked() {
	count := len(m.times)
	if len(m.degrees) < count {
		count = len(m.degrees)
	}
	// 开启了音频可视化时，音轨还没算到这一帧就不能预览，保证预览和最终输出一致
	if m.config.AudioConfig.Enable && m.meta.HasAudio && !m.audioDone {
		if len(m.spectrum) < count {
			count = len(m.spectrum)
		}
	}
	if count < 0 {
		count = 0
	}
	m.readFrame = count
	if m.currentFrame > m.readFrame {
		m.currentFrame = m.readFrame
	}
}

// statusLoop 周期性把解析进度推送给界面。
// 只有进度或状态发生变化时才推送，避免解析完成后还在不停刷消息。
func (m *RotaenoVideoManager) statusLoop() {
	m.mutex.Lock()
	m.loops++
	m.mutex.Unlock()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	lastReadFrame := -1
	lastFinished := false
	lastFail := ""
	for {
		select {
		case <-m.stopChan:
			return
		case <-ticker.C:
			m.mutex.Lock()
			// 每轮都重新计算可预览帧数，这样任一路解析有进展时界面都能及时放开帧
			m.updateReadFrameLocked()
			readFrame := m.readFrame
			totalFrame := m.meta.FrameCount
			totalTime := m.meta.Duration
			if totalTime <= 0 && readFrame > 0 && readFrame <= len(m.times) {
				totalTime = m.times[readFrame-1]
			}
			finished := m.timesDone && m.degreesDone && (m.audioDone || !m.meta.HasAudio)
			fail := m.failStatus
			timeCount := len(m.times)
			if finished {
				// 解析全部结束，允许用户再选择新的视频
				m.readingVideo = false
			}
			m.mutex.Unlock()

			// 还没有开始解析（没选过视频）时不要推送“0 / 0”，界面上要保持“尚未加载视频”
			if readFrame == 0 && !finished && fail == "" && timeCount == 0 {
				lastReadFrame = readFrame
				lastFinished = finished
				lastFail = fail
				continue
			}
			if readFrame == lastReadFrame && finished == lastFinished && fail == lastFail {
				continue
			}
			lastReadFrame = readFrame
			lastFinished = finished
			lastFail = fail
			info := VideoReadingInfo{
				ReadFrame:  readFrame,
				TotalFrame: totalFrame,
				Finished:   finished,
				FailStatus: fail,
				TotalTime:  totalTime,
			}
			select {
			case m.InfoChan <- info:
			case <-m.stopChan:
				return
			}
		}
	}
}

// ---------------------------------------------------------------- 取帧

// GetImageByFrame 随机读取指定帧（帧号从 1 开始）的原视频画面。
// 预览时用户可能拖到任意位置，所以这里只能单独起一个 ffmpeg 进程做定点解码。
func (m *RotaenoVideoManager) GetImageByFrame(frame int) (*image.RGBA, error) {
	m.mutex.Lock()
	if frame < 1 || frame > len(m.times) {
		m.mutex.Unlock()
		return nil, fmt.Errorf("帧号 %d 超出范围", frame)
	}
	// 时间向下截断到微秒再格式化，避免四舍五入后略微超过该帧本身的时间戳而取到下一帧
	micro := int64(m.times[frame-1] * 1e6)
	if micro < 0 {
		micro = 0
	}
	timeText := fmt.Sprintf("%d.%06d", micro/1000000, micro%1000000)
	path := m.filePath
	steps := make([]string, 0, 2)
	if hdr := buildHDRFilter(m.config.VideoConfig, m.meta); hdr != "" {
		steps = append(steps, hdr)
	}
	if rotate := rotateFilter(m.config.VideoConfig.Rotate); rotate != "" {
		steps = append(steps, rotate)
	}
	m.mutex.Unlock()

	args := []string{
		"-v", "error",
		// 放在 -i 之前是输入定位，ffmpeg 会自动解码到精确位置
		"-ss", timeText,
		"-i", path,
		"-map", "0:v:0",
		"-an",
		"-frames:v", "1",
	}
	if len(steps) > 0 {
		args = append(args, "-vf", strings.Join(steps, ","))
	}
	args = append(args, "-c:v", "png", "-f", "image2pipe", "pipe:1")
	cmd := exec.Command(ffmpegPath(), args...)
	hideCommandWindow(cmd)
	var stdout bytes.Buffer
	stderr := &bytes.Buffer{}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		m.log.Error("decode frame %d at %s failed: %s, stderr: %s", frame, timeText, err.Error(), stderr.String())
		return nil, err
	}
	img, err := png.Decode(&stdout)
	if err != nil {
		m.log.Error("decode png of frame %d failed: %s", frame, err.Error())
		return nil, err
	}
	return convertToRGBA(img), nil
}

// streamVideoFrames 顺序解码整个视频，每解出一帧调用一次 callback。
// callback 返回 false 表示提前结束。
func (m *RotaenoVideoManager) streamVideoFrames(callback func(index int, img *image.RGBA) bool) error {
	m.mutex.Lock()
	path := m.filePath
	width := m.meta.Width
	height := m.meta.Height
	steps := make([]string, 0, 2)
	if hdr := buildHDRFilter(m.config.VideoConfig, m.meta); hdr != "" {
		steps = append(steps, hdr)
	}
	rotate := m.config.VideoConfig.Rotate
	if filter := rotateFilter(rotate); filter != "" {
		steps = append(steps, filter)
	}
	m.mutex.Unlock()
	filter := strings.Join(steps, ",")
	// 旋转 90° / 270° 时画面的宽高会互换，每帧的字节数也要跟着换
	if rotate == 90 || rotate == 270 {
		width, height = height, width
	}
	if width <= 0 || height <= 0 {
		return errors.New("视频尺寸未知")
	}

	args := []string{
		"-v", "error",
		"-i", path,
		"-map", "0:v:0",
		"-an",
		"-fps_mode", "passthrough",
	}
	if filter != "" {
		args = append(args, "-vf", filter)
	}
	args = append(args, "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1")
	cmd := exec.Command(ffmpegPath(), args...)
	hideCommandWindow(cmd)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	frameSize := width * height * 4
	buffer := make([]byte, frameSize)
	index := 0
	stop := false
	for {
		if _, err := io.ReadFull(stdout, buffer); err != nil {
			if err != io.EOF && err != io.ErrUnexpectedEOF {
				m.log.Error("read video frame %d failed: %s", index, err.Error())
			}
			break
		}
		// 复用同一块缓冲区：callback 内部会把画面合成到新的画布上，不会保留 src
		img := &image.RGBA{
			Pix:    buffer,
			Stride: width * 4,
			Rect:   image.Rect(0, 0, width, height),
		}
		if !callback(index, img) {
			stop = true
			break
		}
		index++
	}
	if stop {
		cmd.Process.Kill()
	}
	if err := cmd.Wait(); err != nil && !stop {
		m.log.Warn("ffmpeg for streaming end with error: %s, stderr: %s", err.Error(), stderr.String())
	}
	return nil
}

// ---------------------------------------------------------------- 配置更新

// applyConfig 更新配置、使所有缓存失效并请求重绘
func (m *RotaenoVideoManager) applyConfig(update func(cfg *RotaenoVideoConfig)) {
	m.mutex.Lock()
	update(&m.config)
	m.configVersion++
	m.cache = make(map[int]*image.RGBA)
	m.cacheOrder = m.cacheOrder[:0]
	m.updateReadFrameLocked()
	m.mutex.Unlock()
	m.imageMutex.Lock()
	m.background = nil
	m.imageMutex.Unlock()
	m.requestDraw()
}

// SetConfig 整体更新视频配置。
// 任何配置改动都会让配置版本号自增，从而让预览缓存、音频数值缓存、背景缓存全部失效。
func (m *RotaenoVideoManager) SetConfig(config RotaenoVideoConfig) {
	m.applyConfig(func(cfg *RotaenoVideoConfig) {
		*cfg = config
	})
}

// SetBackgroundImage 读取并保存背景图片
func (m *RotaenoVideoManager) SetBackgroundImage(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		m.log.Error("read background image from %s failed: %s", path, err.Error())
		return
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		m.log.Error("decode background image %s failed: %s", path, err.Error())
		return
	}
	m.imageMutex.Lock()
	m.backgroundRaw = convertToRGBA(img)
	m.background = nil
	m.imageMutex.Unlock()
	m.log.Info("background image %s loaded, size %v", path, img.Bounds())
	m.requestDraw()
}

// GetFrame 请求预览指定帧（帧号从 1 开始，0 表示“还没有加载视频”）。
// 多次请求只会保留最后一次：drawChan 容量为 1，非阻塞发送天然实现了请求合并。
func (m *RotaenoVideoManager) GetFrame(frame int) {
	m.mutex.Lock()
	m.currentFrame = frame
	m.mutex.Unlock()
	m.requestDraw()
}

// ---------------------------------------------------------------- 绘制调度

// cachedFrame 读取预览缓存
func (m *RotaenoVideoManager) cachedFrame(frame int) *image.RGBA {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return m.cache[frame]
}

// storeFrame 写入预览缓存，超出上限时丢弃最早的一帧。
// version 是渲染这张图时的配置版本，只有和当前版本一致才允许进缓存：
// 否则会出现在“快速改两次参数”时，先开始渲染、后完成的那张过时图像被留在缓存里，
// 之后的请求一直命中它，新参数对应的画面永远不显示（表现为输入 100 却只显示 10 的效果）。
func (m *RotaenoVideoManager) storeFrame(frame int, img *image.RGBA, version int) {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	if version != m.configVersion {
		return
	}
	if _, ok := m.cache[frame]; ok {
		return
	}
	for len(m.cacheOrder) >= frameCacheLimit && len(m.cacheOrder) > 0 {
		delete(m.cache, m.cacheOrder[0])
		m.cacheOrder = m.cacheOrder[1:]
	}
	m.cache[frame] = img
	m.cacheOrder = append(m.cacheOrder, frame)
}

// drawLoop 处理预览重绘请求
func (m *RotaenoVideoManager) drawLoop() {
	m.mutex.Lock()
	m.loops++
	m.mutex.Unlock()
	for {
		select {
		case <-m.stopChan:
			return
		case <-m.drawChan:
			m.mutex.Lock()
			frame := m.currentFrame
			readFrame := m.readFrame
			version := m.configVersion
			timeValue := 0.0
			if frame >= 1 && frame <= len(m.times) {
				timeValue = m.times[frame-1]
			}
			m.mutex.Unlock()
			if readFrame == 0 {
				// 还没有解析出任何帧：画一帧只有背景和圆环的空画面，
				// 这样程序刚打开、或者刚选完视频等待解析时预览框不会是灰块
				frame = 0
			} else if frame > readFrame {
				frame = readFrame
			}
			if frame < 0 {
				continue
			}
			img := m.cachedFrame(frame)
			if img == nil {
				img = m.renderFrame(frame, nil)
				if img == nil {
					continue
				}
				m.storeFrame(frame, img, version)
				// 渲染期间配置又变了：这张图已经过时，不显示也不缓存，重新排一次重绘
				// （改配置时本来就会请求重绘，这里只是兜底，不会无脑自旋）
				m.mutex.Lock()
				stale := version != m.configVersion
				m.mutex.Unlock()
				if stale {
					m.requestDraw()
					continue
				}
			}
			// 阻塞等待界面取走图像，但窗口关闭后要能及时退出
			select {
			case m.ImageChan <- ImageInfo{Image: img, Time: timeValue, Frame: frame}:
			case <-m.stopChan:
				return
			}
		}
	}
}

package main

// 本文件是“背景视频”的支持：背景视频只是垫在画面最底下的普通视频，
// 不需要旋转矫正、不需要角度，也不分析它的音频（音频可视化仍然看主视频），
// 所以只需要两件事：
//  1. 每一帧的显示时间（按时间找“最近的一帧”）；
//  2. 按帧号取画面：预览时单帧定点解码，输出时顺序解码。
//
// 背景视频的加载必须在用户选完之后才做（启动时不会自动加载上一次的背景视频）。

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"io"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// backgroundVideo 是已经加载好的背景视频：只有时间信息和取帧能力
type backgroundVideo struct {
	path  string
	meta  videoMeta
	times []float64
}

// probePacketTimes 读容器里所有“会显示”的 packet 的 pts（跳过被 edit list 标成不显示的那些）。
// 返回时间（已排序）、被跳过的包数，以及数量是否对得上；对不上时 ok=false，由调用方决定怎么兜底。
func probePacketTimes(path string, nbFrames int) (times []float64, discarded int, ok bool) {
	if mobileMedia {
		return mobileProbePacketTimes(path, nbFrames)
	}
	cmd := exec.Command(
		ffprobePath(),
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "packet=pts_time,flags",
		"-of", "csv=p=0",
		path,
	)
	hideCommandWindow(cmd)
	output, err := cmd.Output()
	if err != nil {
		return nil, 0, false
	}
	times = make([]float64, 0, nbFrames)
	for _, line := range strings.Split(string(output), "\n") {
		fields := strings.Split(strings.TrimSpace(line), ",")
		if len(fields) < 2 {
			continue
		}
		if strings.Contains(fields[1], "D") {
			discarded++
			continue
		}
		if value, err := strconv.ParseFloat(fields[0], 64); err == nil {
			times = append(times, value)
		}
	}
	if len(times) == 0 {
		return nil, discarded, false
	}
	if nbFrames > 0 && len(times)+discarded != nbFrames {
		return nil, discarded, false
	}
	sort.Float64s(times)
	return times, discarded, true
}

// readOnlyTimes 读取一个视频每一帧的显示时间：先走 packet（快），对不上再逐帧扫（慢但准）。
func readOnlyTimes(path string, nbFrames int) []float64 {
	if mobileMedia {
		return mobileReadOnlyTimes(path, nbFrames)
	}
	if times, _, ok := probePacketTimes(path, nbFrames); ok {
		return times
	}
	cmd := exec.Command(
		ffprobePath(),
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "frame=pts_time",
		"-of", "default=noprint_wrappers=1:nokey=1",
		path,
	)
	hideCommandWindow(cmd)
	output, err := cmd.Output()
	if err != nil {
		return nil
	}
	times := make([]float64, 0, nbFrames)
	for _, line := range strings.Split(string(output), "\n") {
		text := strings.TrimSpace(line)
		if text == "" || text == "N/A" {
			continue
		}
		if value, err := strconv.ParseFloat(text, 64); err == nil {
			times = append(times, value)
		}
	}
	sort.Float64s(times)
	return times
}

// loadBackgroundVideo 加载背景视频：探测信息 + 读每一帧的时间
func loadBackgroundVideo(path string, log *Log) (*backgroundVideo, error) {
	meta, err := probeVideo(path)
	if err != nil {
		return nil, err
	}
	times := readOnlyTimes(path, meta.NbFrames)
	if len(times) == 0 {
		return nil, fmt.Errorf("读不到视频的帧时间")
	}
	log.Info("background video loaded: %dx%d frames=%d duration=%.3f times=%.3f~%.3f",
		meta.Width, meta.Height, meta.FrameCount, meta.Duration, times[0], times[len(times)-1])
	return &backgroundVideo{path: path, meta: meta, times: times}, nil
}

// indexAt 返回背景视频时间轴里最接近 t 的那一帧；t 超出视频范围返回 -1（这一帧就不显示背景视频）
func (b *backgroundVideo) indexAt(t float64) int {
	return nearestFrameIndex(b.times, t, b.meta.Duration)
}

// decodeRawFrameAt 定点解码一个视频在 time（秒）处的原始画面（不做旋转、HDR 还原），对齐向导用
func decodeRawFrameAt(path string, time float64) (*image.RGBA, error) {
	if mobileMedia {
		return mobileDecodeRawFrameAt(path, time)
	}
	micro := int64(time * 1e6)
	if micro < 0 {
		micro = 0
	}
	timeText := fmt.Sprintf("%d.%06d", micro/1000000, micro%1000000)
	cmd := exec.Command(
		ffmpegPath(),
		"-v", "error",
		"-ss", timeText,
		"-i", path,
		"-map", "0:v:0",
		"-an",
		"-frames:v", "1",
		"-c:v", "png",
		"-f", "image2pipe",
		"pipe:1",
	)
	hideCommandWindow(cmd)
	var stdout bytes.Buffer
	stderr := &bytes.Buffer{}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("解码 %s 第 %s 秒的画面失败: %s", filepath.Base(path), timeText, stderr.String())
	}
	img, err := png.Decode(&stdout)
	if err != nil {
		return nil, err
	}
	return convertToRGBA(img), nil
}

// frameImage 定点解码背景视频的第 index 帧（预览用，会单起一个 ffmpeg 进程）
func (b *backgroundVideo) frameImage(index int) (*image.RGBA, error) {
	if index < 0 || index >= len(b.times) {
		return nil, fmt.Errorf("背景视频帧号 %d 超出范围", index)
	}
	return decodeRawFrameAt(b.path, b.times[index])
}

// frameReader 顺序解码一个视频，按帧号往后取（只能向前）。
// 输出时主视频、背景视频各开一个：时间线上的帧号是单调不减的（最近的帧只会越来越靠后），
// 按需往前走就行；同一帧可能被连续取多次，所以直接复用同一块缓冲。
type frameReader struct {
	cmd    *exec.Cmd
	out    io.ReadCloser
	buf    []byte
	img    *image.RGBA
	width  int
	height int
	index  int // 当前 img 是第几帧（0 开始），-1 表示还没读过
	stderr *bytes.Buffer
	mob    *mobileFrameReader // 手机端走 cgo，这个非空时下面的 cmd/out 都不用了
}

// newFrameReader 启动一个顺序解码进程；filter 是附加的解码滤镜（主视频用 HDR 还原 / 旋转）。
// seekTime > 0 时在输入端加 -ss：从这一刻开始解码，之后读到的第 0 帧就是 seekTime 之后的第一帧。
// 预览从视频中间开始时，靠它跳过前面的帧——否则要从头把所有帧都解码、读出来，等半天才开始出画面。
func newFrameReader(path string, width, height int, filter string, seekTime float64, rotate int) (*frameReader, error) {
	if mobileMedia {
		// 手机端：rotate 是显示矩阵自动旋转 + 手动旋转合起来要顺时针转的角度
		return mobileNewFrameReader(path, width, height, filter, seekTime, rotate)
	}
	args := []string{"-v", "error"}
	if seekTime > 0 {
		// 时间向下截断到微秒（和 GetImageByFrame 一样），避免四舍五入后刚好越过要取的那一帧
		micro := int64(seekTime * 1e6)
		if micro < 0 {
			micro = 0
		}
		args = append(args, "-ss", fmt.Sprintf("%d.%06d", micro/1000000, micro%1000000))
	}
	args = append(args,
		"-i", path,
		"-map", "0:v:0",
		"-an",
		"-fps_mode", "passthrough",
	)
	if filter != "" {
		args = append(args, "-vf", filter)
	}
	args = append(args, "-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1")
	cmd := exec.Command(ffmpegPath(), args...)
	hideCommandWindow(cmd)
	stderr := &bytes.Buffer{}
	cmd.Stderr = stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	buf := make([]byte, width*height*4)
	return &frameReader{
		cmd:    cmd,
		out:    out,
		buf:    buf,
		img:    &image.RGBA{Pix: buf, Stride: width * 4, Rect: image.Rect(0, 0, width, height)},
		width:  width,
		height: height,
		index:  -1,
		stderr: stderr,
	}, nil
}

// frame 取到第 index 帧并返回它；读完了或者解码出错返回 nil
func (r *frameReader) frame(index int) *image.RGBA {
	if r.mob != nil {
		return r.mob.frame(index)
	}
	for r.index < index {
		if _, err := io.ReadFull(r.out, r.buf); err != nil {
			return nil
		}
		r.index++
	}
	return r.img
}

// close 结束解码进程
func (r *frameReader) close() {
	if r.mob != nil {
		r.mob.close()
		return
	}
	if r.cmd != nil && r.cmd.Process != nil {
		r.cmd.Process.Kill()
	}
	r.cmd.Wait()
}

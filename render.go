package main

// 本文件负责把各种图层合成出一帧最终画面。图层从下到上的顺序是：
//
//	背景 -> 音频可视化 -> 视频下方图层（圆环/轨迹） -> 原视频 -> 视频上方图层（圆环/轨迹）
//
// 音频可视化固定画在背景之上、其它所有图层之下（对应需求第 8 条）。
// 原视频图层会做旋转、缩放、透明度和圆形裁切，使用的是逐像素反向映射 + 双线性插值，
// 并按行并行处理；其余图层全部使用 draw2d 的矢量光栅器绘制，边缘自带抗锯齿。

import (
	"image"
	"math"
	"runtime"
	"sync"

	"github.com/llgcode/draw2d/draw2dimg"
)

// renderState 是一帧渲染所需的全部数据快照。
// 渲染过程可能比较慢，所以先把需要的数据从管理器里拷出来，避免长时间持锁。
type renderState struct {
	config RotaenoVideoConfig
	// 输出画面尺寸
	width  int
	height int
	// 1 开始的帧号
	frame int
	// 0 开始的帧下标
	index int
	// 当前帧的旋转角度（弧度）
	degree float64
	// 当前帧的时间（秒）
	time float64
	// 自动缩放进度，0 表示正常状态，1 表示完全缩小
	shrink float64
	// 开头结尾自动淡化时这一帧的透明度倍率：1 = 正常，0 = 完全透明
	fade float64
	// 这一帧对应主视频 / 背景视频的帧号（-1 表示这一帧不画那个视频）
	mainIndex int
	bgIndex   int
	// 这一帧要画的背景视频画面（renderFrame 里解码好放进来）
	bgImage *image.RGBA
	// 所有帧的旋转角度与时间
	degrees []float64
	times   []float64
	// 音频可视化每一帧、每个环、每个分段的数值
	audioValues [][][]float32
	// 画面中心
	cx float64
	cy float64
	// 画面中心到四角的距离，自动缩放时所有半径都会扩展到它以外，保证完全离开画面
	maxRadius float64
	// 配置版本号，用于判断背景缓存是否有效
	version int
}

// expandRadius 按自动缩放进度把半径向外扩展。
// z 为 0 时返回原半径；z 为 1 时返回 maxRadius，保证圆环完全超出画面。
func expandRadius(radius, z, maxRadius float64) float64 {
	if z <= 0 {
		return radius
	}
	return radius + (maxRadius-radius)*z
}

// renderFrame 生成指定帧（帧号从 1 开始，指时间线上的帧）的最终画面。
// src 是已经解码好的主视频画面，bgSrc 是已经解码好的背景视频画面；传 nil 时会自己去解码
// （预览用）。帧号传 0 表示“还没有加载视频”，此时只画背景和圆环等背景层。
func (m *RotaenoVideoManager) renderFrame(frame int, src, bgSrc *image.RGBA) *image.RGBA {
	st := m.snapshot(frame)
	if st == nil {
		return nil
	}
	hasVideo := len(st.times) > 0 || st.mainIndex >= 0
	// 音频数值是按主视频帧号递推的，渲染前要先保证已经算到这一帧
	if st.config.AudioConfig.Enable && hasVideo && st.mainIndex >= 0 {
		if m.ensureAudioValues(st.mainIndex + 1) {
			m.mutex.Lock()
			st.audioValues = m.audioValues
			m.mutex.Unlock()
		}
	}
	if src == nil && st.mainIndex >= 0 {
		img, err := m.GetImageByFrame(st.mainIndex + 1)
		if err != nil {
			m.log.Error("decode frame %d failed: %s", st.mainIndex+1, err.Error())
		} else {
			src = img
		}
	}
	if bgSrc == nil && st.bgIndex >= 0 && m.bg != nil {
		img, err := m.bg.frameImage(st.bgIndex)
		if err != nil {
			m.log.Error("decode background frame %d failed: %s", st.bgIndex, err.Error())
		} else {
			bgSrc = img
		}
	}
	st.bgImage = bgSrc

	// 以背景视频为准、背景比主视频长的时候，超出主视频范围的那些帧没有主视频的数据：
	// 圆环、轨迹、音频可视化都完全不显示，只留背景层（和淡出/缩小的状态无关）
	mainOut := len(st.times) > 0 && st.mainIndex < 0

	canvas := newCanvas(st.width, st.height)
	m.drawBackgroundLayer(canvas, st)
	gc := newGraphicContext(canvas)
	// 背景之上的音频可视化
	if st.config.AudioConfig.Enable && !mainOut {
		drawAudioLayer(gc, st)
	}
	// 视频下方的圆环与轨迹
	if st.config.CircleConfig.Enable && !mainOut && !st.config.CircleConfig.AboveVideo {
		drawCircleLayer(gc, st)
	}
	if st.config.TrailConfig.Enable && !mainOut && !st.config.TrailConfig.AboveVideo {
		drawTrailLayer(gc, st)
	}
	// 原视频
	drawVideoLayer(canvas, src, st)
	// 视频上方的圆环与轨迹
	if st.config.CircleConfig.Enable && !mainOut && st.config.CircleConfig.AboveVideo {
		drawCircleLayer(gc, st)
	}
	if st.config.TrailConfig.Enable && !mainOut && st.config.TrailConfig.AboveVideo {
		drawTrailLayer(gc, st)
	}
	return canvas
}

// snapshot 抓取一帧渲染所需的数据快照。
// 还没有加载视频（len(times)==0）时也会返回一份快照，这样背景和圆环可以照常显示。
func (m *RotaenoVideoManager) snapshot(frame int) *renderState {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	width := m.config.GlobalConfig.Width
	height := m.config.GlobalConfig.Height
	st := &renderState{
		config:    m.config,
		width:     width,
		height:    height,
		frame:     frame,
		version:   m.configVersion,
		mainIndex: -1,
		bgIndex:   -1,
		fade:      1,
	}
	// 中心点偏移：主视频、圆环、轨迹、音频可视化都按 st.cx / st.cy 定位，改这里就一起动了
	st.cx = float64(width)/2 - 0.5 + m.config.VideoConfig.CenterX
	// 屏幕坐标 y 轴向下，用户说的“上下偏移”和画布坐标方向相反，所以 y 取反
	st.cy = float64(height)/2 - 0.5 - m.config.VideoConfig.CenterY
	st.maxRadius = math.Hypot(float64(width), float64(height))/2 + 10

	// 时间线建好之后按时间线的帧来取；那之前（解析中）还是主视频自己的帧
	times := m.times
	degrees := m.degrees
	if len(m.tlTimes) > 0 {
		times = m.tlTimes
		degrees = m.tlDegrees
	}
	if len(times) == 0 {
		return st
	}
	index := frame - 1
	if index < 0 {
		index = 0
	}
	if index >= len(times) {
		index = len(times) - 1
	}
	st.frame = index + 1
	st.index = index
	st.time = times[index]
	st.degrees = degrees
	st.times = times
	if index < len(degrees) {
		st.degree = degrees[index]
	}
	if index < len(m.tlMain) {
		st.mainIndex = m.tlMain[index]
		if index < len(m.tlBg) {
			st.bgIndex = m.tlBg[index]
		}
	} else {
		st.mainIndex = index
	}
	if m.audioValueVersion == m.configVersion {
		st.audioValues = m.audioValues
	}
	// 自动缩放 / 自动淡化的进度按主视频自己的时间算（主视频没画时不处理）
	if st.mainIndex >= 0 && st.mainIndex < len(m.times) {
		cfg := m.config.VideoConfig
		if cfg.Shrink || cfg.Fade {
			progress := m.edgeProgress(m.times[st.mainIndex])
			if cfg.Shrink {
				st.shrink = progress
			} else {
				st.fade = 1 - progress
			}
		}
	}
	return st
}

// edgeProgress 返回开头结尾过渡的进度：0 表示正常状态，1 表示完全“缩小/透明”。
// 游戏开始前是 1，开始时在 ShrinkTime 秒内线性变为 0，游戏结束后再用 ShrinkTime 秒变回 1。
// 自动缩放和自动淡化共用这套时间逻辑。
func (m *RotaenoVideoManager) edgeProgress(t float64) float64 {
	cfg := m.config.VideoConfig
	if cfg.ShrinkTime <= 0 || m.startFrame < 0 || m.endFrame < 0 {
		return 0
	}
	if m.startFrame >= len(m.times) || m.endFrame >= len(m.times) {
		return 0
	}
	startTime := m.times[m.startFrame]
	endTime := m.times[m.endFrame]
	duration := cfg.ShrinkTime
	if t <= startTime {
		return 1
	}
	if t < startTime+duration {
		return 1 - (t-startTime)/duration
	}
	if t <= endTime {
		return 0
	}
	if t < endTime+duration {
		return (t - endTime) / duration
	}
	return 1
}

// drawBackgroundLayer 绘制背景层：先铺一层纯色底，再把可选的背景图 / 背景视频叠上去。
// 纯色底是不透明的，所以最终画面一定不透明（MP4 没有透明通道）。
// 背景图与背景视频互斥（也可能都不选），透明度、填充方式共用同一组参数。
func (m *RotaenoVideoManager) drawBackgroundLayer(canvas *image.RGBA, st *renderState) {
	fillCanvas(canvas, st.config.BackgroundConfig.Color.rgba())
	bgCfg := st.config.BackgroundConfig
	if bgCfg.ImageAlpha == 0 {
		return
	}
	if bgCfg.VideoEnable {
		// 背景视频：这一帧没有对应画面（超出范围）时不画。
		// 视频每帧都不一样，不能像背景图那样缓存缩放结果；直接按行并行缩放着写进画布，
		// 省掉每帧分配一整幅中间图、再整体遍历一遍的开销。
		if st.bgImage != nil {
			drawVideoBackground(canvas, st.bgImage, st)
		}
		return
	}
	if !bgCfg.ImageEnable {
		return
	}
	layer := m.backgroundFor(st)
	if layer == nil {
		return
	}
	// 背景层按配置的透明度叠在纯色底上（mix 已经包含原图自身的透明度）
	rate := float64(bgCfg.ImageAlpha) / 255
	for offset := 0; offset < len(canvas.Pix) && offset < len(layer.Pix); offset += 4 {
		pixelAlpha := float64(layer.Pix[offset+3]) / 255
		if pixelAlpha == 0 {
			continue
		}
		mix := rate * pixelAlpha
		if mix >= 1 {
			canvas.Pix[offset] = layer.Pix[offset]
			canvas.Pix[offset+1] = layer.Pix[offset+1]
			canvas.Pix[offset+2] = layer.Pix[offset+2]
			continue
		}
		rest := 1 - mix
		canvas.Pix[offset] = clampByte(float64(layer.Pix[offset])*mix + float64(canvas.Pix[offset])*rest)
		canvas.Pix[offset+1] = clampByte(float64(layer.Pix[offset+1])*mix + float64(canvas.Pix[offset+1])*rest)
		canvas.Pix[offset+2] = clampByte(float64(layer.Pix[offset+2])*mix + float64(canvas.Pix[offset+2])*rest)
	}
}

// backgroundFor 取得与输出尺寸一致的背景图（保留原图透明度），内部带有缓存
func (m *RotaenoVideoManager) backgroundFor(st *renderState) *image.RGBA {
	m.imageMutex.Lock()
	defer m.imageMutex.Unlock()
	if m.background != nil && m.backgroundVersion == st.version &&
		m.background.Bounds().Dx() == st.width && m.background.Bounds().Dy() == st.height {
		return m.background
	}
	if m.backgroundRaw == nil {
		return nil
	}
	canvas := scaleBackground(m.backgroundRaw, st)
	m.background = canvas
	m.backgroundVersion = st.version
	return canvas
}

// scaleBackground 按背景的填充方式把一张原图缩放到输出画布大小（背景图和背景视频共用）
func scaleBackground(src *image.RGBA, st *renderState) *image.RGBA {
	canvas := image.NewRGBA(image.Rect(0, 0, st.width, st.height))
	sw := float64(src.Bounds().Dx())
	sh := float64(src.Bounds().Dy())
	xOffset := 0.0
	yOffset := 0.0
	scale := 1.0
	switch st.config.BackgroundConfig.FillMode {
	case BackGroundFillModeAuto:
		scale = math.Max(float64(st.width)/sw, float64(st.height)/sh)
	case BackGroundFillModeHorizonal:
		scale = float64(st.width) / sw
	case BackGroundFillModeVertical:
		scale = float64(st.height) / sh
	case BackGroundFillModeFree:
		xOffset = st.config.BackgroundConfig.XOffset
		yOffset = st.config.BackgroundConfig.YOffset
		scale = st.config.BackgroundConfig.Scale
	}
	if scale < 0.0001 {
		scale = 0.0001
	}
	// 反向映射：画布上的点 -> 原图上的点
	cx := sw/2 - 0.5
	cy := sh/2 - 0.5
	ncx := float64(st.width)/2 - 0.5
	ncy := float64(st.height)/2 - 0.5
	for x := 0; x < st.width; x++ {
		originX := cx + (float64(x)-ncx-xOffset)/scale
		for y := 0; y < st.height; y++ {
			originY := cy + (float64(y)-ncy-yOffset)/scale
			c := bilinearSample(src, originX, originY)
			if c.A == 0 {
				continue
			}
			canvas.SetRGBA(x, y, c)
		}
	}
	return canvas
}

// drawVideoBackground 把背景视频的这一帧按背景的填充方式缩放后，直接合成到画布上。
// 映射和 scaleBackground 完全一样（中心对齐 + 倍率），只是按行并行、并且一步完成合成：
// 逐像素取双线性采样的颜色，再按背景透明度混到（已经铺好纯色底的）画布上。
func drawVideoBackground(canvas *image.RGBA, src *image.RGBA, st *renderState) {
	bgCfg := st.config.BackgroundConfig
	rate := float64(bgCfg.ImageAlpha) / 255
	sw := float64(src.Bounds().Dx())
	sh := float64(src.Bounds().Dy())
	xOffset := 0.0
	yOffset := 0.0
	scale := 1.0
	switch bgCfg.FillMode {
	case BackGroundFillModeAuto:
		scale = math.Max(float64(st.width)/sw, float64(st.height)/sh)
	case BackGroundFillModeHorizonal:
		scale = float64(st.width) / sw
	case BackGroundFillModeVertical:
		scale = float64(st.height) / sh
	case BackGroundFillModeFree:
		xOffset = bgCfg.XOffset
		yOffset = bgCfg.YOffset
		scale = bgCfg.Scale
	}
	if scale < 0.0001 {
		scale = 0.0001
	}
	// 反向映射：画布上的点 -> 原图上的点。每一列的 originX 是固定的，先算好，
	// 内层循环里就不用反复做乘除和 float64(x) 转换了。
	cx := sw/2 - 0.5
	cy := sh/2 - 0.5
	ncx := float64(st.width)/2 - 0.5
	ncy := float64(st.height)/2 - 0.5
	originX := make([]float64, st.width)
	for x := 0; x < st.width; x++ {
		originX[x] = cx + (float64(x)-ncx-xOffset)/scale
	}
	workers := runtime.NumCPU()
	if workers > st.height {
		workers = st.height
	}
	rowsPer := (st.height + workers - 1) / workers
	var wg sync.WaitGroup
	for id := 0; id < workers; id++ {
		y0 := id * rowsPer
		y1 := y0 + rowsPer
		if y1 > st.height {
			y1 = st.height
		}
		if y0 >= y1 {
			break
		}
		wg.Add(1)
		go func(y0, y1 int) {
			defer wg.Done()
			for y := y0; y < y1; y++ {
				originY := cy + (float64(y)-ncy-yOffset)/scale
				rowOffset := y * canvas.Stride
				for x := 0; x < st.width; x++ {
					c := bilinearSample(src, originX[x], originY)
					if c.A == 0 {
						continue
					}
					mix := rate * float64(c.A) / 255
					offset := rowOffset + x*4
					if mix >= 1 {
						canvas.Pix[offset] = c.R
						canvas.Pix[offset+1] = c.G
						canvas.Pix[offset+2] = c.B
						continue
					}
					rest := 1 - mix
					canvas.Pix[offset] = clampByte(float64(c.R)*mix + float64(canvas.Pix[offset])*rest)
					canvas.Pix[offset+1] = clampByte(float64(c.G)*mix + float64(canvas.Pix[offset+1])*rest)
					canvas.Pix[offset+2] = clampByte(float64(c.B)*mix + float64(canvas.Pix[offset+2])*rest)
				}
			}
		}(y0, y1)
	}
	wg.Wait()
}

// drawVideoLayer 把原视频画面旋转、缩放、裁切后叠加到画布上
func drawVideoLayer(canvas *image.RGBA, src *image.RGBA, st *renderState) {
	if src == nil {
		return
	}
	cw := canvas.Bounds().Dx()
	ch := canvas.Bounds().Dy()
	sw := src.Bounds().Dx()
	sh := src.Bounds().Dy()
	if sw < 2 || sh < 2 {
		return
	}
	scale := st.config.VideoConfig.Scale
	if st.config.VideoConfig.Shrink {
		// 自动缩放：片头片尾用「按原视频长宽比刚好放进画面」的倍率（比较窄的视频靠高度撑满、
		// 比较宽的视频靠宽度撑满），再渐变回配置的倍率。
		// 直接用 1.0 是不对的：那表示按原视频原始像素绘制，不同分辨率的素材会超出或填不满画面。
		fit := math.Min(float64(cw)/float64(sw), float64(ch)/float64(sh))
		scale = scale + (fit-scale)*st.shrink
	}
	if scale < 0.0001 {
		scale = 0.0001
	}
	alpha := float64(st.config.VideoConfig.A) / 255 * st.fade
	cutRadius := 0.0
	if st.config.CutConfig.Enable && st.config.CutConfig.Radius > 0 {
		cutRadius = expandRadius(st.config.CutConfig.Radius, st.shrink, st.maxRadius)
	}
	cutR2 := cutRadius * cutRadius

	cosD := math.Cos(st.degree)
	sinD := math.Sin(st.degree)
	inv := 1 / scale
	stepX := cosD * inv
	stepY := sinD * inv
	srcMaxX := float64(sw - 1)
	srcMaxY := float64(sh - 1)
	// 原图中心与画布中心
	srcCx := float64(sw)/2 - 0.5
	srcCy := float64(sh)/2 - 0.5

	workers := runtime.NumCPU()
	if workers > ch {
		workers = ch
	}
	rowsPer := (ch + workers - 1) / workers
	var wg sync.WaitGroup
	for id := 0; id < workers; id++ {
		y0 := id * rowsPer
		y1 := y0 + rowsPer
		if y1 > ch {
			y1 = ch
		}
		if y0 >= y1 {
			break
		}
		wg.Add(1)
		go func(y0, y1 int) {
			defer wg.Done()
			for y := y0; y < y1; y++ {
				dy := float64(y) - st.cy
				xMin := 0
				xMax := cw - 1
				if cutRadius > 0 {
					// 裁切环只保留圆心附近的像素，先算出这一行有效的横坐标范围
					if dy*dy >= cutR2 {
						continue
					}
					half := math.Sqrt(cutR2 - dy*dy)
					xMin = int(math.Ceil(st.cx - half))
					xMax = int(math.Floor(st.cx + half))
					if xMin < 0 {
						xMin = 0
					}
					if xMax > cw-1 {
						xMax = cw - 1
					}
					if xMin > xMax {
						continue
					}
				}
				// 旋转 + 缩放是线性映射，逐像素只需要做加法，避免在内层循环里算三角函数
				dx := float64(xMin) - st.cx
				sx := srcCx + (dx*cosD-dy*sinD)*inv
				sy := srcCy + (dx*sinD+dy*cosD)*inv
				offset := y*canvas.Stride + xMin*4
				for x := xMin; x <= xMax; x++ {
					if sx >= 0 && sy >= 0 && sx < srcMaxX && sy < srcMaxY {
						ix := int(sx)
						iy := int(sy)
						fx := sx - float64(ix)
						fy := sy - float64(iy)
						base := iy*src.Stride + ix*4
						next := base + src.Stride
						w00 := (1 - fx) * (1 - fy)
						w10 := fx * (1 - fy)
						w01 := (1 - fx) * fy
						w11 := fx * fy
						r := float64(src.Pix[base])*w00 + float64(src.Pix[base+4])*w10 +
							float64(src.Pix[next])*w01 + float64(src.Pix[next+4])*w11
						g := float64(src.Pix[base+1])*w00 + float64(src.Pix[base+5])*w10 +
							float64(src.Pix[next+1])*w01 + float64(src.Pix[next+5])*w11
						b := float64(src.Pix[base+2])*w00 + float64(src.Pix[base+6])*w10 +
							float64(src.Pix[next+2])*w01 + float64(src.Pix[next+6])*w11
						if alpha >= 1 {
							canvas.Pix[offset] = clampByte(r)
							canvas.Pix[offset+1] = clampByte(g)
							canvas.Pix[offset+2] = clampByte(b)
						} else {
							keep := 1 - alpha
							canvas.Pix[offset] = clampByte(r*alpha + float64(canvas.Pix[offset])*keep)
							canvas.Pix[offset+1] = clampByte(g*alpha + float64(canvas.Pix[offset+1])*keep)
							canvas.Pix[offset+2] = clampByte(b*alpha + float64(canvas.Pix[offset+2])*keep)
						}
					}
					sx += stepX
					sy += stepY
					offset += 4
				}
			}
		}(y0, y1)
	}
	wg.Wait()
}

// withAlpha 返回按倍率缩放透明度后的颜色（自动淡化用）
func (c Color) withAlpha(rate float64) Color {
	c.A = uint8(float64(c.A) * rate)
	return c
}

// drawCircleLayer 绘制纯色圆环
func drawCircleLayer(gc *draw2dimg.GraphicContext, st *renderState) {
	cfg := st.config.CircleConfig
	radius := expandRadius(cfg.Radius, st.shrink, st.maxRadius)
	strokeCircle(gc, st.cx, st.cy, radius, cfg.Width, cfg.Color.withAlpha(st.fade))
}

// drawTrailLayer 绘制旋转轨迹。
// 轨迹由一系列点连成：第 i 个点在半径 startRadius + speed*(当前时间 - 第 i 帧时间) 处，
// 角度取第 i 帧的旋转角度，于是越早的帧对应的点越靠外，连起来就是向外扩散的轨迹。
//
// 两个细节：
// 1. 屏幕坐标的 y 轴向下，所以用 -sin 才是和视频旋转一致的逆时针方向；
// 2. 除了这条线，还要在旋转角度 +180° 的位置画一条关于画面中心对称的线。
func drawTrailLayer(gc *draw2dimg.GraphicContext, st *renderState) {
	cfg := st.config.TrailConfig
	if cfg.Speed <= 0 || len(st.times) == 0 {
		return
	}
	startRadius := expandRadius(cfg.Radius, st.shrink, st.maxRadius)
	points := make([][2]float64, 0, 512)
	for i := st.index; i >= 0 && i < len(st.times); i-- {
		distance := cfg.Speed * (st.time - st.times[i])
		radius := startRadius + distance
		// 超过“最大半径”的轨迹点不显示；最大半径也不会超过画面能容纳的范围
		if radius > cfg.MaxRadius || radius > st.maxRadius {
			break
		}
		angle := 0.0
		if i < len(st.degrees) {
			angle = st.degrees[i]
		}
		points = append(points, [2]float64{
			st.cx + radius*math.Cos(angle),
			st.cy - radius*math.Sin(angle),
		})
	}
	if len(points) < 2 {
		return
	}
	// 关于画面中心点对称的另一条轨迹，等价于把角度加上 180°
	mirror := make([][2]float64, len(points))
	for i, p := range points {
		mirror[i] = [2]float64{2*st.cx - p[0], 2*st.cy - p[1]}
	}
	// 关于画面中心点对称的另一条轨迹，等价于把角度加上 180°；两条轨迹都只画线本身
	strokeSmoothPolyline(gc, points, cfg.Width, cfg.Color.withAlpha(st.fade))
	strokeSmoothPolyline(gc, mirror, cfg.Width, cfg.Color.withAlpha(st.fade))
}

// drawAudioLayer 绘制所有音频可视化环
func drawAudioLayer(gc *draw2dimg.GraphicContext, st *renderState) {
	if st.audioValues == nil {
		// 没有音频数据（例如还没加载视频）时不画，否则会画出一圈没有意义的直线
		return
	}
	rings := st.config.AudioConfig.Rings
	for id := range rings {
		var values []float32
		if id < len(st.audioValues) && st.mainIndex >= 0 && st.mainIndex < len(st.audioValues[id]) {
			values = st.audioValues[id][st.mainIndex]
		}
		drawAudioRing(gc, st, &rings[id], values)
	}
}

// drawAudioRing 绘制单个音频可视化环。
//
// 各分段的角度分布：360° 被均分成 segments 段，第 i 段在 base + i*360/segments 处，
// 所以 36 段时第一段在 0°、最后一段在 350°（不会有重复的 360° 点）。
// 折线模式把各段顶点连成一个闭合环；柱形模式每段画一个矩形，
// 矩形宽度完全由配置的线宽决定，高度由响度决定（高度为负时柱子向内长）。
func drawAudioRing(gc *draw2dimg.GraphicContext, st *renderState, ring *AudioRingConfig, values []float32) {
	segments := ring.Segments
	if segments < 2 {
		return
	}
	inner := expandRadius(ring.Radius, st.shrink, st.maxRadius)
	outerMax := expandRadius(ring.Radius+ring.Height, st.shrink, st.maxRadius)
	base := ring.StartAngle*math.Pi/180 + ring.RotateSpeed*math.Pi/180*st.time
	step := math.Pi * 2 / float64(segments)
	if !ring.Clockwise {
		step = -step
	}
	// angleAt/radiusAt 把「第几段」映射成角度和半径
	angleAt := func(index int) float64 {
		return base + step*float64(index)
	}
	radiusAt := func(index int) float64 {
		value := 0.0
		if index < len(values) {
			value = float64(values[index])
		}
		return inner + (outerMax-inner)*value
	}

	if ring.Display == AudioDisplayBar {
		// 柱形：沿径向的矩形，宽度是切向的固定像素宽度（不是扇形）
		half := ring.Width / 2
		for i := 0; i < segments; i++ {
			angle := angleAt(i)
			cosA := math.Cos(angle)
			sinA := math.Sin(angle)
			// 切向单位向量 (-sin, cos) 乘以半宽，得到矩形的横向偏移
			tx := -sinA * half
			ty := cosA * half
			radius := radiusAt(i)
			fillPolygon(gc, [][2]float64{
				{st.cx + cosA*inner + tx, st.cy + sinA*inner + ty},
				{st.cx + cosA*radius + tx, st.cy + sinA*radius + ty},
				{st.cx + cosA*radius - tx, st.cy + sinA*radius - ty},
				{st.cx + cosA*inner - tx, st.cy + sinA*inner - ty},
			}, ring.Color.withAlpha(st.fade))
		}
		return
	}

	// 折线：把各段顶点连成一条首尾相接的折线。
	// 这里刻意用直线而不是曲线——音环要保留每个频段的“尖角”，
	// 曲线平滑只用在旋转轨迹上。
	points := make([][2]float64, segments)
	for i := 0; i < segments; i++ {
		radius := radiusAt(i)
		angle := angleAt(i)
		points[i] = [2]float64{
			st.cx + radius*math.Cos(angle),
			st.cy + radius*math.Sin(angle),
		}
	}
	if ring.Width > 0 && ring.Color.A > 0 {
		gc.SetStrokeColor(ring.Color.withAlpha(st.fade).premultipliedRGBA())
		gc.SetLineWidth(ring.Width)
		gc.MoveTo(points[0][0], points[0][1])
		for i := 1; i < len(points); i++ {
			gc.LineTo(points[i][0], points[i][1])
		}
		gc.Close()
		gc.Stroke()
	}
}

package main

// 本文件存放所有与视频配置相关的数据结构、默认值，以及配置文件的读写。
//
// 设计说明：
// 1. 所有可配置项都放在 RotaenoVideoConfig 中，整个结构体会被序列化进 config.json，
//    用户重新打开软件时可以直接复用上一次的配置。
// 2. 所有半径、宽度、速度等长度单位都是“输出视频像素”，时间单位是秒，角度单位是度。
// 3. 配置文件里如果出现非法值（例如宽度为 0、缩放为负数），会在 normalizeVideoConfig
//    里被修正为安全值，保证后续渲染代码不需要再做校验。

import (
	"bytes"
	"encoding/json"
	"image/color"
	"math"
	"os"
)

// Color 是一个带透明度的颜色，A 为 255 时完全不透明。
// 界面上的“透明度”直接使用 A 分量表示。
type Color struct {
	R uint8 `json:"r"`
	G uint8 `json:"g"`
	B uint8 `json:"b"`
	A uint8 `json:"a"`
}

// rgba 返回普通（非预乘）颜色，用于 image/draw 的合成
func (c Color) rgba() color.RGBA {
	return color.RGBA{R: c.R, G: c.G, B: c.B, A: c.A}
}

// premultipliedRGBA 返回预乘透明度后的颜色。
// draw2d 内部的画笔默认把传入的颜色当作“预乘”颜色处理，如果直接传普通颜色，
// 半透明的颜色会显得发白，所以这里统一做一次预乘。
func (c Color) premultipliedRGBA() color.RGBA {
	a := uint32(c.A)
	return color.RGBA{
		R: uint8(uint32(c.R) * a / 255),
		G: uint8(uint32(c.G) * a / 255),
		B: uint8(uint32(c.B) * a / 255),
		A: c.A,
	}
}

// 背景图片的缩放方式
type BackgroundFillMode int

const (
	// 自动填满：缩放到长宽中较大的一方填满画面，另一方溢出
	BackGroundFillModeAuto BackgroundFillMode = iota
	// 水平方向填满
	BackGroundFillModeHorizonal
	// 垂直方向填满
	BackGroundFillModeVertical
	// 自由缩放：使用配置里的偏移与倍率
	BackGroundFillModeFree
)

// 背景图片的缩放方式名称，顺序与上面的常量一致
var backgroundFillModeNames = []string{
	"自动填满",
	"水平方向填满",
	"垂直方向填满",
	"手动调整",
}

// GlobalConfig 是输出视频的基础参数
type GlobalConfig struct {
	// 输出视频宽度（像素）
	Width int `json:"width"`
	// 输出视频高度（像素）
	Height int `json:"height"`
}

// VideoConfig 是原视频画面的参数
type VideoConfig struct {
	// 正常状态下的视频缩放倍率，越小画面越小
	Scale float64 `json:"scale"`
	// 视频透明度，0-255
	A uint8 `json:"a"`
	// 是否开启开头结尾自动缩放
	Shrink bool `json:"shrink"`
	// 自动缩放时长（秒）
	ShrinkTime float64 `json:"shrinkTime"`
	// 原视频需要顺时针旋转的角度，只能是 0 / 90 / 180 / 270 之一。
	// 用于录制时画面就转过的视频：旋转图像本身，同时四角色块也从旋转后的画面里读。
	Rotate int `json:"rotate"`
	// 手动模式：是否把 HDR 画面还原成 SDR。
	// 能自动识别出 HDR 类型（PQ/HLG）时不用这个开关，程序会直接按元数据转换。
	HDRToSDR bool `json:"hdrToSDR"`
	// 手动模式的峰值亮度（nits）：HDR 内容的最亮值，调小画面更亮、调大更暗
	HDRPeak float64 `json:"hdrPeak"`
	// 手动模式的色调映射算法，取 hdrAlgorithmNames 的下标
	HDRAlgorithm int `json:"hdrAlgorithm"`
	// 手动模式的去饱和强度（0~3，越大颜色越淡）
	HDRDesat float64 `json:"hdrDesat"`
	// 输出时主视频的音量倍率：0 静音，1 原音量，最大 2（200%）。
	// 只影响输出视频的音轨，音频可视化仍按原视频的音量分析。
	Volume float64 `json:"volume"`
	// 画面中心点偏移（像素）：主视频、圆环、轨迹、音频可视化一起平移
	CenterX float64 `json:"centerX"`
	CenterY float64 `json:"centerY"`
	// 是否开启开头结尾自动淡化（与 Shrink 二选一，可以都不开）
	Fade bool `json:"fade"`
}

// HDR 色调映射算法，顺序和界面下拉框一致；第一项是"不做压缩、直接映射"
var hdrAlgorithmNames = []string{"直接映射", "Mobius", "Reinhard", "Hable"}

// 对应 ffmpeg tonemap 滤镜的算法名，空字符串表示不加 tonemap
var hdrAlgorithmFilters = []string{"", "mobius", "reinhard", "hable"}

// 原视频旋转选项的名字与对应的顺时针角度，界面上用下拉框选择
var videoRotateNames = []string{"不旋转", "顺时针旋转 90°", "逆时针旋转 90°", "旋转 180°"}
var videoRotateValues = []int{0, 90, 270, 180}

// rotateFilter 返回把画面旋转指定角度所需的 ffmpeg 滤镜片段，空字符串表示不旋转。
// 图像预览、输出解码、四角色块解析三处都要用同一套旋转，否则角度会对不上。
func rotateFilter(rotate int) string {
	switch rotate {
	case 90:
		return "transpose=1"
	case 180:
		return "transpose=1,transpose=1"
	case 270:
		return "transpose=2"
	}
	return ""
}

// BackgroundConfig 是背景层的参数。
// 背景始终是「一层纯色底 + 可选的一张背景图叠在上面」，
// 背景图没启用（或者还没选图片）时就只有纯色底。
type BackgroundConfig struct {
	// 纯色底的颜色，直接用 RGB，不提供透明度
	Color Color `json:"color"`
	// 是否启用上面的背景图
	ImageEnable bool `json:"imageEnable"`
	// 背景图的透明度，0-255
	ImageAlpha uint8 `json:"imageAlpha"`
	// 背景图的缩放方式
	FillMode BackgroundFillMode `json:"fillMode"`
	// 背景图路径
	FilePath string `json:"filePath"`
	// 手动调整时的水平偏移
	XOffset float64 `json:"xOffset"`
	// 手动调整时的垂直偏移
	YOffset float64 `json:"yOffset"`
	// 手动调整时的缩放倍率
	Scale float64 `json:"scale"`
	// 旧版本的背景类型（0 空白 / 1 纯色 / 2 图片），只用于迁移老配置，迁移后清零
	Type int `json:"type,omitempty"`
	// 是否启用背景视频（与 ImageEnable 互斥，也可以两个都不选）；
	// 透明度、填充方式、平移、缩放沿用上面图片的那几个参数。
	VideoEnable bool `json:"videoEnable"`
	// 背景视频路径
	VideoPath string `json:"videoPath"`
	// 背景视频相对主视频的偏移（秒）：正数表示背景视频向后偏移（晚出现），负数向前
	VideoOffset float64 `json:"videoOffset"`
	// 输出时背景视频的音量倍率：0 静音，1 原音量，最大 2（200%）
	VideoVolume float64 `json:"videoVolume"`
	// 以哪个视频的时间轴为准：0 = 主视频，1 = 背景视频
	TimelineFrom int `json:"timelineFrom"`
}

// CircleConfig 是纯色圆环（装饰用）的参数
type CircleConfig struct {
	Enable bool `json:"enable"`
	// true 表示画在视频上方，false 表示画在视频下方
	AboveVideo bool    `json:"aboveVideo"`
	Radius     float64 `json:"radius"`
	Width      float64 `json:"width"`
	Color      Color   `json:"color"`
}

// TrailConfig 是旋转轨迹的参数
type TrailConfig struct {
	Enable     bool `json:"enable"`
	AboveVideo bool `json:"aboveVideo"`
	// 轨迹起点半径（像素）
	Radius float64 `json:"radius"`
	// 扩散速度（像素/秒）
	Speed float64 `json:"speed"`
	// 轨迹线宽度（像素）
	Width float64 `json:"width"`
	// 轨迹的最大半径：超出这个半径的轨迹点不再显示
	MaxRadius float64 `json:"maxRadius"`
	Color     Color   `json:"color"`
}

// CutConfig 是裁切环的参数：开启后把原视频超出该圆环的部分裁掉
type CutConfig struct {
	Enable bool    `json:"enable"`
	Radius float64 `json:"radius"`
}

// 音频可视化环的显示类型
const (
	// AudioDisplayLine 把各段顶点连成一个闭合的环
	AudioDisplayLine = 0
	// AudioDisplayBar 每一段画成一个矩形柱子
	AudioDisplayBar = 1
)

// 显示类型的名字，顺序与上面的常量一致（界面上用下拉框选择，方便以后扩展更多类型）
var audioDisplayNames = []string{"折线", "柱形"}

// AudioRingConfig 是音频可视化中单个环的参数
type AudioRingConfig struct {
	// 环的基准半径（像素）
	Radius float64 `json:"radius"`
	// 环的最大高度（像素），即“半径 + 高度”相当于外沿最大半径；
	// 取负值表示向内生长
	Height float64 `json:"height"`
	// 最低频率（Hz）
	LowHz float64 `json:"lowHz"`
	// 最高频率（Hz）
	HighHz float64 `json:"highHz"`
	// 频率分布方向：true 表示从最低频率开始顺时针铺开，false 表示逆时针
	Clockwise bool `json:"clockwise"`
	// 频谱分成多少段
	Segments int `json:"segments"`
	// 最低频率所在角度（度）
	StartAngle float64 `json:"startAngle"`
	// 整个频谱的旋转速度（度/秒），负数表示反向旋转
	RotateSpeed float64 `json:"rotateSpeed"`
	// 线宽（像素），柱形模式下就是柱子的宽度
	Width float64 `json:"width"`
	// 缓降时长（秒）：从满高度匀速落回 0 需要的时间。
	// 换算成下落速度就是 1/秒；取 0 表示不缓降，始终显示当前响度。
	Fall float64 `json:"fall"`
	// 旧版本的“衰减速度”（百分比/秒），只用于把老配置换算成 Fall，迁移后会清零
	Decay float64 `json:"decay,omitempty"`
	// 音量增益：响度先按对数映射成高度百分比，再乘这个系数；
	// 数值越大，同样的响度显示得越高，超过满高度就按满高度算
	Gain float64 `json:"gain"`
	// 显示类型，取 AudioDisplayLine 或 AudioDisplayBar
	Display int   `json:"display"`
	Color   Color `json:"color"`

	// 下面两个是旧版本的字段，只用于把老配置迁移到 Radius/Height，迁移后会清零不再写出
	MinRadius float64 `json:"minRadius,omitempty"`
	MaxRadius float64 `json:"maxRadius,omitempty"`
	Reverse   bool    `json:"reverse,omitempty"`
}

// AudioConfig 是音频可视化整体的参数
type AudioConfig struct {
	Enable bool              `json:"enable"`
	Rings  []AudioRingConfig `json:"rings"`
}

// RotaenoVideoConfig 是视频的全部配置
type RotaenoVideoConfig struct {
	GlobalConfig     GlobalConfig     `json:"globalConfig"`
	VideoConfig      VideoConfig      `json:"videoConfig"`
	BackgroundConfig BackgroundConfig `json:"backgroundConfig"`
	CircleConfig     CircleConfig     `json:"circleConfig"`
	TrailConfig      TrailConfig      `json:"trailConfig"`
	CutConfig        CutConfig        `json:"cutConfig"`
	AudioConfig      AudioConfig      `json:"audioConfig"`
}

// RotaenoEditerConfig 是配置文件整体结构
type RotaenoEditerConfig struct {
	// 上一次打开的视频
	InputFile string `json:"inputFile"`
	// 上一次的输出路径
	OutputFile string `json:"outputFile"`
	// 日志等级
	LogLevel    int                `json:"logLevel"`
	VideoConfig RotaenoVideoConfig `json:"videoConfig"`
}

// defaultAudioRings 返回默认的音频可视化环配置
func defaultAudioRings() []AudioRingConfig {
	return []AudioRingConfig{
		{
			Radius:      700,
			Height:      200,
			LowHz:       100,
			HighHz:      2000,
			Clockwise:   true,
			Segments:    96,
			StartAngle:  0,
			RotateSpeed: 3,
			Width:       2,
			Fall:        2,
			Gain:        1.5,
			Display:     AudioDisplayLine,
			Color:       Color{R: 255, G: 90, B: 90, A: 255},
		},
	}
}

// defaultVideoConfig 返回一份默认的视频配置，首次运行或配置文件损坏时使用。
// 这里的取值是作者实际调出来比较好看的一套，改动时注意保持可用。
func defaultVideoConfig() RotaenoVideoConfig {
	return RotaenoVideoConfig{
		GlobalConfig: GlobalConfig{Width: 1920, Height: 1080},
		VideoConfig: VideoConfig{
			Scale:      0.7,
			A:          255,
			Shrink:     false,
			ShrinkTime: 2,
			Rotate:     0,
			// HDR 默认不转换；只有用户明确勾选（或能自动识别出 HDR 类型）时才处理
			HDRToSDR:     false,
			HDRPeak:      203,
			HDRAlgorithm: 1,
			HDRDesat:     0,
			Volume:       1,
			CenterX:      0,
			CenterY:      0,
			Fade:         false,
		},
		BackgroundConfig: BackgroundConfig{
			Color:       Color{R: 0, G: 0, B: 0, A: 255},
			ImageEnable: true,
			ImageAlpha:  255,
			FillMode:    BackGroundFillModeAuto,
			Scale:       1,
			VideoVolume: 1,
		},
		CircleConfig: CircleConfig{
			Enable:     true,
			AboveVideo: false,
			Radius:     500,
			Width:      12,
			Color:      Color{R: 255, G: 255, B: 255, A: 255},
		},
		TrailConfig: TrailConfig{
			Enable:     true,
			AboveVideo: true,
			Radius:     500,
			Speed:      600,
			Width:      7,
			MaxRadius:  2210,
			Color:      Color{R: 255, G: 255, B: 255, A: 255},
		},
		CutConfig: CutConfig{
			Enable: true,
			Radius: 540,
		},
		AudioConfig: AudioConfig{
			Enable: true,
			Rings:  defaultAudioRings(),
		},
	}
}

// normalizeVideoConfig 把配置里明显非法的数值修正为安全值。
// 配置可能来自用户手动编辑过的 config.json，所以这里需要做一次校验。
func normalizeVideoConfig(cfg *RotaenoVideoConfig) {
	if cfg.GlobalConfig.Width < 16 {
		cfg.GlobalConfig.Width = 1920
	}
	if cfg.GlobalConfig.Height < 16 {
		cfg.GlobalConfig.Height = 1080
	}
	if cfg.GlobalConfig.Width > 8192 {
		cfg.GlobalConfig.Width = 8192
	}
	if cfg.GlobalConfig.Height > 8192 {
		cfg.GlobalConfig.Height = 8192
	}
	if cfg.VideoConfig.Scale <= 0.0001 || math.IsNaN(cfg.VideoConfig.Scale) {
		cfg.VideoConfig.Scale = 0.7
	}
	if cfg.VideoConfig.Scale > 20 {
		cfg.VideoConfig.Scale = 20
	}
	// 旋转只能是 0/90/180/270，其它值当成不旋转
	if cfg.VideoConfig.Rotate != 90 && cfg.VideoConfig.Rotate != 180 && cfg.VideoConfig.Rotate != 270 {
		cfg.VideoConfig.Rotate = 0
	}
	// HDR 参数：峰值亮度按常见 HDR 内容范围夹一下，算法只能是列表里的项
	if math.IsNaN(cfg.VideoConfig.HDRPeak) || cfg.VideoConfig.HDRPeak < 50 {
		cfg.VideoConfig.HDRPeak = 203
	}
	if cfg.VideoConfig.HDRPeak > 4000 {
		cfg.VideoConfig.HDRPeak = 4000
	}
	if cfg.VideoConfig.HDRAlgorithm < 0 || cfg.VideoConfig.HDRAlgorithm >= len(hdrAlgorithmNames) {
		cfg.VideoConfig.HDRAlgorithm = 0
	}
	if math.IsNaN(cfg.VideoConfig.HDRDesat) || cfg.VideoConfig.HDRDesat < 0 {
		cfg.VideoConfig.HDRDesat = 0
	}
	if cfg.VideoConfig.HDRDesat > 3 {
		cfg.VideoConfig.HDRDesat = 3
	}
	// 音量倍率 0~2（0 是静音，所以不能用 0 当“没配置”）
	if math.IsNaN(cfg.VideoConfig.Volume) || cfg.VideoConfig.Volume < 0 {
		cfg.VideoConfig.Volume = 1
	}
	if cfg.VideoConfig.Volume > 2 {
		cfg.VideoConfig.Volume = 2
	}
	if math.IsNaN(cfg.VideoConfig.CenterX) {
		cfg.VideoConfig.CenterX = 0
	}
	if math.IsNaN(cfg.VideoConfig.CenterY) {
		cfg.VideoConfig.CenterY = 0
	}
	// 自动缩放与自动淡化互斥；同时打开时保留缩放
	if cfg.VideoConfig.Shrink {
		cfg.VideoConfig.Fade = false
	}
	if math.IsNaN(cfg.BackgroundConfig.VideoVolume) || cfg.BackgroundConfig.VideoVolume < 0 {
		cfg.BackgroundConfig.VideoVolume = 1
	}
	if cfg.BackgroundConfig.VideoVolume > 2 {
		cfg.BackgroundConfig.VideoVolume = 2
	}
	if math.IsNaN(cfg.BackgroundConfig.VideoOffset) {
		cfg.BackgroundConfig.VideoOffset = 0
	}
	if cfg.BackgroundConfig.TimelineFrom != 1 {
		cfg.BackgroundConfig.TimelineFrom = 0
	}
	// 启用图片和启用视频互斥
	if cfg.BackgroundConfig.VideoEnable {
		cfg.BackgroundConfig.ImageEnable = false
	}
	if cfg.TrailConfig.MaxRadius <= 0 || math.IsNaN(cfg.TrailConfig.MaxRadius) {
		cfg.TrailConfig.MaxRadius = 2210
	}
	if cfg.VideoConfig.ShrinkTime < 0 || math.IsNaN(cfg.VideoConfig.ShrinkTime) {
		cfg.VideoConfig.ShrinkTime = 0
	}
	if cfg.VideoConfig.ShrinkTime > 30 {
		cfg.VideoConfig.ShrinkTime = 30
	}
	if cfg.BackgroundConfig.Scale <= 0.0001 || math.IsNaN(cfg.BackgroundConfig.Scale) {
		cfg.BackgroundConfig.Scale = 1
	}
	if cfg.BackgroundConfig.FillMode < BackGroundFillModeAuto || cfg.BackgroundConfig.FillMode > BackGroundFillModeFree {
		cfg.BackgroundConfig.FillMode = BackGroundFillModeAuto
	}
	// 老版本用 type 表示“空白/纯色/图片”，现在统一成“纯色底 + 可选图片层”：
	// type==2（图片背景）迁移成启用图片层，其它值保持纯色底。
	if cfg.BackgroundConfig.Type == 2 {
		cfg.BackgroundConfig.ImageEnable = true
	}
	cfg.BackgroundConfig.Type = 0
	if cfg.BackgroundConfig.ImageAlpha == 0 && cfg.BackgroundConfig.ImageEnable {
		cfg.BackgroundConfig.ImageAlpha = 255
	}
	// 纯色底不提供透明度，强制不透明
	cfg.BackgroundConfig.Color.A = 255
	if cfg.CircleConfig.Radius < 0 || math.IsNaN(cfg.CircleConfig.Radius) {
		cfg.CircleConfig.Radius = 0
	}
	if cfg.CircleConfig.Width < 0 || math.IsNaN(cfg.CircleConfig.Width) {
		cfg.CircleConfig.Width = 0
	}
	if cfg.TrailConfig.Radius < 0 || math.IsNaN(cfg.TrailConfig.Radius) {
		cfg.TrailConfig.Radius = 0
	}
	if cfg.TrailConfig.Speed < 0 || math.IsNaN(cfg.TrailConfig.Speed) {
		cfg.TrailConfig.Speed = 0
	}
	if cfg.TrailConfig.Width < 0 || math.IsNaN(cfg.TrailConfig.Width) {
		cfg.TrailConfig.Width = 0
	}
	if cfg.CutConfig.Radius < 0 || math.IsNaN(cfg.CutConfig.Radius) {
		cfg.CutConfig.Radius = 0
	}
	for i := range cfg.AudioConfig.Rings {
		ring := &cfg.AudioConfig.Rings[i]
		// 老版本用的是「最小半径 + 最大半径」，迁移成「半径 + 高度」
		if ring.Radius == 0 && ring.Height == 0 && (ring.MinRadius != 0 || ring.MaxRadius != 0) {
			ring.Radius = ring.MinRadius
			ring.Height = ring.MaxRadius - ring.MinRadius
			if ring.Reverse {
				ring.Clockwise = false
			}
		}
		ring.MinRadius = 0
		ring.MaxRadius = 0
		ring.Reverse = false

		if ring.Segments < 2 {
			ring.Segments = 2
		}
		if ring.Segments > 720 {
			ring.Segments = 720
		}
		if ring.LowHz < 1 {
			ring.LowHz = 1
		}
		if ring.HighHz > audioMaxHz {
			ring.HighHz = audioMaxHz
		}
		if ring.HighHz <= ring.LowHz {
			ring.HighHz = ring.LowHz * 2
		}
		if ring.Width < 0 || math.IsNaN(ring.Width) {
			ring.Width = 0
		}
		// 老版本用“衰减速度（百分比/秒）”，换成“缓降时长（秒）”：100% ÷ 每秒掉的百分比
		if ring.Fall <= 0 && ring.Decay > 0 && !math.IsNaN(ring.Decay) {
			ring.Fall = 100 / ring.Decay
		}
		ring.Decay = 0
		if math.IsNaN(ring.Fall) || ring.Fall < 0 {
			ring.Fall = 0
		}
		if ring.Fall > 60 {
			ring.Fall = 60
		}
		if math.IsNaN(ring.Radius) {
			ring.Radius = 0
		}
		if math.IsNaN(ring.Height) || math.IsNaN(ring.Gain) {
			ring.Height = 0
			ring.Gain = 1
		}
		// 增益为 0 或负数会让音环完全不动，给一个合理下限；上限防止手滑输错把界面搞爆
		if ring.Gain < 0.01 {
			ring.Gain = 0.01
		}
		if ring.Gain > 100 {
			ring.Gain = 100
		}
		if ring.Display != AudioDisplayLine && ring.Display != AudioDisplayBar {
			ring.Display = AudioDisplayLine
		}
	}
}

// loadEditerConfig 读取配置文件，文件不存在或解析失败时返回默认配置
func loadEditerConfig(path string) *RotaenoEditerConfig {
	cfg := new(RotaenoEditerConfig)
	data, err := os.ReadFile(path)
	if err != nil {
		cfg.VideoConfig = defaultVideoConfig()
		return cfg
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		cfg.VideoConfig = defaultVideoConfig()
		return cfg
	}
	// 老配置里没有音量字段，Unmarshal 出来是 0，但 0 是合法的静音值，不能拿它当“没写过”。
	// 所以看原始 JSON 里有没有这两个键，没有就按默认的 100% 补上。
	if !bytes.Contains(data, []byte(`"volume"`)) {
		cfg.VideoConfig.VideoConfig.Volume = 1
	}
	if !bytes.Contains(data, []byte(`"videoVolume"`)) {
		cfg.VideoConfig.BackgroundConfig.VideoVolume = 1
	}
	// 老版本的配置文件里没有新增的配置项，这里补齐默认值
	if cfg.VideoConfig.GlobalConfig.Width == 0 && cfg.VideoConfig.GlobalConfig.Height == 0 {
		def := defaultVideoConfig()
		cfg.VideoConfig = def
	}
	if len(cfg.VideoConfig.AudioConfig.Rings) == 0 {
		cfg.VideoConfig.AudioConfig.Rings = defaultAudioRings()
	}
	normalizeVideoConfig(&cfg.VideoConfig)
	return cfg
}

// saveEditerConfig 把配置写入磁盘
func saveEditerConfig(path string, cfg *RotaenoEditerConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0644)
}

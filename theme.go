package main

// 本文件负责给界面挑一个能显示中文的字体。
//
// Fyne 自带的字体（Inter / NotoSans / DejaVu）里没有任何中文字形。
// 虽然 Fyne 2.6 会尝试从系统字体里做“按语言/按字符”的回退，但这一步依赖
// go-text 扫描系统字体目录，在部分机器上会失败（失败后就是满屏方块）。
// 为了让界面在任何机器上都能正常显示中文，这里主动从系统字体目录里加载一个
// 中文字体，并用一个包装过的主题把它设成界面的正文字体。
//
// 优先级：程序目录下手动放置的 font.ttf > 系统常见中文字体 > Fyne 默认字体。
// 想换字体的话，直接把一个 TrueType 字体改名为 font.ttf 放到 exe 旁边即可。
//
// 字体候选列表和系统字体目录是按平台区分的，放在 platform_*.go 里：
//   Windows：等线 / 黑体 / 微软雅黑 / 宋体 …
//   macOS：苹方 / 冬青黑体 / 宋体 / Arial Unicode …
//   Linux：思源黑体 / 文泉驿 …

import (
	"encoding/binary"
	"image/color"
	"os"
	"path/filepath"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

// 程序目录下用户自己放的字体名，按优先级排列（同名加 _bold 视为粗体）
var cjkLocalFontNames = []string{"font.ttf", "font.otf", "font.ttc", "font_bold.ttf", "font_bold.otf"}

// cjkTheme 在默认主题的基础上换掉文字字体
type cjkTheme struct {
	base fyne.Theme
	font fyne.Resource
	bold fyne.Resource
}

// Color 颜色完全沿用默认主题
func (t *cjkTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	return t.base.Color(name, variant)
}

// Icon 图标完全沿用默认主题
func (t *cjkTheme) Icon(name fyne.ThemeIconName) fyne.Resource {
	return t.base.Icon(name)
}

// Size 尺寸完全沿用默认主题
func (t *cjkTheme) Size(name fyne.ThemeSizeName) float32 {
	return t.base.Size(name)
}

// Font 正文和粗体使用加载到的中文字体；等宽与符号字体沿用默认主题
func (t *cjkTheme) Font(style fyne.TextStyle) fyne.Resource {
	if t.font != nil {
		if style.Bold && t.bold != nil {
			return t.bold
		}
		if !style.Monospace && !style.Symbol {
			return t.font
		}
	}
	return t.base.Font(style)
}

// loadFontFile 读取一个字体文件并包装成 Fyne 资源，读不到返回 nil。
// .ttc / .otc（字体集合）会被转成单个字体再交给 Fyne：Fyne 内部用 font.ParseTTF
// 解析主题字体，而集合文件不是合法单字体，直接给它就是一屏方块。
func loadFontFile(path string) fyne.Resource {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() < 1024 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if face := extractTTFFace(data); face != nil {
		data = face
	}
	return fyne.NewStaticResource(filepath.Base(path), data)
}

// extractTTFFace 从 .ttc（TrueType Collection）里取出第一个字体，重新拼成一个独立的 TTF。
// 不是集合文件时返回 nil，调用方继续用原始数据。
//
// TTC 的结构很简单：文件头是 "ttcf" + 版本 + 字体数量 + 每个字体的表目录偏移，
// 每个字体的表目录就是普通 TTF 的开头，只是里面记录的表偏移是相对整个文件头的。
// 所以“抽出一个字体”就是：把该字体的表目录原样搬出来，然后把用到的表数据依次追加到后面，
// 并把表目录里的偏移改成新位置。
func extractTTFFace(data []byte) []byte {
	if len(data) < 16 || string(data[0:4]) != "ttcf" {
		return nil
	}
	count := binary.BigEndian.Uint32(data[8:12])
	if count == 0 || len(data) < int(12+4*count) {
		return nil
	}
	faceOffset := int(binary.BigEndian.Uint32(data[12:16]))
	if faceOffset+12 > len(data) {
		return nil
	}
	numTables := int(binary.BigEndian.Uint16(data[faceOffset+4:]))
	if numTables == 0 || faceOffset+12+numTables*16 > len(data) {
		return nil
	}
	// 先算出每个表在新文件里的位置：表目录 12 + numTables*16 字节之后开始，按 4 字节对齐
	headerSize := 12 + numTables*16
	out := make([]byte, headerSize)
	copy(out[0:12], data[faceOffset:faceOffset+12])
	offset := headerSize
	for i := 0; i < numTables; i++ {
		record := faceOffset + 12 + i*16
		tag := data[record : record+4]
		tableOffset := int(binary.BigEndian.Uint32(data[record+8:]))
		length := int(binary.BigEndian.Uint32(data[record+12:]))
		if tableOffset+length > len(data) || length < 0 {
			return nil
		}
		// 表数据按 4 字节对齐
		for offset%4 != 0 {
			out = append(out, 0)
			offset++
		}
		newOffset := offset
		out = append(out, data[tableOffset:tableOffset+length]...)
		offset += length
		copy(out[record-faceOffset:record-faceOffset+4], tag)
		binary.BigEndian.PutUint32(out[record-faceOffset+4:], binary.BigEndian.Uint32(data[record+4:]))
		binary.BigEndian.PutUint32(out[record-faceOffset+8:], uint32(newOffset))
		binary.BigEndian.PutUint32(out[record-faceOffset+12:], uint32(length))
	}
	return out
}

// newCJKTheme 创建界面主题，尽量换上一个能显示中文的字体。
// 返回的主题可以直接交给 app.Settings().SetTheme 使用；
// found 为 false 表示一个中文字体都没找到，界面上的中文会显示成方块。
func newCJKTheme(log *Log) (fyne.Theme, bool) {
	base := theme.DefaultTheme()
	result := &cjkTheme{base: base}

	// 1. 程序目录 / 工作目录下用户自己放的字体优先
	searchDirs := []string{exeDir()}
	if workDir, err := os.Getwd(); err == nil {
		searchDirs = append(searchDirs, workDir)
	}
	for _, dir := range searchDirs {
		for _, name := range cjkLocalFontNames {
			font := loadFontFile(filepath.Join(dir, name))
			if font == nil {
				continue
			}
			result.font = font
			boldName := strings.Replace(name, filepath.Ext(name), "_bold"+filepath.Ext(name), 1)
			result.bold = loadFontFile(filepath.Join(dir, boldName))
			log.Info("界面字体使用程序目录下的 %s", name)
			return result, true
		}
	}

	// 2. 系统字体目录 + 用户自己安装的字体目录（具体目录按平台而定）
	for _, fontDir := range systemFontDirs() {
		if info, err := os.Stat(fontDir); err != nil || !info.IsDir() {
			continue
		}
		for _, name := range cjkFontCandidates {
			path := filepath.Join(fontDir, name)
			font := loadFontFile(path)
			if font == nil {
				continue
			}
			result.font = font
			if boldName, ok := cjkBoldFontCandidates[name]; ok {
				result.bold = loadFontFile(filepath.Join(fontDir, boldName))
			}
			log.Info("界面字体使用系统字体 %s", path)
			return result, true
		}
	}

	// 3. 找不到就退回默认主题，界面上的中文会显示成方块
	log.Warn("没有找到可用的中文字体，界面中文可能显示为方块；可以把 font.ttf 放到程序目录下解决")
	return result, false
}

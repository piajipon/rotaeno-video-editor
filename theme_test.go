package main

// 本文件验证界面字体的加载与 .ttc 字体集合的抽取。
//
// 背景：Fyne 内部用 github.com/go-text/typesetting/font.ParseTTF 解析主题字体，
// 而 .ttc（TrueType Collection）不是合法的单字体文件，直接交给它就是“collections not allowed”，
// 界面上中文全变方块。macOS 的中文字体（苹方、宋体、冬青黑体）几乎全是 .ttc，
// Windows 上常见的微软雅黑 msyh.ttc 也是集合，所以必须先把集合里的第一个字体抽出来。

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"fyne.io/fyne/v2/theme"
	gotetxt "github.com/go-text/typesetting/font"
)

// findTestTTC 找一个用来测试的 .ttc 字体，找不到就跳过（不是每台机器都有）
func findTestTTC(t *testing.T) string {
	t.Helper()
	candidates := []string{
		filepath.Join(os.Getenv("WINDIR"), "Fonts", "msyh.ttc"),
		filepath.Join(os.Getenv("WINDIR"), "Fonts", "simsun.ttc"),
		"/System/Library/Fonts/PingFang.ttc",
		"/System/Library/Fonts/Supplemental/Songti.ttc",
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return path
		}
	}
	t.Skip("这台机器上没有 .ttc 字体可用于测试")
	return ""
}

// TestExtractTTFFace 验证从字体集合里抽出来的数据是合法的单字体，并且能取到汉字字形
func TestExtractTTFFace(t *testing.T) {
	path := findTestTTC(t)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取字体失败: %s", err)
	}
	if _, err := gotetxt.ParseTTF(bytes.NewReader(original)); err == nil {
		t.Fatal("ParseTTF 不应该能直接解析 .ttc（如果能，说明这个文件其实不是集合）")
	}

	extracted := extractTTFFace(original)
	if extracted == nil {
		t.Fatal("没能从 .ttc 里抽出字体")
	}
	t.Logf("%s：%d 字节 -> 单字体 %d 字节", filepath.Base(path), len(original), len(extracted))

	face, err := gotetxt.ParseTTF(bytes.NewReader(extracted))
	if err != nil {
		t.Fatalf("抽出来的字体不是合法 TTF: %s", err)
	}
	for _, r := range []rune{'视', '频', '中', '文'} {
		if _, ok := face.NominalGlyph(r); !ok {
			t.Fatalf("抽出来的字体里没有汉字 %q 的字形", r)
		}
	}

	// 走真实加载路径：加载 .ttc 时应该自动完成抽取，拿到的资源大小和抽取结果一致
	resource := loadFontFile(path)
	if resource == nil {
		t.Fatal("loadFontFile 没能加载 .ttc")
	}
	if len(resource.Content()) != len(extracted) {
		t.Fatalf("loadFontFile 没有把 .ttc 转成单字体：%d != %d", len(resource.Content()), len(extracted))
	}
}

// TestExtractTTFFaceIgnoresPlainFont 普通字体文件不应该被当成集合处理
func TestExtractTTFFaceIgnoresPlainFont(t *testing.T) {
	deng := filepath.Join(os.Getenv("WINDIR"), "Fonts", "Deng.ttf")
	data, err := os.ReadFile(deng)
	if err != nil {
		t.Skip("这台机器上没有 Deng.ttf")
	}
	if extractTTFFace(data) != nil {
		t.Fatal("普通 .ttf 不应该被当成字体集合")
	}
	if resource := loadFontFile(deng); resource == nil || len(resource.Content()) != len(data) {
		t.Fatal("普通 .ttf 应该原样返回")
	}
	var _ = theme.DefaultTextFont
}

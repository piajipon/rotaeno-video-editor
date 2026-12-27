//go:build !android

package main

import (
	"errors"

	"fyne.io/fyne/v2"
)

// renameContentURI 只有 Android 的 content:// 文档需要 / 支持改名；
// 桌面和 iOS 走文件路径，不会调用到这里。
func renameContentURI(win fyne.Window, uri, newName string) (string, error) {
	return "", errors.New("仅 Android 支持重命名 content URI")
}

// contentDisplayName 只有 Android 的 content:// 文档需要查询显示名。
func contentDisplayName(win fyne.Window, uri string) (string, error) {
	return "", errors.New("仅 Android 支持查询 content URI 的文件名")
}

//go:build !android && !ios

package main

// mobileMedia 表示当前构建是不是手机端（Android / iOS）。
// 桌面上是 false：所有媒体处理仍走原来的 ffmpeg 命令行（exec），一行没动。
const mobileMedia = false

//go:build !android && !ios

package main

// 桌面上 mobileMedia 恒为 false，这些“手机端实现”的桩只是为了桌面编译能过
// （Go 不会因为没有走到的分支就把它们当成没用到）。真的调用到了说明分流写错了。

import (
	"errors"
	"image"
)

type mobileFrameReader struct{}

func (r *mobileFrameReader) frame(index int) *image.RGBA { return nil }
func (r *mobileFrameReader) close()                      {}

type mobileVideoEncoder struct{}

func (m *mobileVideoEncoder) writeFrame(img *image.RGBA) error {
	return errors.New("仅手机端可用")
}
func (m *mobileVideoEncoder) close(success bool) error { return errors.New("仅手机端可用") }

func mobileProbeVideo(path string) (videoMeta, error) {
	return videoMeta{}, errors.New("仅手机端可用")
}
func mobileProbePacketTimes(path string, nbFrames int) ([]float64, int, bool) {
	return nil, 0, false
}
func mobileReadOnlyTimes(path string, nbFrames int) []float64 { return nil }
func mobileDecodeRawFrameAt(path string, time float64) (*image.RGBA, error) {
	return nil, errors.New("仅手机端可用")
}
func mobileNewFrameReader(path string, width, height int, filter string, seekTime float64, rotate int) (*frameReader, error) {
	return nil, errors.New("仅手机端可用")
}
func mobileGetImageByFrame(m *RotaenoVideoManager, frame int) (*image.RGBA, error) {
	return nil, errors.New("仅手机端可用")
}
func mobileDecodeAudioSamples(m *RotaenoVideoManager) []int16 { return nil }
func (m *RotaenoVideoManager) mobileReadDegrees()             {}
func (m *RotaenoVideoManager) mobileReadFrameTimestamps()     {}
func newMobileVideoEncoder(width, height int, fps float64, audioPath, outputPath string, frameEdges []float64) (*videoEncoder, error) {
	return nil, errors.New("仅手机端可用")
}
func (m *RotaenoVideoManager) mobileBuildOutputAudio(tempDir string, mainVolume, bgVolume, offset float64, fromBg bool, duration, fromTime float64, bgPath string, bgHasAudio bool) (string, error) {
	return "", errors.New("仅手机端可用")
}
func mobileExtractAudio(input, tempDir string) (string, error) {
	return "", errors.New("仅手机端可用")
}

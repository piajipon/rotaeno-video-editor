package main

// 本文件负责把已经编码好的 MP4 里「视频轨每一帧的时间」改写成原视频的真实时间。
//
// 为什么需要它：ffmpeg 从标准输入读原始画面（-f rawvideo）时，所有帧都是等间隔的，
// 没有任何办法给单独一帧指定时间戳；而可变帧率视频的帧间隔本来就不相等。
// 常见做法是把相邻帧重复写进输出、凑一个很细的固定帧率栅格，但那样每帧的时间
// 只能落在栅格刻度上，跟原视频对不齐（长时间累积还会明显偏快或偏慢）。
//
// 这里换一种做法：每一帧只编码一次，编码完成后再直接改写 MP4 里的时间表（stts），
// 让第 i 个采样点的显示时间严格等于原视频第 i 帧的时间。因为编码时加了 -bf 0，
// 解码顺序与显示顺序一致，所以不需要再处理 ctts 之类的重排偏移。

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
)

// mp4Box 是 MP4 里的一个盒子（box/atom）
type mp4Box struct {
	typ     string
	payload []byte
	// 容器盒子才会解析出子盒子；为 nil 表示负载是原始数据
	children []*mp4Box
}

// 需要继续往下解析的容器盒子
var mp4ContainerTypes = map[string]bool{
	"moov": true,
	"trak": true,
	"mdia": true,
	"minf": true,
	"stbl": true,
}

// parseMP4Boxes 把一段字节解析成盒子列表，遇到不认识的盒子就原样保留负载
func parseMP4Boxes(data []byte) []*mp4Box {
	boxes := make([]*mp4Box, 0, 8)
	for len(data) >= 8 {
		size := int(binary.BigEndian.Uint32(data[0:4]))
		typ := string(data[4:8])
		header := 8
		if size == 1 {
			// size 为 1 表示后面跟 64 位长度
			if len(data) < 16 {
				break
			}
			size = int(binary.BigEndian.Uint64(data[8:16]))
			header = 16
		}
		if size < header || size > len(data) {
			break
		}
		box := &mp4Box{typ: typ, payload: data[header:size]}
		if mp4ContainerTypes[typ] {
			box.children = parseMP4Boxes(box.payload)
		}
		boxes = append(boxes, box)
		data = data[size:]
	}
	return boxes
}

// bytes 返回这个盒子序列化后的字节。容器盒子会重新拼接子盒子并更新长度，
// 所以改过内部结构后直接序列化就能得到正确的结果。
func (b *mp4Box) bytes() []byte {
	payload := b.payload
	if b.children != nil {
		buffer := &bytes.Buffer{}
		for _, child := range b.children {
			buffer.Write(child.bytes())
		}
		payload = buffer.Bytes()
	}
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(8+len(payload)))
	copy(out[4:8], b.typ)
	copy(out[8:], payload)
	return out
}

// findChild 在子盒子里找指定类型的第一个
func findChild(box *mp4Box, typ string) *mp4Box {
	if box == nil {
		return nil
	}
	for _, child := range box.children {
		if child.typ == typ {
			return child
		}
	}
	return nil
}

// removeChild 去掉指定类型的子盒子（用于丢掉会干扰时间戳的编辑列表）
func removeChild(box *mp4Box, typ string) bool {
	if box == nil {
		return false
	}
	kept := box.children[:0]
	removed := false
	for _, child := range box.children {
		if child.typ == typ {
			removed = true
			continue
		}
		kept = append(kept, child)
	}
	box.children = kept
	return removed
}

// mdhdTimescale 取媒体头里的时间基（每秒多少个刻度）
func mdhdTimescale(box *mp4Box) float64 {
	if box == nil || len(box.payload) < 20 {
		return 0
	}
	if box.payload[0] == 1 {
		return float64(binary.BigEndian.Uint32(box.payload[20:24]))
	}
	return float64(binary.BigEndian.Uint32(box.payload[12:16]))
}

// writeDuration 把时长（秒）写回 mdhd / tkhd / mvhd 的 duration 字段。
// 注意：mdhd 用的是媒体自己的时间基，tkhd / mvhd 用的是影片的时间基。
func writeDuration(box *mp4Box, seconds, timescale float64) {
	if box == nil || timescale <= 0 {
		return
	}
	value := uint64(math.Round(seconds * timescale))
	version := box.payload[0]
	switch box.typ {
	case "mdhd":
		if version == 1 {
			binary.BigEndian.PutUint64(box.payload[24:32], value)
		} else {
			binary.BigEndian.PutUint32(box.payload[16:20], uint32(minUint64(value, math.MaxUint32)))
		}
	case "tkhd":
		if version == 1 {
			binary.BigEndian.PutUint64(box.payload[28:36], value)
		} else {
			binary.BigEndian.PutUint32(box.payload[20:24], uint32(minUint64(value, math.MaxUint32)))
		}
	case "mvhd":
		if version == 1 {
			binary.BigEndian.PutUint64(box.payload[24:32], value)
		} else {
			binary.BigEndian.PutUint32(box.payload[16:20], uint32(minUint64(value, math.MaxUint32)))
		}
	}
}

// minUint64 取较小的值（用于把超长时间截断到 32 位字段能放下的范围）
func minUint64(a uint64, b uint64) uint64 {
	if a < b {
		return a
	}
	return b
}

// buildStts 按每一帧的时长生成 stts 盒子负载（相同数值做游程编码）
func buildStts(deltas []uint32) []byte {
	type run struct {
		count uint32
		delta uint32
	}
	runs := make([]run, 0, len(deltas))
	for _, delta := range deltas {
		if len(runs) > 0 && runs[len(runs)-1].delta == delta {
			runs[len(runs)-1].count++
			continue
		}
		runs = append(runs, run{count: 1, delta: delta})
	}
	payload := make([]byte, 8+len(runs)*8)
	binary.BigEndian.PutUint32(payload[4:8], uint32(len(runs)))
	for index, item := range runs {
		offset := 8 + index*8
		binary.BigEndian.PutUint32(payload[offset:], item.count)
		binary.BigEndian.PutUint32(payload[offset+4:], item.delta)
	}
	return payload
}

// shiftChunkOffsets 把 stco / co64 里指向 moov 之后的块偏移整体平移 delta 字节，
// 这样即使 moov 变大（改写时间表后变长）也不会影响数据位置。
// moov 在文件最后时（没有 faststart）所有块偏移都小于 moovStart，什么都不用改。
func shiftChunkOffsets(stbl *mp4Box, moovEnd int64, delta int64) {
	if stbl == nil || delta == 0 {
		return
	}
	for _, typ := range []string{"stco", "co64"} {
		box := findChild(stbl, typ)
		if box == nil || len(box.payload) < 8 {
			continue
		}
		count := int(binary.BigEndian.Uint32(box.payload[4:8]))
		for i := 0; i < count; i++ {
			offset := 8 + i*4
			if typ == "co64" {
				offset = 8 + i*8
				if offset+8 > len(box.payload) {
					break
				}
				value := int64(binary.BigEndian.Uint64(box.payload[offset:]))
				if value >= moovEnd {
					binary.BigEndian.PutUint64(box.payload[offset:], uint64(value+delta))
				}
				continue
			}
			if offset+4 > len(box.payload) {
				break
			}
			value := int64(binary.BigEndian.Uint32(box.payload[offset:]))
			if value >= moovEnd {
				binary.BigEndian.PutUint32(box.payload[offset:], uint32(value+delta))
			}
		}
	}
}

// patchMP4VideoTimes 改写 MP4 里视频轨每一帧的时长，让每帧的显示时间等于 edges 里的时间。
// edges 是每一帧的开始时间再加上最后一帧的结束时间（长度 = 帧数 + 1，单位秒，第一帧为 0）。
func patchMP4VideoTimes(path string, edges []float64) error {
	if len(edges) < 2 {
		return errors.New("没有可用的帧时间")
	}

	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}

	// 1. 扫描顶层盒子，找到 moov 的位置
	var moovStart, moovSize int64 = -1, 0
	for offset := int64(0); offset < info.Size(); {
		header := make([]byte, 16)
		if _, err := file.ReadAt(header, offset); err != nil {
			return fmt.Errorf("读取 MP4 顶层结构失败: %w", err)
		}
		size := int64(binary.BigEndian.Uint32(header[0:4]))
		typ := string(header[4:8])
		if size == 1 {
			size = int64(binary.BigEndian.Uint64(header[8:16]))
		}
		if size < 8 {
			return errors.New("MP4 结构异常：盒子长度非法")
		}
		if typ == "moov" {
			moovStart, moovSize = offset, size
			break
		}
		offset += size
	}
	if moovStart < 0 {
		return errors.New("MP4 里没有找到 moov")
	}
	moovData := make([]byte, moovSize)
	if _, err := file.ReadAt(moovData, moovStart); err != nil {
		return fmt.Errorf("读取 moov 失败: %w", err)
	}

	// 2. 解析 moov，找到视频轨
	children := parseMP4Boxes(moovData[8:])
	moov := &mp4Box{typ: "moov", children: children}
	mvhd := findChild(moov, "mvhd")
	var videoTrak *mp4Box
	for _, trak := range moov.children {
		if trak.typ != "trak" {
			continue
		}
		mdia := findChild(trak, "mdia")
		hdlr := findChild(mdia, "hdlr")
		if hdlr != nil && len(hdlr.payload) >= 12 && string(hdlr.payload[8:12]) == "vide" {
			videoTrak = trak
			break
		}
	}
	if videoTrak == nil {
		return errors.New("MP4 里没有找到视频轨")
	}
	mdia := findChild(videoTrak, "mdia")
	mdhd := findChild(mdia, "mdhd")
	stbl := findChild(findChild(mdia, "minf"), "stbl")
	stts := findChild(stbl, "stts")
	if mdhd == nil || stbl == nil || stts == nil {
		return errors.New("视频轨缺少时间表")
	}
	// 编辑列表会把整条轨道的显示时间整体平移，改写完时间表后它只会帮倒忙
	removeChild(videoTrak, "edts")

	// 3. 按 edges 算出每一帧的整数时长（累计取整，保证不会逐帧漂移）
	timescale := mdhdTimescale(mdhd)
	if timescale <= 0 {
		return errors.New("视频轨时间基非法")
	}
	deltas := make([]uint32, 0, len(edges)-1)
	previous := int64(0)
	for i := 0; i+1 < len(edges); i++ {
		tick := int64(math.Round(edges[i+1] * timescale))
		delta := tick - previous
		if delta < 1 {
			delta = 1
		}
		deltas = append(deltas, uint32(delta))
		previous += delta
	}
	// 时间表（stts）的条目数必须和实际样本数（stsz）一致，否则播放器算帧时间会整体错位。
	// 正常情况下两者相等；万一解码出的帧比时间列表少（容器里多了被丢掉的帧），
	// 这里按真实样本数截断，宁可少写一个结尾时长，也不能让整个文件的时间基乱掉。
	if stsz := findChild(stbl, "stsz"); stsz != nil && len(stsz.payload) >= 12 {
		if samples := int(binary.BigEndian.Uint32(stsz.payload[8:12])); samples > 0 && samples < len(deltas) {
			deltas = deltas[:samples]
			previous = 0
			for _, delta := range deltas {
				previous += int64(delta)
			}
		}
	}
	stts.payload = buildStts(deltas)

	// 编码时用的是 -bf 0，理论上不会有 ctts；万一有就丢掉，让显示时间完全由 stts 决定
	removeChild(stbl, "ctts")

	// 4. 同步各处的时长字段
	duration := float64(previous) / timescale
	writeDuration(mdhd, duration, timescale)
	writeDuration(findChild(videoTrak, "tkhd"), duration, movieTimescale(mvhd))
	if mvhd != nil && movieTimescale(mvhd) > 0 {
		// 影片总时长取各轨道里最长的那个
		existing := float64(binary.BigEndian.Uint32(mvhd.payload[16:20])) / movieTimescale(mvhd)
		if duration > existing {
			writeDuration(mvhd, duration, movieTimescale(mvhd))
		}
	}

	// 5. 重新序列化 moov，并把文件写成「moov 之前的字节 + 新 moov + moov 之后的字节」
	newMoov := moov.bytes()
	delta := int64(len(newMoov)) - moovSize
	moovEnd := moovStart + moovSize
	for _, trak := range moov.children {
		if trak.typ == "trak" {
			stbl := findChild(findChild(findChild(trak, "mdia"), "minf"), "stbl")
			shiftChunkOffsets(stbl, moovEnd, delta)
		}
	}
	// 偏移平移会改动 moov 内部字节，所以要在平移之后重新序列化一次
	newMoov = moov.bytes()

	tempPath := path + ".pts"
	out, err := os.Create(tempPath)
	if err != nil {
		return err
	}
	writeErr := func() error {
		if _, err := io.CopyN(out, file, moovStart); err != nil {
			return err
		}
		if _, err := out.Write(newMoov); err != nil {
			return err
		}
		if _, err := file.Seek(moovEnd, io.SeekStart); err != nil {
			return err
		}
		_, err := io.Copy(out, file)
		return err
	}()
	if closeErr := out.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		os.Remove(tempPath)
		return writeErr
	}
	// Windows 下不能替换还开着的文件，改名之前必须先关掉原文件
	file.Close()
	if err := os.Rename(tempPath, path); err != nil {
		os.Remove(tempPath)
		return err
	}
	return nil
}

// movieTimescale 取影片头里的时间基
func movieTimescale(mvhd *mp4Box) float64 {
	if mvhd == nil || len(mvhd.payload) < 20 {
		return 0
	}
	if mvhd.payload[0] == 1 {
		return float64(binary.BigEndian.Uint32(mvhd.payload[20:24]))
	}
	return float64(binary.BigEndian.Uint32(mvhd.payload[12:16]))
}

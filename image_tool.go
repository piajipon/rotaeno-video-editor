package main

// 本文件是图像处理的辅助代码：
// 1. 颜色与图像类型的转换、画布创建；
// 2. 双线性插值采样；
// 3. 基于 draw2d 的矢量绘制辅助（圆环、折线、多边形）；
// 4. 从画面四角的色块解出该帧的旋转角度。
//
// 画线、画圆这类元素用 draw2d 的矢量光栅器，
// 相比“逐像素判断距离”的做法，速度更快且边缘自带抗锯齿。

import (
	"image"
	"image/color"
	"image/draw"
	"math"

	"github.com/llgcode/draw2d"
	"github.com/llgcode/draw2d/draw2dimg"
)

// convertToRGBA 把任意图像类型转换成 *image.RGBA
func convertToRGBA(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba
	}
	rgba := image.NewRGBA(img.Bounds())
	draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
	return rgba
}

// newCanvas 创建一张指定尺寸的全黑不透明画布。
// 之所以固定为不透明，是因为最终输出的 MP4 没有透明通道，
// 半透明图层必须先合成到不透明底色上才能得到正确的颜色。
func newCanvas(width, height int) *image.RGBA {
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := 0; i < len(canvas.Pix); i += 4 {
		canvas.Pix[i+3] = 255
	}
	return canvas
}

// fillCanvas 用指定颜色铺满画布
func fillCanvas(canvas *image.RGBA, c color.RGBA) {
	for i := 0; i < len(canvas.Pix); i += 4 {
		canvas.Pix[i] = c.R
		canvas.Pix[i+1] = c.G
		canvas.Pix[i+2] = c.B
		canvas.Pix[i+3] = c.A
	}
}

// clampByte 把浮点颜色值限制到 0~255 并四舍五入，避免浮点误差造成溢出
func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}

// bilinearSample 在浮点坐标处做双线性插值采样，越界返回全透明
func bilinearSample(img *image.RGBA, x, y float64) color.RGBA {
	bounds := img.Bounds()
	width := bounds.Dx()
	height := bounds.Dy()
	if x < 0 || y < 0 || x >= float64(width-1) || y >= float64(height-1) {
		return color.RGBA{}
	}
	x0 := int(math.Floor(x))
	y0 := int(math.Floor(y))
	fx := x - float64(x0)
	fy := y - float64(y0)
	base := y0*img.Stride + x0*4
	next := base + img.Stride
	w00 := (1 - fx) * (1 - fy)
	w10 := fx * (1 - fy)
	w01 := (1 - fx) * fy
	w11 := fx * fy
	return color.RGBA{
		R: clampByte(float64(img.Pix[base])*w00 + float64(img.Pix[base+4])*w10 +
			float64(img.Pix[next])*w01 + float64(img.Pix[next+4])*w11),
		G: clampByte(float64(img.Pix[base+1])*w00 + float64(img.Pix[base+5])*w10 +
			float64(img.Pix[next+1])*w01 + float64(img.Pix[next+5])*w11),
		B: clampByte(float64(img.Pix[base+2])*w00 + float64(img.Pix[base+6])*w10 +
			float64(img.Pix[next+2])*w01 + float64(img.Pix[next+6])*w11),
		A: clampByte(float64(img.Pix[base+3])*w00 + float64(img.Pix[base+7])*w10 +
			float64(img.Pix[next+3])*w01 + float64(img.Pix[next+7])*w11),
	}
}

// newGraphicContext 为画布创建一个 draw2d 绘制上下文，并设置好常用的抗锯齿参数
func newGraphicContext(canvas *image.RGBA) *draw2dimg.GraphicContext {
	gc := draw2dimg.NewGraphicContext(canvas)
	gc.SetLineCap(draw2d.RoundCap)
	gc.SetLineJoin(draw2d.RoundJoin)
	gc.SetFillRule(draw2d.FillRuleWinding)
	return gc
}

// strokeCircle 绘制一个抗锯齿的圆环（描边，不填充）。
// 分段数按周长自动决定，保证大半径时也足够圆滑。
func strokeCircle(gc *draw2dimg.GraphicContext, cx, cy, radius, width float64, c Color) {
	if radius <= 0 || width <= 0 || c.A == 0 {
		return
	}
	gc.SetStrokeColor(c.premultipliedRGBA())
	gc.SetLineWidth(width)
	segments := int(radius*math.Pi*2/4) + 32
	if segments > 2048 {
		segments = 2048
	}
	step := math.Pi * 2 / float64(segments)
	angle := 0.0
	for i := 0; i <= segments; i++ {
		x := cx + radius*math.Cos(angle)
		y := cy + radius*math.Sin(angle)
		if i == 0 {
			gc.MoveTo(x, y)
		} else {
			gc.LineTo(x, y)
		}
		angle += step
	}
	gc.Stroke()
}

// fillPolygon 用指定颜色填充一个多边形（顶点首尾会自动闭合）
func fillPolygon(gc *draw2dimg.GraphicContext, points [][2]float64, c Color) {
	if len(points) < 3 || c.A == 0 {
		return
	}
	gc.SetFillColor(c.premultipliedRGBA())
	gc.MoveTo(points[0][0], points[0][1])
	for i := 1; i < len(points); i++ {
		gc.LineTo(points[i][0], points[i][1])
	}
	gc.Close()
	gc.Fill()
}

// strokeSmoothPolyline 绘制一条把拐角磨圆的折线（只用于旋转轨迹）。
// 做法是标准的“二次贝塞尔平滑”：以每个顶点作为控制点、以相邻两点的中点作为曲线端点，
// 这样拐角处不会有生硬的折角，整体仍然贴着原来的轨迹走。
func strokeSmoothPolyline(gc *draw2dimg.GraphicContext, points [][2]float64, width float64, c Color) {
	count := len(points)
	if count < 2 || width <= 0 || c.A == 0 {
		return
	}
	gc.SetStrokeColor(c.premultipliedRGBA())
	gc.SetLineWidth(width)
	midX := func(a, b [2]float64) float64 { return (a[0] + b[0]) / 2 }
	midY := func(a, b [2]float64) float64 { return (a[1] + b[1]) / 2 }

	if count == 2 {
		gc.MoveTo(points[0][0], points[0][1])
		gc.LineTo(points[1][0], points[1][1])
		gc.Stroke()
		return
	}
	gc.MoveTo(points[0][0], points[0][1])
	for i := 1; i < count-1; i++ {
		point := points[i]
		next := points[i+1]
		gc.QuadCurveTo(point[0], point[1], midX(point, next), midY(point, next))
	}
	gc.LineTo(points[count-1][0], points[count-1][1])
	gc.Stroke()
}

// getDegreeFromBuffer 从原始的 RGB24 数据里读取四个角落的色块并解析旋转角度。
// buffer 是四个角拼成的小图（左上、右上、左下、右下各一块），width/height 是小图尺寸。
func getDegreeFromBuffer(buffer []byte, width, height, bit int) float64 {
	line := width * bit
	poses := [4]int{4*line + 4*bit, 6*line - 5*bit, (height-5)*line + 4*bit, (height-4)*line - 5*bit}
	degree := 0.0
	addition := 2048.0
	for _, pose := range poses {
		if buffer[pose] > 128 {
			degree += addition
		}
		addition /= 2
		if buffer[pose+1] > 128 {
			degree += addition
		}
		addition /= 2
		if buffer[pose+2] > 128 {
			degree += addition
		}
		addition /= 2
	}
	return degree / 4096 * 2 * math.Pi
}

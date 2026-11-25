//go:build ignore

package main

import (
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

const (
	size   = 1024
	ssaa   = 2
	canvas = size * ssaa
)

type vec2 struct{ x, y float64 }

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func smoothstep(edge0, edge1, x float64) float64 {
	t := clamp01((x - edge0) / (edge1 - edge0))
	return t * t * (3 - 2*t)
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

func blend(dst, src color.NRGBA, alpha float64) color.NRGBA {
	a := clamp01(alpha) * (float64(src.A) / 255.0)
	if a <= 0 {
		return dst
	}
	da := float64(dst.A) / 255.0
	outA := a + da*(1-a)
	if outA <= 0 {
		return color.NRGBA{}
	}
	r := (float64(src.R)*a + float64(dst.R)*da*(1-a)) / outA
	g := (float64(src.G)*a + float64(dst.G)*da*(1-a)) / outA
	b := (float64(src.B)*a + float64(dst.B)*da*(1-a)) / outA
	return color.NRGBA{
		R: uint8(clamp01(r/255.0)*255.0 + 0.5),
		G: uint8(clamp01(g/255.0)*255.0 + 0.5),
		B: uint8(clamp01(b/255.0)*255.0 + 0.5),
		A: uint8(clamp01(outA)*255.0 + 0.5),
	}
}

func sdRoundedBox(p, b vec2, r float64) float64 {
	q := vec2{math.Abs(p.x) - b.x + r, math.Abs(p.y) - b.y + r}
	mx := math.Max(q.x, q.y)
	lenOut := math.Hypot(math.Max(q.x, 0), math.Max(q.y, 0))
	return math.Min(mx, 0) + lenOut - r
}

func sdHexagon(p vec2, r float64) float64 {
	// 平顶/尖顶六边形 SDF（尖顶朝上，蜂巢感更强）
	const kx = -0.866025404
	const ky = 0.5
	const kz = 0.577350269
	px := math.Abs(p.x)
	py := math.Abs(p.y)
	dot := kx*px + ky*py
	if dot < 0 {
		px -= 2.0 * dot * kx
		py -= 2.0 * dot * ky
	}
	px -= clamp(px, -kz*r, kz*r)
	py -= r
	d := math.Hypot(px, py)
	if py < 0 {
		return -d
	}
	return d
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func sdSegment(p, a, b vec2) float64 {
	pa := vec2{p.x - a.x, p.y - a.y}
	ba := vec2{b.x - a.x, b.y - a.y}
	denom := ba.x*ba.x + ba.y*ba.y
	if denom == 0 {
		return math.Hypot(pa.x, pa.y)
	}
	h := clamp01((pa.x*ba.x + pa.y*ba.y) / denom)
	return math.Hypot(pa.x-ba.x*h, pa.y-ba.y*h)
}

func samplePixel(x, y float64) color.NRGBA {
	// 归一化到 [-0.5, 0.5]
	nx := (x + 0.5) / float64(canvas)
	ny := (y + 0.5) / float64(canvas)
	p := vec2{nx - 0.5, ny - 0.5}

	// macOS 图标圆角矩形主体（留出约 9.5% 边距契合 Apple Icon Grid）
	boxHalf := vec2{0.405, 0.405}
	boxR := 0.092
	dBox := sdRoundedBox(p, boxHalf, boxR)
	aa := 1.4 / float64(canvas)

	if dBox > aa {
		return color.NRGBA{}
	}
	mask := 1.0 - smoothstep(-aa, aa, dBox)

	// 深色渐变背景（顶部 #1B222D -> 底部 #0B0E14）+ 右上/居中微妙青绿光晕
	gradT := clamp01((ny - 0.1) / 0.8)
	bgR := lerp(26, 11, gradT)
	bgG := lerp(33, 14, gradT)
	bgB := lerp(44, 20, gradT)

	glowDist := math.Hypot(p.x*0.95, (p.y+0.04)*1.0)
	glow := math.Exp(-glowDist*glowDist*10.5) * 0.28
	bgR = lerp(bgR, 45, glow)
	bgG = lerp(bgG, 212, glow)
	bgB = lerp(bgB, 191, glow)

	col := color.NRGBA{
		R: uint8(clamp01(bgR/255.0)*255.0 + 0.5),
		G: uint8(clamp01(bgG/255.0)*255.0 + 0.5),
		B: uint8(clamp01(bgB/255.0)*255.0 + 0.5),
		A: 255,
	}

	// 内描边高光框
	innerRing := math.Abs(dBox+0.004) - 0.0025
	if innerRing < aa {
		alpha := (1.0 - smoothstep(-aa, aa, innerRing)) * 0.22
		col = blend(col, color.NRGBA{R: 148, G: 163, B: 184, A: 255}, alpha)
	}

	// 外围蜂巢六边形光晕 + 实线轮廓（#2DD4BF）
	dHex := sdHexagon(p, 0.248)
	if dHex < 0 {
		// 六边形内部略深沉的面板填充
		fillAlpha := (1.0 - smoothstep(-aa, aa, dHex)) * 0.35
		col = blend(col, color.NRGBA{R: 13, G: 31, B: 36, A: 255}, fillAlpha)
	}
	hexStroke := math.Abs(dHex) - 0.017
	if hexStroke < aa {
		alpha := 1.0 - smoothstep(-aa, aa, hexStroke)
		hexColor := color.NRGBA{
			R: uint8(lerp(45, 94, 1.0-gradT)),
			G: uint8(lerp(212, 234, 1.0-gradT)),
			B: uint8(lerp(191, 212, 1.0-gradT)),
			A: 255,
		}
		col = blend(col, hexColor, alpha)
	}

	// 内层点缀小六边形虚线/细环（增加蜂巢结构感）
	dInnerHex := sdHexagon(p, 0.195)
	innerHexStroke := math.Abs(dInnerHex) - 0.0032
	if innerHexStroke < aa {
		alpha := (1.0 - smoothstep(-aa, aa, innerHexStroke)) * 0.26
		col = blend(col, color.NRGBA{R: 45, G: 212, B: 191, A: 255}, alpha)
	}

	// 终端提示符 `>` + 下划线光标 `_`
	dTop := sdSegment(p, vec2{-0.095, -0.072}, vec2{-0.008, 0.0})
	dBot := sdSegment(p, vec2{-0.008, 0.0}, vec2{-0.095, 0.072})
	dChevron := math.Min(dTop, dBot) - 0.019
	if dChevron < aa {
		alpha := 1.0 - smoothstep(-aa, aa, dChevron)
		col = blend(col, color.NRGBA{R: 230, G: 237, B: 243, A: 255}, alpha)
	}

	dCursor := sdSegment(p, vec2{0.025, 0.068}, vec2{0.112, 0.068}) - 0.017
	if dCursor < aa {
		alpha := 1.0 - smoothstep(-aa, aa, dCursor)
		col = blend(col, color.NRGBA{R: 45, G: 212, B: 191, A: 255}, alpha)
	}

	col.A = uint8(clamp01(mask)*255.0 + 0.5)
	return col
}

func main() {
	out := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var rSum, gSum, bSum, aSum int
			for sy := 0; sy < ssaa; sy++ {
				for sx := 0; sx < ssaa; sx++ {
					c := samplePixel(float64(x*ssaa+sx), float64(y*ssaa+sy))
					rSum += int(c.R) * int(c.A)
					gSum += int(c.G) * int(c.A)
					bSum += int(c.B) * int(c.A)
					aSum += int(c.A)
				}
			}
			n := ssaa * ssaa
			avgA := aSum / n
			if avgA == 0 {
				continue
			}
			out.SetNRGBA(x, y, color.NRGBA{
				R: uint8(rSum / aSum),
				G: uint8(gSum / aSum),
				B: uint8(bSum / aSum),
				A: uint8(avgA),
			})
		}
	}

	target := filepath.Join("resources", "icon.png")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		panic(err)
	}
	f, err := os.Create(target)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if err := png.Encode(f, out); err != nil {
		panic(err)
	}
}

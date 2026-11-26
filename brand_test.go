package main

import "testing"

// 品牌标记必须是 MyGo SVG 能完整绘制的子集（无滤镜 / 图案 / 外链），
// 否则 App 内空态与 Dock 图标会出现不同形态。
func TestBrandMarkSVG(t *testing.T) {
	if brandMark == nil {
		t.Fatal("brandMark 未解析")
	}
	if w, h := brandMark.Size(); w != 512 || h != 512 {
		t.Fatalf("brandMark 尺寸 = %v x %v，期望 512 x 512", w, h)
	}
	if missing := brandMark.Unsupported(); len(missing) > 0 {
		t.Fatalf("品牌标记含 MyGo 不支持的 SVG 特性: %v", missing)
	}
}

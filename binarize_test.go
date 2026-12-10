package main

import (
	"image"
	"testing"
)

// Otsu 阈值在「严格双峰」输入上的退化回归。
//
// 已是 1bit 的 PDF、纯黑白扫描件只有 0 与 255 两级灰度：类间方差在 t=0
// 就取到最大值，而 binarizeFixed 用 v < t 判墨迹，t=0 等于「没有墨迹」，
// 整页会被刷成全白——表现为重排提取不到任何字符、导出空白页。
func TestOtsuBimodalKeepsInk(t *testing.T) {
	const w, h = 200, 120
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	// 画 10 行、每行 5 个 8×8 黑块（约 1.7% 墨迹，典型正文页比例）
	ink := 0
	for row := 0; row < 10; row++ {
		for col := 0; col < 5; col++ {
			x0, y0 := 10+col*35, 6+row*11
			for y := y0; y < y0+8; y++ {
				for x := x0; x < x0+8; x++ {
					g.Pix[y*w+x] = 0
					ink++
				}
			}
		}
	}
	c := DefaultConfig()
	c.BinarizeMethod = "otsu"
	c.InkGuard = true
	c.Normalize()
	out := applyBinarize(g, &c)
	black := 0
	for _, v := range out.Pix {
		if v == 0 {
			black++
		}
	}
	if black != ink {
		t.Fatalf("双峰输入二值化后黑像素 %d，期望 %d（全白说明阈值退化为 0）", black, ink)
	}
}

// 纯灰度扫描件（有中间灰度）不应被这次兜底改动影响：
// 阈值仍落在两峰之间，墨迹比例与人工阈值结果一致。
func TestOtsuGrayPageUnchanged(t *testing.T) {
	const w, h = 200, 120
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 235 // 纸白带噪
	}
	ink := 0
	for y := 10; y < 110; y++ {
		for x := 20; x < 180; x++ {
			if (x/6+y/6)%3 == 0 {
				g.Pix[y*w+x] = 40 // 墨迹不是纯黑
				ink++
			}
		}
	}
	c := DefaultConfig()
	c.BinarizeMethod = "otsu"
	c.InkGuard = false // 关掉保护，纯看 Otsu 阈值本身
	c.Normalize()
	out := applyBinarize(g, &c)
	black := 0
	for _, v := range out.Pix {
		if v == 0 {
			black++
		}
	}
	if black != ink {
		t.Fatalf("灰度页二值化后黑像素 %d，期望 %d", black, ink)
	}
}

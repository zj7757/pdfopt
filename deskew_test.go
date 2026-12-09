package main

import (
	"bytes"
	"image"
	"image/color"
	"math"
	"testing"
)

// textPage 生成模拟横排文字页：行距 44px、行高 9px、字块宽 14px。
// 行投影与列投影都有明显峰谷，用来验证投影锐度法能找回倾斜角。
func textPage() *image.Gray {
	const w, h = 900, 1200
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for y0 := 120; y0 < h-120; y0 += 44 {
		for x0 := 90; x0 < w-90; x0 += 22 {
			for yy := y0; yy < y0+9; yy++ {
				for xx := x0; xx < x0+14; xx++ {
					g.Pix[yy*w+xx] = 0
				}
			}
		}
	}
	return g
}

// verticalTextPage 生成模拟竖排文字页（繁体古籍常见），验证列投影同样有效。
func verticalTextPage() *image.Gray {
	const w, h = 1200, 900
	g := image.NewGray(image.Rect(0, 0, w, h))
	for i := range g.Pix {
		g.Pix[i] = 255
	}
	for x0 := 120; x0 < w-120; x0 += 44 {
		for y0 := 90; y0 < h-90; y0 += 22 {
			for xx := x0; xx < x0+9; xx++ {
				for yy := y0; yy < y0+14; yy++ {
					g.Pix[yy*w+xx] = 0
				}
			}
		}
	}
	return g
}

func toRGBAImage(g *image.Gray) *image.RGBA {
	b := g.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			v := g.Pix[y*g.Stride+x]
			out.SetRGBA(x, y, color.RGBA{R: v, G: v, B: v, A: 255})
		}
	}
	return out
}

// 检测角与制造倾斜所用的旋转角必须互为相反数；校正后再检测应回到 0° 附近。
func TestDetectSkewRecoversRotation(t *testing.T) {
	cases := []struct {
		name    string
		page    *image.Gray
		applied float64
		tol     float64
	}{
		{"横排+2.4°", textPage(), 2.4, 0.35},
		{"横排-1.8°", textPage(), -1.8, 0.35},
		{"横排+0.7°", textPage(), 0.7, 0.35},
		{"竖排-1.7°", verticalTextPage(), -1.7, 0.45},
	}
	cfg := DefaultConfig()
	cfg.Normalize()
	cfg.Binarize = false
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			skewed := rotateGray(tc.page, tc.applied, false, false)
			got, conf, samples := detectSkew(skewed, &cfg)
			t.Logf("施加 %+.2f° → 检测 %+.3f°（置信度 %.2f，采样 %d 点，画布 %dx%d）",
				tc.applied, got, conf, samples, skewed.Bounds().Dx(), skewed.Bounds().Dy())
			if samples < 1000 {
				t.Fatalf("采样点过少: %d", samples)
			}
			if math.Abs(got+tc.applied) > tc.tol {
				t.Fatalf("角度误差过大：期望 %+.3f°，实际 %+.3f°", -tc.applied, got)
			}
			corrected := rotateGray(skewed, got, false, false)
			again, _, _ := detectSkew(corrected, &cfg)
			if math.Abs(again) > 0.25 {
				t.Fatalf("校正后仍有明显倾斜: %+.3f°", again)
			}
		})
	}
}

// 角度为 0 时不应产生任何旋转（避免给每页引入无意义的重采样）。
func TestDetectSkewFlatPage(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Normalize()
	got, _, _ := detectSkew(textPage(), &cfg)
	if math.Abs(got) > 0.1 {
		t.Fatalf("未倾斜页面被误判为 %+.3f°", got)
	}
}

// 奇偶页角度分组：index 0 = PDF 第 1 页 = 奇数页。
func TestAngleForPage(t *testing.T) {
	c := DefaultConfig()
	c.DeskewAngle, c.DeskewAngleOdd, c.DeskewAngleEven = 9, 1, 2
	if c.angleForPage(0) != 9 || c.angleForPage(1) != 9 {
		t.Fatal("all 模式应统一使用 DeskewAngle")
	}
	c.DeskewPageMode = "oddEven"
	if c.angleForPage(0) != 1 || c.angleForPage(2) != 1 || c.angleForPage(1) != 2 {
		t.Fatal("oddEven 模式奇偶判定错误")
	}
}

// 关闭纠偏时，Render 的结果必须等同旧管线（prepareImage + 切边 + 适配），
// 保证加入新功能后原有成品逐像素不变。
func TestDeskewDisabledKeepsOldPipeline(t *testing.T) {
	src := toRGBAImage(textPage())
	cfg := DefaultConfig()
	cfg.Normalize()
	cfg.DeskewEnabled = false
	cfg.CropEnabled = true
	cfg.FitEnabled = true
	got := Process(&cfg, src, 0)

	want := prepareImage(&cfg, src)
	want = autoCrop(want, cfg.CropThreshold, cfg.CropPadding, cfg.CropMinPixels)
	want = fitCanvas(want, cfg.TargetW, cfg.TargetH)
	if !bytes.Equal(got.Pix, want.Pix) || got.Bounds() != want.Bounds() {
		t.Fatal("关闭纠偏时输出与旧管线不一致")
	}
}

// 预览 / 导出 / CLI / 自检共用 Render：同一输入必须得到完全相同的像素与角度。
func TestDeskewDeterminism(t *testing.T) {
	src := toRGBAImage(rotateGray(textPage(), 2.4, false, false))
	cfg := DefaultConfig()
	cfg.Normalize()
	cfg.DeskewEnabled = true
	cfg.DeskewMode = "autoManual"
	cfg.DeskewAngle = 0.15
	cfg.CropEnabled = false
	cfg.FitEnabled = false

	r1 := Render(&cfg, src, 0)
	r2 := Render(&cfg, src, 0)
	if !r1.Deskew.Applied {
		t.Fatal("倾斜页未被纠偏")
	}
	if r1.Deskew.Angle != r2.Deskew.Angle || !bytes.Equal(r1.Gray.Pix, r2.Gray.Pix) {
		t.Fatal("两次 Render 结果不一致")
	}
	if !bytes.Equal(r1.Gray.Pix, Process(&cfg, src, 0).Pix) {
		t.Fatal("Render 与 Process 像素不一致")
	}
	t.Logf("检测 %+.3f° + 手动 %+.3f° = 实际 %+.3f°，尺寸 %dx%d",
		r1.Deskew.Detected, r1.Deskew.Manual, r1.Deskew.Angle, r1.Width(), r1.Height())
}

// 真实闭环：开启纠偏后，写出的 PDF 内嵌图像与 Render 输出仍逐像素一致。
func TestVerifyConsistencyWithDeskew(t *testing.T) {
	src := toRGBAImage(rotateGray(textPage(), 2.4, false, false))
	cfg := DefaultConfig()
	cfg.Normalize()
	cfg.DeskewEnabled = true
	cfg.CropEnabled = false
	cfg.FitEnabled = false
	cfg.JPEGQuality = 100
	ok, detail, err := verifyConsistency(src, &cfg, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("一致性校验失败: %s", detail)
	}
	t.Log(detail)
}

// 封面直通 + DeskewCover：仍保持彩色，且旋转角度与常规页同一套求解逻辑。
func TestCoverDeskewKeepsColor(t *testing.T) {
	src := toRGBAImage(rotateGray(textPage(), 1.5, false, false))
	cfg := DefaultConfig()
	cfg.Normalize()
	cfg.DeskewEnabled = true
	cfg.DeskewCover = true
	cfg.CoverPassthrough = true
	cfg.FitEnabled = false
	r := Render(&cfg, src, 0)
	if !r.IsColor() {
		t.Fatal("封面直通页应保持彩色")
	}
	if !r.Deskew.Applied {
		t.Fatal("DeskewCover 打开后封面应被纠偏")
	}
	base := toRGBA(src)
	want := rotateColor(base, r.Deskew.Angle, false)
	if !bytes.Equal(r.Color.Pix, want.Pix) {
		t.Fatal("封面旋转结果与独立计算不一致")
	}
}

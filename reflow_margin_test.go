package main

import (
	"image"
	"testing"
)

// 重排的四边空白（页边距）专项测试。
//
// 语义：边距是「重排后版面」的留白，文字流只排在
// [padL, TargetW-padR] × [padT, TargetH-padB] 的可用区域内。
// 它与切边不重复：切边决定从扫描页取哪块内容，边距决定取来的内容怎么摆。

// marginTestConfig 在标准重排配置上开一块可测量的留白。
// 目标画布 600×400，边距 上40/下40/左50/右50，可用区 500×320。
func marginTestConfig() *Config {
	c := reflowTestConfig()
	c.TargetW, c.TargetH = 600, 400
	c.ReflowFontSize = 12
	c.ReflowIndentChars = 0
	c.ReflowMarginTop, c.ReflowMarginBottom = 40, 40
	c.ReflowMarginLeft, c.ReflowMarginRight = 50, 50
	c.Normalize()
	return c
}

// inkInRect 统计矩形内的黑像素数，用于判断某条留白是否真的空着。
func inkInRect(g *image.Gray, x0, y0, x1, y1 int) int {
	b := g.Bounds()
	n := 0
	for y := max(0, y0); y < min(y1, b.Dy()); y++ {
		for x := max(0, x0); x < min(x1, b.Dx()); x++ {
			if g.Pix[y*g.Stride+x] < 128 {
				n++
			}
		}
	}
	return n
}

// 边距是硬边界：四边留白区不得有任何墨迹，而留白内侧必须有内容。
func TestReflowMarginsLeaveBlankBorders(t *testing.T) {
	c := marginTestConfig()
	pages := RenderPages(c, image.Image(textPage()), 0)
	if len(pages) == 0 {
		t.Fatal("重排无输出")
	}
	padT, padB := c.ReflowMarginTop, c.ReflowMarginBottom
	padL, padR := c.ReflowMarginLeft, c.ReflowMarginRight
	for i, p := range pages {
		g := p.Gray
		w, h := g.Bounds().Dx(), g.Bounds().Dy()
		if w != c.TargetW || h != c.TargetH {
			t.Fatalf("第 %d 页尺寸 %dx%d，期望 %dx%d", i+1, w, h, c.TargetW, c.TargetH)
		}
		if n := inkInRect(g, 0, 0, w, padT); n != 0 {
			t.Fatalf("第 %d 页上边距内有 %d 个墨点", i+1, n)
		}
		if n := inkInRect(g, 0, h-padB, w, h); n != 0 {
			t.Fatalf("第 %d 页下边距内有 %d 个墨点", i+1, n)
		}
		if n := inkInRect(g, 0, 0, padL, h); n != 0 {
			t.Fatalf("第 %d 页左边距内有 %d 个墨点", i+1, n)
		}
		if n := inkInRect(g, w-padR, 0, w, h); n != 0 {
			t.Fatalf("第 %d 页右边距内有 %d 个墨点", i+1, n)
		}
		// 留白内侧必须有内容，否则「空着」可能只是整体没排上字
		if n := inkInRect(g, padL, padT, w-padR, h-padB); n == 0 {
			t.Fatalf("第 %d 页可用区域内没有任何内容", i+1)
		}
	}
}

// ReflowInfo 回传的边距必须是管线里真正用到的值（界面提示据此显示）。
func TestReflowInfoReportsMargins(t *testing.T) {
	c := marginTestConfig()
	pages := RenderPages(c, image.Image(textPage()), 0)
	if len(pages) == 0 {
		t.Fatal("重排无输出")
	}
	got := pages[0].Reflow
	if got.MarginTop != 40 || got.MarginBottom != 40 || got.MarginLeft != 50 || got.MarginRight != 50 {
		t.Fatalf("ReflowInfo 边距 = %d/%d/%d/%d，期望 40/40/50/50",
			got.MarginTop, got.MarginBottom, got.MarginLeft, got.MarginRight)
	}
}

// 边距吃掉可用区后，每页能放的字变少、页数变多，且输出确实变化。
func TestParamReflowMargins(t *testing.T) {
	base := marginTestConfig()
	base.ReflowMarginTop, base.ReflowMarginBottom = 0, 0
	base.ReflowMarginLeft, base.ReflowMarginRight = 0, 0
	a := RenderPages(base, image.Image(textPage()), 0)

	b := RenderPages(marginTestConfig(), image.Image(textPage()), 0)

	if len(a) == 0 || len(b) == 0 {
		t.Fatal("边距测试无输出")
	}
	if sigPages(a) == sigPages(b) {
		t.Fatal("边距 0→50/40 输出未变化")
	}
	if len(b) <= len(a) {
		t.Fatalf("边距增大应使页数增加，实际 %d→%d", len(a), len(b))
	}
}

// 左右边距决定每行字数：只加左右边距时，第一行墨迹起点应右移到 padL。
func TestReflowLeftMarginShiftsLineStart(t *testing.T) {
	base := marginTestConfig()
	base.ReflowMarginLeft, base.ReflowMarginRight = 0, 0
	a := RenderPages(base, image.Image(textPage()), 0)
	d := marginTestConfig()
	d.ReflowMarginTop, d.ReflowMarginBottom = 0, 0
	b := RenderPages(d, image.Image(textPage()), 0)
	if len(a) == 0 || len(b) == 0 {
		t.Fatal("左边距测试无输出")
	}
	ba, bb := inkBands(a[0].Gray), inkBands(b[0].Gray)
	if len(ba) == 0 || len(bb) == 0 {
		t.Fatal("输出页没有可测量的文字行")
	}
	if bb[0].x0-ba[0].x0 < 45 {
		t.Fatalf("左边距 50px 未生效：首行起点 %d→%d", ba[0].x0, bb[0].x0)
	}
}

// 上下边距决定每页行数：只加上下边距时，首行墨迹顶边应下移到 padT。
func TestReflowTopMarginShiftsFirstLine(t *testing.T) {
	base := marginTestConfig()
	base.ReflowMarginTop, base.ReflowMarginBottom = 0, 0
	a := RenderPages(base, image.Image(textPage()), 0)
	d := marginTestConfig()
	d.ReflowMarginLeft, d.ReflowMarginRight = 0, 0
	b := RenderPages(d, image.Image(textPage()), 0)
	if len(a) == 0 || len(b) == 0 {
		t.Fatal("上边距测试无输出")
	}
	ba, bb := inkBands(a[0].Gray), inkBands(b[0].Gray)
	if len(ba) == 0 || len(bb) == 0 {
		t.Fatal("输出页没有可测量的文字行")
	}
	if bb[0].y0 < 38 {
		t.Fatalf("上边距 40px 未生效：首行顶边 %d", bb[0].y0)
	}
}

// 极端边距（超过画布一半）必须被夹住：仍然有可用区域、有输出、不崩不卡死。
func TestReflowMarginsClamped(t *testing.T) {
	c := marginTestConfig()
	c.ReflowMarginTop, c.ReflowMarginBottom = 9999, 9999
	c.ReflowMarginLeft, c.ReflowMarginRight = 9999, 9999
	c.Normalize()
	if c.ReflowMarginLeft+c.ReflowMarginRight >= c.TargetW {
		t.Fatalf("左右边距未被夹住: %d+%d >= %d",
			c.ReflowMarginLeft, c.ReflowMarginRight, c.TargetW)
	}
	if c.ReflowMarginTop+c.ReflowMarginBottom >= c.TargetH {
		t.Fatalf("上下边距未被夹住: %d+%d >= %d",
			c.ReflowMarginTop, c.ReflowMarginBottom, c.TargetH)
	}
	pages := RenderPages(c, image.Image(textPage()), 0)
	if len(pages) == 0 {
		t.Fatal("边距被夹住后无输出")
	}
	if countBlack(pages[0].Gray) == 0 {
		t.Fatal("边距被夹住后首页全白")
	}
	// 负值按 0 处理（旧配置缺字段时也是 0，即贴边）
	n := marginTestConfig()
	n.ReflowMarginTop, n.ReflowMarginLeft = -100, -100
	n.Normalize()
	if n.ReflowMarginTop != 0 || n.ReflowMarginLeft != 0 {
		t.Fatalf("负边距应归零，得到 %d/%d", n.ReflowMarginTop, n.ReflowMarginLeft)
	}
}

// 默认配置自带留白：新开界面就应看到页边空白，而不是贴边满排。
func TestDefaultReflowMarginsNonZero(t *testing.T) {
	c := DefaultConfig()
	c.Normalize()
	if c.ReflowMarginTop <= 0 || c.ReflowMarginBottom <= 0 ||
		c.ReflowMarginLeft <= 0 || c.ReflowMarginRight <= 0 {
		t.Fatalf("默认重排边距不应为 0：%d/%d/%d/%d",
			c.ReflowMarginTop, c.ReflowMarginBottom, c.ReflowMarginLeft, c.ReflowMarginRight)
	}
	// 默认留白必须给正文留足可用宽度（≥ 画布 80%）
	if c.ReflowMarginLeft+c.ReflowMarginRight > c.TargetW/5 {
		t.Fatalf("默认左右留白过大: %d+%d / %d",
			c.ReflowMarginLeft, c.ReflowMarginRight, c.TargetW)
	}
}

// 旧配置（JSON 里没有边距字段）读进来是 0，行为与合并前逐像素一致。
func TestLegacyConfigKeepsZeroReflowMargins(t *testing.T) {
	c := Config{}
	if c.ReflowMarginTop != 0 || c.ReflowMarginBottom != 0 ||
		c.ReflowMarginLeft != 0 || c.ReflowMarginRight != 0 {
		t.Fatal("零值配置的边距应为 0")
	}
	c.Normalize()
	if c.ReflowMarginLeft != 0 || c.ReflowMarginRight != 0 ||
		c.ReflowMarginTop != 0 || c.ReflowMarginBottom != 0 {
		t.Fatalf("旧配置归一化后边距被改动: %d/%d/%d/%d",
			c.ReflowMarginTop, c.ReflowMarginBottom, c.ReflowMarginLeft, c.ReflowMarginRight)
	}
}

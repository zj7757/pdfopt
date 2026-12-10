package main

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// verifyConsistency 做一次真实的闭环校验：
//  1. 用同一 Config 调用 Render 得到像素 A（灰度或彩色封面直通）
//  2. 走完整导出路径（EncodePage + PDFWriter）写出单页 PDF
//  3. 从磁盘重新打开该 PDF，解析出图像 XObject 的 stream，解 Flate / JPEG 得到像素 B
//  4. 逐字节比较 A 与 B，并校验 /DeviceGray 与 /DeviceRGB 是否用对
//
// 这验证的是"预览/Process 输出"与"PDF 里真正存下的内容"是否完全一致，
// 而不是简单地比较两段内存（后者说明不了导出文件是否正确）。
func verifyConsistency(src image.Image, cfg *Config, page int) (bool, string, error) {
	return verifyConsistencyAt(src, cfg, page, 0)
}

// verifyConsistencyAt 校验指定源页的第 sub 个重排输出页。
// sub=0 与旧版行为完全一致；重排多页时预览选哪一页，就校验哪一页。
func verifyConsistencyAt(src image.Image, cfg *Config, page, sub int) (bool, string, error) {
	pages := RenderPages(cfg, src, page)
	if len(pages) == 0 {
		return false, "", fmt.Errorf("渲染结果为空")
	}
	if sub < 0 || sub >= len(pages) {
		sub = 0
	}
	res := pages[sub]
	w, h := res.Width(), res.Height()

	tmpDir, err := os.MkdirTemp("", "pdfopt-verify-*")
	if err != nil {
		return false, "", err
	}
	defer os.RemoveAll(tmpDir)
	tmpPDF := filepath.Join(tmpDir, "single.pdf")

	pw, err := NewPDFWriter(tmpPDF, 1, cfg.OutputDPI, cfg.JPEGQuality)
	if err != nil {
		return false, "", err
	}
	if err = pw.AddPage(res); err != nil {
		return false, "", err
	}
	if err = pw.Close("verify"); err != nil {
		return false, "", err
	}

	raw, err := os.ReadFile(tmpPDF)
	if err != nil {
		return false, "", err
	}
	decoded, filter, colorSpace, err := extractImageStream(raw)
	if err != nil {
		return false, "", err
	}

	// PDF 里写下的色彩空间必须与 Render 的分支一致
	wantCS := "/DeviceGray"
	if res.IsColor() {
		wantCS = "/DeviceRGB"
	}
	if colorSpace != wantCS {
		return false, fmt.Sprintf("色彩空间不一致：期望 %s，PDF 中为 %s", wantCS, colorSpace), nil
	}

	// DCTDecode(JPEG) 为有损路径，改用解码后像素比较
	var pixels, expected []byte
	if res.IsColor() {
		expected = flattenRGB(res.Color)
	} else {
		expected = flattenGray(res.Gray)
	}
	if filter == "/DCTDecode" {
		im, _, err := image.Decode(bytes.NewReader(decoded))
		if err != nil {
			return false, "", err
		}
		if res.IsColor() {
			pixels = flattenRGB(toRGBA(im))
		} else {
			pixels = flattenGray(toGray(im))
		}
	} else {
		zr, err := zlib.NewReader(bytes.NewReader(decoded))
		if err != nil {
			return false, "", err
		}
		pixels, err = io.ReadAll(zr)
		zr.Close()
		if err != nil {
			return false, "", err
		}
	}

	kind := "灰度"
	if res.IsColor() {
		kind = "彩色封面直通"
	}
	detail := fmt.Sprintf("%s 页面 %d×%d；PDF 内嵌 %d 字节（%s / %s），解出 %d 字节样本；预期 %d 字节",
		kind, w, h, len(decoded), filter, colorSpace, len(pixels), len(expected))
	if res.Reflow.Applied {
		detail += fmt.Sprintf("；第9步重排 %d 页中的第 %d 页（字号 %dpx、行高 %dpx、边距 %d/%d/%d/%d、缩放 %.2f）",
			res.Reflow.Pages, sub+1, res.Reflow.FontSize, res.Reflow.LineHeight,
			res.Reflow.MarginTop, res.Reflow.MarginBottom, res.Reflow.MarginLeft, res.Reflow.MarginRight,
			res.Reflow.Scale)
	}
	if res.Dewarp.Applied {
		detail += fmt.Sprintf("；第6步几何校正·抗卷曲 %d 行（弯曲 %.1fpx，最大位移 %dpx）",
			res.Dewarp.Lines, res.Dewarp.BowPx, res.Dewarp.MaxShift)
	}
	if res.Deskew.Applied {
		detail += fmt.Sprintf("；第6步几何校正·纠偏 %+.3f°（检测 %+.3f°，手动 %+.3f°，采样 %d 点）",
			res.Deskew.Angle, res.Deskew.Detected, res.Deskew.Manual, res.Deskew.Samples)
	}

	if len(pixels) != len(expected) {
		return false, detail + "；长度不一致", nil
	}
	if cfg.JPEGQuality >= 100 {
		diff := 0
		for i := range pixels {
			if pixels[i] != expected[i] {
				diff++
			}
		}
		if diff != 0 {
			return false, fmt.Sprintf("%s；存在 %d 个差异字节", detail, diff), nil
		}
		return true, detail + "；逐字节完全一致（0 差异）", nil
	}
	// JPEG 有损：统计平均绝对误差
	var sum float64
	for i := range pixels {
		d := float64(pixels[i]) - float64(expected[i])
		if d < 0 {
			d = -d
		}
		sum += d
	}
	mae := sum / float64(len(pixels))
	return mae < 3.0, fmt.Sprintf("%s；JPEG 有损路径，平均像素误差 %.2f/255", detail, mae), nil
}

func flattenGray(g *image.Gray) []byte {
	w, h := g.Bounds().Dx(), g.Bounds().Dy()
	out := make([]byte, 0, w*h)
	for y := 0; y < h; y++ {
		out = append(out, g.Pix[y*g.Stride:y*g.Stride+w]...)
	}
	return out
}

// flattenRGB 把紧凑 *image.RGBA 转成 PDF 内嵌的 RGB 样本（丢弃 alpha）。
func flattenRGB(c *image.RGBA) []byte {
	w, h := c.Bounds().Dx(), c.Bounds().Dy()
	out := make([]byte, 0, w*h*3)
	for y := 0; y < h; y++ {
		row := c.Pix[y*c.Stride : y*c.Stride+w*4]
		for x := 0; x < w; x++ {
			out = append(out, row[x*4], row[x*4+1], row[x*4+2])
		}
	}
	return out
}

// extractImageStream 从本程序写出的 PDF 中找出唯一图像 XObject 的 stream 数据。
// 依赖 pdfout.go 的固定结构：/Subtype /Image 字典中含 /Length N，后跟 stream ... endstream。
func extractImageStream(pdf []byte) ([]byte, string, string, error) {
	s := string(pdf)
	idx := strings.Index(s, "/Subtype /Image")
	if idx < 0 {
		return nil, "", "", fmt.Errorf("PDF 中未找到图像 XObject")
	}
	// 字典起点
	dictStart := strings.LastIndex(s[:idx], "<<")
	if dictStart < 0 {
		return nil, "", "", fmt.Errorf("图像字典不完整")
	}
	streamTag := "\nstream\n"
	st := strings.Index(s[idx:], streamTag)
	if st < 0 {
		return nil, "", "", fmt.Errorf("未找到 stream 段")
	}
	dataStart := idx + st + len(streamTag)
	dict := s[dictStart : idx+st]
	length := -1
	if p := strings.Index(dict, "/Length "); p >= 0 {
		rest := dict[p+len("/Length "):]
		end := strings.IndexAny(rest, " /\n\r>")
		if end > 0 {
			length, _ = strconv.Atoi(rest[:end])
		}
	}
	filter := "/FlateDecode"
	if strings.Contains(dict, "/DCTDecode") {
		filter = "/DCTDecode"
	}
	colorSpace := "/DeviceGray"
	if strings.Contains(dict, "/DeviceRGB") {
		colorSpace = "/DeviceRGB"
	}
	var data []byte
	if length > 0 && dataStart+length <= len(pdf) {
		data = pdf[dataStart : dataStart+length]
	} else {
		// 回退：按 endstream 定位
		e := strings.Index(s[dataStart:], "\nendstream")
		if e < 0 {
			return nil, "", "", fmt.Errorf("stream 未闭合")
		}
		data = pdf[dataStart : dataStart+e]
	}
	return data, filter, colorSpace, nil
}

package main

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"
)

// EncodeResult 是一次处理结果的编码产物。
// 预览直接使用 Bytes 作为 HTTP 响应；导出把同一份数据写进 PDF。
// 质量=100 时走无损路径（PNG / FlateDecode 原始样本），像素与 Process 输出完全相同；
// 质量<100 时预览与导出共用同一段 JPEG 字节流（DCTDecode），仍然完全一致。
type EncodeResult struct {
	Bytes       []byte
	ContentType string
	Filter      string // /FlateDecode 或 /DCTDecode
	Samples     []byte // PDF 图像 XObject 的 stream 数据
	Bits        int
	ColorSpace  string
}

// EncodePage 把 Render 的输出编码成预览/导出共用的数据。
// 彩色直通页走 /DeviceRGB，常规页走 /DeviceGray；两条路径都保证
// 预览 Bytes 与 PDF 内嵌 Samples 来自同一份像素。
func EncodePage(res PageResult, quality int) (*EncodeResult, error) {
	if res.IsColor() {
		return encodeColorPage(res.Color, quality)
	}
	return encodeGrayPage(res.Gray, quality)
}

// encodeColorPage 彩色（封面直通）页：无损时 PDF 内嵌 zlib 压缩的 RGB 样本，
// 有损时直接复用预览用的那段 JPEG 字节流（/DCTDecode）。
func encodeColorPage(c *image.RGBA, quality int) (*EncodeResult, error) {
	if quality >= 100 {
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, c); err != nil {
			return nil, err
		}
		w, h := c.Bounds().Dx(), c.Bounds().Dy()
		// 去掉 alpha，逐行拼成 RGB 三通道样本
		samples := make([]byte, 0, w*h*3)
		for y := 0; y < h; y++ {
			row := c.Pix[y*c.Stride : y*c.Stride+w*4]
			for x := 0; x < w; x++ {
				samples = append(samples, row[x*4], row[x*4+1], row[x*4+2])
			}
		}
		var z bytes.Buffer
		zw, err := zlib.NewWriterLevel(&z, zlib.BestSpeed)
		if err != nil {
			return nil, err
		}
		if _, err = zw.Write(samples); err != nil {
			return nil, err
		}
		zw.Close()
		return &EncodeResult{
			Bytes: pngBuf.Bytes(), ContentType: "image/png",
			Filter: "/FlateDecode", Samples: z.Bytes(), Bits: 8, ColorSpace: "/DeviceRGB",
		}, nil
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, c, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return &EncodeResult{
		Bytes: jpg.Bytes(), ContentType: "image/jpeg",
		Filter: "/DCTDecode", Samples: jpg.Bytes(), Bits: 8, ColorSpace: "/DeviceRGB",
	}, nil
}

// encodeGrayPage 常规灰度页（原有实现，像素语义保持不变）。
func encodeGrayPage(g *image.Gray, quality int) (*EncodeResult, error) {
	if quality >= 100 {
		var pngBuf bytes.Buffer
		if err := png.Encode(&pngBuf, g); err != nil {
			return nil, err
		}
		// PDF 内嵌用 zlib 压缩的原始灰度样本（每行宽度=Stride，无 PNG 容器头）
		w, h := g.Bounds().Dx(), g.Bounds().Dy()
		samples := make([]byte, 0, w*h)
		for y := 0; y < h; y++ {
			samples = append(samples, g.Pix[y*g.Stride:y*g.Stride+w]...)
		}
		var z bytes.Buffer
		zw, err := zlib.NewWriterLevel(&z, zlib.BestSpeed)
		if err != nil {
			return nil, err
		}
		if _, err = zw.Write(samples); err != nil {
			return nil, err
		}
		zw.Close()
		return &EncodeResult{
			Bytes: pngBuf.Bytes(), ContentType: "image/png",
			Filter: "/FlateDecode", Samples: z.Bytes(), Bits: 8, ColorSpace: "/DeviceGray",
		}, nil
	}
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, g, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return &EncodeResult{
		Bytes: jpg.Bytes(), ContentType: "image/jpeg",
		Filter: "/DCTDecode", Samples: jpg.Bytes(), Bits: 8, ColorSpace: "/DeviceGray",
	}, nil
}

// PDFWriter 是一个流式的最小 PDF 1.4 写出器：每页一个图像 XObject
// （常规页 /DeviceGray，封面直通页 /DeviceRGB，逐页可不同）。
// 采用流式写入，避免把 820 页像素全部堆在内存里。
type PDFWriter struct {
	f       *os.File
	bw      *bufio.Writer
	offsets []int64 // 对象偏移，索引 0 保留（free object）
	pos     int64
	total   int
	dpi     float64
	quality int
	done    int
}

func NewPDFWriter(path string, totalPages int, dpi float64, quality int) (*PDFWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w := &PDFWriter{
		f: f, bw: bufio.NewWriterSize(f, 1<<20),
		offsets: make([]int64, 0, totalPages*3+3),
		total:   totalPages, dpi: dpi, quality: quality,
	}
	w.writeString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	w.offsets = append(w.offsets, 0) // obj 0 (free)
	return w, nil
}

func (w *PDFWriter) writeString(s string) {
	n, _ := w.bw.WriteString(s)
	w.pos += int64(n)
}
func (w *PDFWriter) writeBytes(b []byte) {
	n, _ := w.bw.Write(b)
	w.pos += int64(n)
}
func (w *PDFWriter) beginObj(id int) {
	w.ensureOffset(id)
	w.offsets[id] = w.pos
	w.writeString(fmt.Sprintf("%d 0 obj\n", id))
}
func (w *PDFWriter) ensureOffset(id int) {
	for len(w.offsets) <= id {
		w.offsets = append(w.offsets, 0)
	}
}
func (w *PDFWriter) endObj() { w.writeString("endobj\n") }

func (w *PDFWriter) init() {
	// 1: Catalog。Pages 对象延后到 Close 写，因为文字重排会让一个源页
	// 生成多页，导出前无法预知实际页数。
	w.beginObj(1)
	w.writeString("<< /Type /Catalog /Pages 2 0 R >>\n")
	w.endObj()
}

// writePages 按真实写入页数补上 /Pages 对象（Kid 编号：3+3i 为 Page 对象）。
func (w *PDFWriter) writePages() {
	w.beginObj(2)
	var kids bytes.Buffer
	kids.WriteString(fmt.Sprintf("<< /Type /Pages /Count %d /Kids [", w.done))
	for i := 0; i < w.done; i++ {
		kids.WriteString(fmt.Sprintf("%d 0 R ", 3+3*i))
	}
	kids.WriteString("] >>\n")
	w.writeString(kids.String())
	w.endObj()
	w.total = w.done
}

// AddPage 写入一页。res 必须是 Render 的输出（预览与导出共用）。
func (w *PDFWriter) AddPage(res PageResult) error {
	if w.done == 0 {
		w.init()
	}
	enc, err := EncodePage(res, w.quality)
	if err != nil {
		return err
	}
	i := w.done
	idPage, idContent, idImage := 3+3*i, 4+3*i, 5+3*i
	pw, ph := res.Width(), res.Height()
	// MediaBox 单位为 pt：像素 / DPI * 72
	ptW := float64(pw) * 72.0 / w.dpi
	ptH := float64(ph) * 72.0 / w.dpi

	// Page
	w.beginObj(idPage)
	w.writeString(fmt.Sprintf(
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.4f %.4f] /Resources << /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>\n",
		ptW, ptH, idImage, idContent))
	w.endObj()

	// Contents
	content := fmt.Sprintf("q\n%.4f 0 0 %.4f 0 0 cm\n/Im0 Do\nQ\n", ptW, ptH)
	w.beginObj(idContent)
	w.writeString(fmt.Sprintf("<< /Length %d >>\nstream\n", len(content)))
	w.writeString(content)
	w.writeString("endstream\n")
	w.endObj()

	// Image XObject
	w.beginObj(idImage)
	w.writeString(fmt.Sprintf(
		"<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace %s /BitsPerComponent %d /Filter %s /Length %d >>\nstream\n",
		pw, ph, enc.ColorSpace, enc.Bits, enc.Filter, len(enc.Samples)))
	w.writeBytes(enc.Samples)
	w.writeString("\nendstream\n")
	w.endObj()

	w.done++
	return nil
}

func (w *PDFWriter) Close(title string) error {
	if w.done == 0 {
		w.init()
	}
	w.writePages()
	// Info 对象
	idInfo := len(w.offsets)
	w.beginObj(idInfo)
	w.writeString(fmt.Sprintf("<< /Title (%s) /Producer (pdfopt) /Creator (pdfopt Go) >>\n", pdfEscape(title)))
	w.endObj()

	xrefPos := w.pos
	maxID := len(w.offsets)
	w.writeString(fmt.Sprintf("xref\n0 %d\n", maxID))
	w.writeString("0000000000 65535 f \n")
	for i := 1; i < maxID; i++ {
		w.writeString(fmt.Sprintf("%010d 00000 n \n", w.offsets[i]))
	}
	w.writeString(fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R /Info %d 0 R >>\nstartxref\n%d\n%%%%EOF\n",
		maxID, idInfo, xrefPos))
	if err := w.bw.Flush(); err != nil {
		w.f.Close()
		return err
	}
	return w.f.Close()
}

// Progress 返回已写入页数
func (w *PDFWriter) Progress() (int, int) { return w.done, w.total }

func pdfEscape(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch r {
		case '(', ')', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n', '\r':
			b.WriteByte(' ')
		default:
			if r > 126 { // 非 ASCII 用 UTF-16BE BOM 十六进制串表达较复杂，这里降级为占位
				b.WriteString("?")
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

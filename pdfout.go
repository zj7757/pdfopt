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
	"sort"
	"strings"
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
// 对象号布局：1 Catalog、2 Pages、3-7 隐藏文字字体、10 起每页 3 个对象。
// 页面从 10 起编号，给字体留出固定对象号，避免写完页面后再回头改资源字典。
const (
	objCatalog   = 1
	objPages     = 2
	objFont      = 3
	objCIDFont   = 4
	objFontDesc  = 5
	objFontFile  = 6
	objToUnicode = 7
	objPageBase  = 10
)

func pageObjID(i int) int { return objPageBase + 3*i }

type PDFWriter struct {
	f             *os.File
	bw            *bufio.Writer
	offsets       []int64 // 对象偏移，索引 0 保留（free object）
	pos           int64
	total         int
	dpi           float64
	quality       int
	done          int
	outline       []OutlineItem // 已按输出页编号重映射的目录/书签
	withTextLayer bool
	usedRunes     map[rune]bool
}

// EnableTextLayer 让每页资源字典引用隐藏文字字体，并在 Close 时写入字体对象。
// 必须在 AddPage 之前调用。
func (w *PDFWriter) EnableTextLayer() {
	w.withTextLayer = true
	w.usedRunes = make(map[rune]bool)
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
	// Catalog 与 Pages 都延后到 Close 写：文字重排会让一个源页生成多页，
	// 且目录对象要等所有页写完才能分配到对象号。这里保留空实现兼容旧调用。
}

// SetOutline 写入输出 PDF 的目录/书签。Page 必须是 0-based 输出页编号，
// 由 RemapOutline 根据源页到输出页的映射换算得到。
func (w *PDFWriter) SetOutline(items []OutlineItem) {
	w.outline = append([]OutlineItem(nil), items...)
}

// writePages 按真实写入页数补上 /Pages 对象（Kid 编号：pageObjID(i)）。
func (w *PDFWriter) writePages() {
	w.beginObj(2)
	var kids bytes.Buffer
	kids.WriteString(fmt.Sprintf("<< /Type /Pages /Count %d /Kids [", w.done))
	for i := 0; i < w.done; i++ {
		kids.WriteString(fmt.Sprintf("%d 0 R ", pageObjID(i)))
	}
	kids.WriteString("] >>\n")
	w.writeString(kids.String())
	w.endObj()
	w.total = w.done
}

// writeCatalog 补写 Catalog；必须在 Pages 与 Outlines 都就位后写。
func (w *PDFWriter) writeCatalog(outlineID int) {
	w.beginObj(1)
	var b strings.Builder
	b.WriteString("<< /Type /Catalog /Pages 2 0 R")
	if outlineID > 0 {
		fmt.Fprintf(&b, " /Outlines %d 0 R", outlineID)
	}
	b.WriteString(" >>\n")
	w.writeString(b.String())
	w.endObj()
}

// writeOutline 把目录/书签写成 PDF 对象树，返回 /Outlines 根对象号；无目录时返回 0。
// 对象号从当前末尾分配，因此不会影响已经写好的页面对象（10+3i 起）。
func (w *PDFWriter) writeOutline() int {
	n := len(w.outline)
	if n == 0 {
		return 0
	}
	rootID := len(w.offsets)
	ids := make([]int, n)
	for i := range ids {
		ids[i] = rootID + 1 + i
	}

	parent := make([]int, n)
	prev := make([]int, n)
	next := make([]int, n)
	first := make([]int, n)
	last := make([]int, n)
	for i := range parent {
		parent[i], prev[i], next[i], first[i], last[i] = -1, -1, -1, -1, -1
	}
	stack := make([]int, 0, n)
	for i, item := range w.outline {
		for len(stack) > 0 && w.outline[stack[len(stack)-1]].Level >= item.Level {
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 {
			p := stack[len(stack)-1]
			parent[i] = p
			if first[p] < 0 {
				first[p] = i
			} else {
				prev[i] = last[p]
				next[last[p]] = i
			}
			last[p] = i
		}
		stack = append(stack, i)
	}

	// 目录按先序排列，倒序即可累加子树大小。
	count := make([]int, n)
	total := 0
	for i := n - 1; i >= 0; i-- {
		count[i] = 1
		for c := first[i]; c >= 0; c = next[c] {
			count[i] += count[c]
		}
		if parent[i] < 0 {
			total += count[i]
		}
	}
	// 顶层条目同样要用 /Prev /Next 串成链表，否则阅读器只看到第一个顶层书签。
	firstTop, lastTop := -1, -1
	for i := 0; i < n; i++ {
		if parent[i] < 0 {
			if firstTop < 0 {
				firstTop = i
			} else {
				prev[i] = lastTop
				next[lastTop] = i
			}
			lastTop = i
		}
	}

	w.beginObj(rootID)
	var root strings.Builder
	root.WriteString("<< /Type /Outlines")
	if firstTop >= 0 {
		fmt.Fprintf(&root, " /First %d 0 R /Last %d 0 R", ids[firstTop], ids[lastTop])
	}
	fmt.Fprintf(&root, " /Count %d >>\n", total)
	w.writeString(root.String())
	w.endObj()

	for i, item := range w.outline {
		w.beginObj(ids[i])
		var b strings.Builder
		b.WriteString("<< /Title ")
		b.WriteString(pdfString(item.Title))
		if parent[i] >= 0 {
			fmt.Fprintf(&b, " /Parent %d 0 R", ids[parent[i]])
		}
		if prev[i] >= 0 {
			fmt.Fprintf(&b, " /Prev %d 0 R", ids[prev[i]])
		}
		if next[i] >= 0 {
			fmt.Fprintf(&b, " /Next %d 0 R", ids[next[i]])
		}
		if first[i] >= 0 {
			fmt.Fprintf(&b, " /First %d 0 R /Last %d 0 R", ids[first[i]], ids[last[i]])
		}
		if item.Page >= 0 && item.Page < w.done {
			// /Fit 避免源页与输出页尺寸不同导致坐标错位。
			fmt.Fprintf(&b, " /Dest [%d 0 R /Fit]", pageObjID(item.Page))
		} else if item.URI != "" {
			fmt.Fprintf(&b, " /A << /S /URI /URI %s >>", pdfString(item.URI))
		}
		openCount := 0
		if first[i] >= 0 {
			openCount = count[i] - 1
		}
		fmt.Fprintf(&b, " /Count %d >>\n", openCount)
		w.writeString(b.String())
		w.endObj()
	}
	return rootID
}

// pdfString 生成 PDF 文本串：纯 ASCII 用字面串，含中文等非 ASCII 时用 UTF-16BE 十六进制串。
func pdfString(s string) string {
	ascii := true
	for _, r := range s {
		if r < 32 || r > 126 {
			ascii = false
			break
		}
	}
	if ascii {
		return "(" + pdfEscape(s) + ")"
	}
	var b strings.Builder
	b.WriteString("<FEFF")
	for _, r := range s {
		if r > 0xFFFF {
			r -= 0x10000
			fmt.Fprintf(&b, "%04X%04X", 0xD800+(r>>10), 0xDC00+(r&0x3FF))
		} else {
			fmt.Fprintf(&b, "%04X", r)
		}
	}
	b.WriteString(">")
	return b.String()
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
	idPage, idContent, idImage := pageObjID(i), pageObjID(i)+1, pageObjID(i)+2
	pw, ph := res.Width(), res.Height()
	// MediaBox 单位为 pt：像素 / DPI * 72
	ptW := float64(pw) * 72.0 / w.dpi
	ptH := float64(ph) * 72.0 / w.dpi

	// Page
	w.beginObj(idPage)
	resources := fmt.Sprintf("<< /XObject << /Im0 %d 0 R >>", idImage)
	if w.withTextLayer {
		resources += fmt.Sprintf(" /Font << /F1 %d 0 R >>", objFont)
	}
	resources += " >>"
	w.writeString(fmt.Sprintf(
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.4f %.4f] /Resources %s /Contents %d 0 R >>\n",
		ptW, ptH, resources, idContent))
	w.endObj()

	// Contents：图像之后叠加不可见文字层（渲染模式 3）。
	var content strings.Builder
	fmt.Fprintf(&content, "q\n%.4f 0 0 %.4f 0 0 cm\n/Im0 Do\nQ\n", ptW, ptH)
	if w.withTextLayer {
		appendOCRText(&content, res.OCR, w.dpi, ptH, w.usedRunes)
	}
	contentBytes := content.String()
	w.beginObj(idContent)
	w.writeString(fmt.Sprintf("<< /Length %d >>\nstream\n", len(contentBytes)))
	w.writeString(contentBytes)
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

// appendOCRText 把逐行 OCR 结果写成不可见文字。PDF 原点在左下角，
// 所以 y 要翻过来；横向缩放让文字步进与重排后的字位对齐，便于准确选中复制。
func appendOCRText(b *strings.Builder, lines []OcrTextLine, dpi, pageH float64, used map[rune]bool) {
	scale := 72.0 / dpi
	for _, line := range lines {
		text := strings.TrimSpace(line.Text)
		if text == "" {
			continue
		}
		for _, r := range text {
			if used != nil {
				used[r] = true
			}
		}
		x := float64(line.X) * scale
		y := pageH - float64(line.Y+line.H)*scale
		fontSize := float64(line.H) * scale * 0.8
		if fontSize < 1 {
			fontSize = 1
		}
		natural := ocrNaturalWidth(text) * fontSize
		hz := 100.0
		if natural > 0 {
			hz = float64(line.W) * scale / natural * 100
		}
		if hz < 20 {
			hz = 20
		}
		if hz > 500 {
			hz = 500
		}
		fmt.Fprintf(b, "BT\n/F1 %.2f Tf\n3 Tr\n%.2f Tz\n1 0 0 1 %.2f %.2f Tm\n%s Tj\nET\n",
			fontSize, hz, x, y, pdfHexUTF16(text))
	}
}

// ocrNaturalWidth 返回 Occulta 字体下的近似字宽（单位 em）：
// CJK/全角按 1em，其余按 0.5em，足够把文字拉伸到与图像行宽一致。
func ocrNaturalWidth(s string) float64 {
	w := 0.0
	for _, r := range s {
		if r >= 0x2E80 {
			w++
		} else {
			w += 0.5
		}
	}
	return w
}

func pdfHexUTF16(s string) string {
	var b strings.Builder
	b.WriteString("<")
	for _, r := range s {
		if r > 0xFFFF {
			r -= 0x10000
			fmt.Fprintf(&b, "%04X%04X", 0xD800+(r>>10), 0xDC00+(r&0x3FF))
		} else {
			fmt.Fprintf(&b, "%04X", r)
		}
	}
	b.WriteString(">")
	return b.String()
}

// writeFonts 写入 Occulta 无字形字体与 ToUnicode 表。文字不可见但可被检索/复制。
func (w *PDFWriter) writeFonts() {
	if !w.withTextLayer {
		return
	}
	font := occulta
	if len(font) == 0 {
		font = occultaFont
	}
	if len(font) == 0 {
		return
	}
	w.beginObj(objFontFile)
	var fb strings.Builder
	fmt.Fprintf(&fb, "<< /Length %d /Length1 %d >>\nstream\n", len(font), len(font))
	w.writeString(fb.String())
	w.writeBytes(font)
	w.writeString("\nendstream\n")
	w.endObj()

	w.beginObj(objFontDesc)
	w.writeString(fmt.Sprintf("<< /Type /FontDescriptor /FontName /Occulta /Flags 4 /FontBBox [0 -1000 1000 1000] /ItalicAngle 0 /Ascent 1000 /Descent -1000 /CapHeight 700 /StemV 80 /FontFile2 %d 0 R >>\n", objFontFile))
	w.endObj()

	w.beginObj(objCIDFont)
	w.writeString(fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /Occulta /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor %d 0 R /DW 1000 >>\n", objFontDesc))
	w.endObj()

	runes := make([]rune, 0, len(w.usedRunes))
	for r := range w.usedRunes {
		if r <= 0xFFFF {
			runes = append(runes, r)
		}
	}
	sort.Slice(runes, func(i, j int) bool { return runes[i] < runes[j] })
	var cm strings.Builder
	cm.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n")
	cm.WriteString("/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n")
	cm.WriteString("/CMapName /pdfopt-UCS def\n/CMapType 2 def\n1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	fmt.Fprintf(&cm, "%d beginbfchar\n", len(runes))
	for _, r := range runes {
		fmt.Fprintf(&cm, "<%04X> <%04X>\n", r, r)
	}
	cm.WriteString("endbfchar\nendcmap\nCMapName currentdict /CMap defineresource pop\nend\nend\n")
	w.beginObj(objToUnicode)
	w.writeString(fmt.Sprintf("<< /Length %d >>\nstream\n", cm.Len()))
	w.writeString(cm.String())
	w.writeString("endstream\n")
	w.endObj()

	w.beginObj(objFont)
	w.writeString(fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /Occulta /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R >>\n", objCIDFont, objToUnicode))
	w.endObj()
}

func (w *PDFWriter) Close(title string) error {
	if w.done == 0 {
		w.init()
	}
	w.writePages()
	w.writeFonts()
	outlineID := w.writeOutline()
	w.writeCatalog(outlineID)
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

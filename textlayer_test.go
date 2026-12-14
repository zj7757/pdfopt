package main

import (
	"image"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gen2brain/go-fitz"
)

func TestPDFWriterInvisibleTextLayer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "layer.pdf")
	w, err := NewPDFWriter(path, 1, 144, 100)
	if err != nil {
		t.Fatal(err)
	}
	w.EnableTextLayer()
	res := PageResult{Gray: image.NewGray(image.Rect(0, 0, 200, 100)), OCR: []OcrTextLine{
		{X: 10, Y: 20, W: 120, H: 20, Text: "中文测试 ABC"},
		{X: 10, Y: 50, W: 90, H: 20, Text: "searchable 文字层"},
	}}
	if err := w.AddPage(res); err != nil {
		t.Fatal(err)
	}
	if err := w.Close("layer"); err != nil {
		t.Fatal(err)
	}
	doc, err := fitz.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer doc.Close()
	text, err := doc.Text(0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"中文测试", "ABC", "searchable", "文字层"} {
		if !strings.Contains(text, want) {
			t.Errorf("提取文本缺少 %q: %q", want, text)
		}
	}
}

func TestOCREngineRecognizesSampleLine(t *testing.T) {
	if ocrNativeName == "" {
		t.Skip("当前平台未提供内嵌 OCR 运行库")
	}
	f, err := os.Open(filepath.Join("testdata", "ocr.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := jpeg.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	e, err := GetOCREngine()
	if err != nil {
		t.Fatalf("OCR 引擎初始化失败: %v", err)
	}
	text, err := e.RecognizeLine(img)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"种瓜得瓜", "善有善报"} {
		if !strings.Contains(text, want) {
			t.Errorf("OCR 结果缺少 %q: %q", want, text)
		}
	}
}

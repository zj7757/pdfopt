package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// OcrTextLine 是一条输出页上的不可见文字：坐标单位是输出图像素，
// Text 由 RapidOCR 对该行的位图识别得到。
type OcrTextLine struct {
	X, Y, W, H int
	Text       string
}

type ocrParam struct {
	Padding        int32
	MaxSideLen     int32
	BoxScoreThresh float32
	BoxThresh      float32
	UnClipRatio    float32
	DoAngle        int32
	MostAngle      int32
}

// OcrEngine 包装 RapidOCR 的 C 接口。库与模型从内嵌资源释放到用户缓存目录，
// 通过动态加载调用，因此发布时仍只有单个可执行文件。
type OcrEngine struct {
	handle uintptr
	dir    string
	mu     sync.Mutex
	seq    uint64

	initFn   func(uintptr, uintptr, uintptr, uintptr, int32) uintptr
	detectFn func(uintptr, uintptr, uintptr, *ocrParam) int8
	lenFn    func(uintptr) int32
	resultFn func(uintptr, *byte, int32) int8
	destroy  func(uintptr)
}

var (
	ocrOnce   sync.Once
	ocrEngine *OcrEngine
	ocrErr    error
	occulta   []byte // Occulta 无字形字体，写入 PDF 隐藏文字层
)

func ocrCString(s string) []byte { return append([]byte(s), 0) }
func ocrPtr(b []byte) uintptr    { return uintptr(unsafe.Pointer(&b[0])) }

// GetOCREngine 返回全局 OCR 引擎（懒加载）。失败原因会被缓存，不反复解压。
func GetOCREngine() (*OcrEngine, error) {
	ocrOnce.Do(func() {
		ocrEngine, ocrErr = newOCREngine()
	})
	return ocrEngine, ocrErr
}

func newOCREngine() (*OcrEngine, error) {
	if len(ocrAssetZip) == 0 || ocrNativeName == "" {
		return nil, fmt.Errorf("当前平台不支持内嵌 OCR")
	}
	dir, err := extractOCRAssets()
	if err != nil {
		return nil, err
	}
	lib, err := openOCRLibrary(filepath.Join(dir, ocrNativeName))
	if err != nil {
		return nil, fmt.Errorf("加载 OCR 运行库失败: %w", err)
	}
	sym := func(name string) uintptr {
		a, e := ocrSymbol(lib, name)
		if e != nil {
			err = fmt.Errorf("OCR 符号 %s 缺失: %w", name, e)
		}
		return a
	}
	e := &OcrEngine{dir: dir}
	purego.RegisterFunc(&e.initFn, sym("OcrInit"))
	purego.RegisterFunc(&e.detectFn, sym("OcrDetect"))
	purego.RegisterFunc(&e.lenFn, sym("OcrGetLen"))
	purego.RegisterFunc(&e.resultFn, sym("OcrGetResult"))
	purego.RegisterFunc(&e.destroy, sym("OcrDestroy"))
	if err != nil {
		return nil, err
	}
	det := ocrCString(filepath.Join(dir, "det.onnx"))
	cls := ocrCString(filepath.Join(dir, "cls.onnx"))
	rec := ocrCString(filepath.Join(dir, "rec.onnx"))
	keys := ocrCString(filepath.Join(dir, "keys.txt"))
	e.handle = e.initFn(ocrPtr(det), ocrPtr(cls), ocrPtr(rec), ocrPtr(keys), 2)
	if e.handle == 0 {
		return nil, fmt.Errorf("OCR 模型初始化失败")
	}
	return e, nil
}

// RecognizeLine 识别一行位图，返回该行文字。RapidOCR 的 C 接口只回传文本，
// 坐标由重排阶段已经算好，这里不需要再检测文本框。
func (e *OcrEngine) RecognizeLine(img image.Image) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	name := filepath.Join(e.dir, fmt.Sprintf("line-%d.png", e.seq))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return "", err
	}
	if err := os.WriteFile(name, buf.Bytes(), 0644); err != nil {
		return "", err
	}
	defer os.Remove(name)

	p := ocrParam{Padding: 0, MaxSideLen: 0, BoxScoreThresh: 0.5, BoxThresh: 0.3, UnClipRatio: 1.6, DoAngle: 0, MostAngle: 0}
	empty := ocrCString("")
	imgName := ocrCString(name)
	if e.detectFn(e.handle, ocrPtr(empty), ocrPtr(imgName), &p) == 0 {
		return "", nil
	}
	n := int(e.lenFn(e.handle))
	if n <= 1 {
		return "", nil
	}
	out := make([]byte, n+4)
	e.resultFn(e.handle, &out[0], int32(len(out)))
	text := strings.TrimRight(string(out[:n]), "\x00\r\n \t")
	return text, nil
}

// extractOCRAssets 把内嵌包解压到缓存目录并返回路径。包内容按 SHA256 分目录，
// 重新编译后自动使用新版本，不会和旧缓存冲突。
func extractOCRAssets() (string, error) {
	sum := sha256.Sum256(ocrAssetZip)
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" {
		cache = os.TempDir()
	}
	dir := filepath.Join(cache, "pdfopt", "ocr-"+hex.EncodeToString(sum[:6]))
	marker := filepath.Join(dir, ".ready")
	if _, err := os.Stat(marker); err == nil {
		if b, e := os.ReadFile(filepath.Join(dir, "Occulta.ttf")); e == nil {
			occulta = b
		}
		return dir, nil
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	zr, err := zip.NewReader(bytes.NewReader(ocrAssetZip), int64(len(ocrAssetZip)))
	if err != nil {
		return "", err
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(dir, f.Name), data, 0644); err != nil {
			return "", err
		}
		if f.Name == "Occulta.ttf" {
			occulta = data
		}
	}
	if err := os.WriteFile(marker, []byte("ok"), 0644); err != nil {
		return "", err
	}
	return dir, nil
}

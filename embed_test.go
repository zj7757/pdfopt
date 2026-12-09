package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

// go test 不会执行 main()，这里复现它的初始化，保证所有测试拿到的
// 界面与真实运行时完全一致（都是编译期嵌入的那一份）。
func TestMain(m *testing.M) {
	b, err := loadUI()
	if err != nil {
		panic("界面内嵌自检失败: " + err.Error())
	}
	indexHTML = b
	os.Exit(m.Run())
}

func TestEmbeddedUIComplete(t *testing.T) {
	if len(indexHTML) < 50*1024 {
		t.Fatalf("内嵌界面过小：%d 字节", len(indexHTML))
	}
	s := string(indexHTML)
	for _, marker := range []string{
		"<!DOCTYPE html>", "<style>", "<script>", "</html>",
		"computeAvailability", "applyAvailability", "10.3寸 1404×1872",
		"【已关闭】笔画加粗不执行",
	} {
		if !regexp.MustCompile(regexp.QuoteMeta(marker)).MatchString(s) {
			t.Errorf("内嵌界面缺少关键内容 %q", marker)
		}
	}
	// 单文件版不能引用 exe 之外的样式/脚本/图片，否则脱离项目目录就会退化成裸页面。
	for _, pat := range []string{
		`(?i)<link[^>]+href\s*=`,
		`(?i)<script[^>]+src\s*=`,
		`(?i)@import`,
	} {
		if regexp.MustCompile(pat).MatchString(s) {
			t.Errorf("内嵌界面引用了外部资源（%s），单文件运行会缺资源", pat)
		}
	}
	// CSS 的 url() 只允许 data: 内联或 # 片段引用。
	// 只在 <style> 块内检查，避免把 JS 的 URL.createObjectURL(blob) 误判成外部资源。
	i, j := strings.Index(s, "<style>"), strings.Index(s, "</style>")
	if i < 0 || j <= i {
		t.Fatal("内嵌界面缺少 <style> 块")
	}
	for _, x := range regexp.MustCompile(`(?i)url\(\s*['"]?([^)'"]+)`).FindAllStringSubmatch(s[i:j], -1) {
		if !bytes.HasPrefix([]byte(x[1]), []byte("data:")) && !bytes.HasPrefix([]byte(x[1]), []byte("#")) {
			t.Errorf("内嵌样式含外部 url() 引用: %s", x[1])
		}
	}
	t.Logf("内嵌界面 %d 字节，样式与脚本均内联，无外部资源引用", len(indexHTML))
}

// 防止有人改动 go:embed 指向旧文件/备份文件，导致编译出的 exe 界面落后于源码。
func TestEmbeddedUIMatchesSource(t *testing.T) {
	src, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Skipf("当前目录无源码 web/index.html（仅分发 exe 的场景）: %v", err)
	}
	if !bytes.Equal(indexHTML, src) {
		t.Fatalf("内嵌界面与磁盘源码不一致：exe %d 字节 / 源码 %d 字节，请用最新源码重新编译",
			len(indexHTML), len(src))
	}
}

// 核心回归：把工作目录切到一个完全没有 web/ 的空目录，
// 界面与 HTTP 路由仍必须完整可用——这就是「编译后单文件可以工作」。
func TestEmbeddedUIWorksWithoutWebDirectory(t *testing.T) {
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(old) }()

	dir := t.TempDir()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat("web"); !os.IsNotExist(err) {
		t.Fatal("临时目录里不应存在 web/")
	}
	if entries, _ := os.ReadDir("."); len(entries) != 0 {
		t.Fatalf("临时目录应为空，实际有 %d 项", len(entries))
	}

	b, err := loadUI()
	if err != nil {
		t.Fatalf("无 web/ 目录时无法取得界面: %v", err)
	}
	if !bytes.Equal(b, indexHTML) {
		t.Fatal("无 web/ 目录时取到的界面与启动时的不一致")
	}

	app := NewApp()
	rec := httptest.NewRecorder()
	app.routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("首页返回 %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("首页 Content-Type = %q", ct)
	}
	if !bytes.Equal(rec.Body.Bytes(), indexHTML) {
		t.Fatal("HTTP 返回的界面与内嵌内容不一致")
	}
	t.Logf("在空目录（无任何文件）中仍返回完整界面 %d 字节", rec.Body.Len())
}

func TestEmbeddedAssetsRoute(t *testing.T) {
	app := NewApp()
	h := app.routes()

	// 目录内的文件应当能从 exe 里取到
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/index.html", nil))
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), indexHTML) {
		t.Fatalf("/assets/index.html 返回 %d / %d 字节", rec.Code, rec.Body.Len())
	}
	if ct := rec.Header().Get("Content-Type"); !bytes.HasPrefix([]byte(ct), []byte("text/html")) {
		t.Errorf("Content-Type = %q", ct)
	}

	for _, p := range []string{"/assets/not-exist.css", "/assets/sub/x.js", "/assets/"} {
		r := httptest.NewRecorder()
		h.ServeHTTP(r, httptest.NewRequest(http.MethodGet, p, nil))
		if r.Code != http.StatusNotFound {
			t.Errorf("%s 应返回 404，实际 %d", p, r.Code)
		}
	}
	// ServeMux 会把含 .. 的路径 301 规范化，属于正常防护；关键是绝不返回 200 或源码内容
	r := httptest.NewRecorder()
	h.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/assets/../config.go", nil))
	if r.Code == http.StatusOK || bytes.Contains(r.Body.Bytes(), []byte("package main")) {
		t.Errorf("路径穿越未被拦截：%d / %d 字节", r.Code, r.Body.Len())
	}
}

func TestStateReportsEmbeddedUI(t *testing.T) {
	rec := httptest.NewRecorder()
	NewApp().routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/api/state 返回 %d", rec.Code)
	}
	var st map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st["embedded"] != true {
		t.Errorf("embedded = %v，期望 true", st["embedded"])
	}
	if int(st["uiBytes"].(float64)) != len(indexHTML) {
		t.Errorf("uiBytes = %v，期望 %d", st["uiBytes"], len(indexHTML))
	}
	if st["uiEntry"] != uiEntry {
		t.Errorf("uiEntry = %v", st["uiEntry"])
	}
	t.Logf("/api/state 报告 embedded=%v uiEntry=%v uiBytes=%v uiAssets=%v",
		st["embedded"], st["uiEntry"], st["uiBytes"], st["uiAssets"])
}

package main

import (
	"net/url"
	"strings"
	"testing"
)

func TestDefaultOutputName(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"scan.pdf", "scaneink.pdf"},
		{"近代中国史纲 郭廷以著 香港中文大学 1980.pdf", "近代中国史纲 郭廷以著 香港中文大学 1980eink.pdf"},
		{"my.scan.v2.PDF", "my.scan.v2eink.pdf"},
		{"", "optimized.pdf"},
		{"...pdf", "optimized.pdf"},
	}
	for _, tc := range cases {
		if got := defaultOutputName(tc.in); got != tc.want {
			t.Errorf("defaultOutputName(%q) = %q, 期望 %q", tc.in, got, tc.want)
		}
	}
}

// 路径分隔符、Windows 非法字符都不能进入导出文件名，避免越出 outputs/ 目录。
func TestDefaultOutputNameSanitizes(t *testing.T) {
	for _, in := range []string{`C:\books\a:b.pdf`, "sub/dir/x*y.pdf", "weird\nname.pdf"} {
		got := defaultOutputName(in)
		if strings.ContainsAny(got, `/\:*?"<>|`) || strings.ContainsRune(got, '\n') {
			t.Errorf("%q 生成了含非法字符的文件名 %q", in, got)
		}
		if !strings.HasSuffix(got, "eink.pdf") {
			t.Errorf("%q 生成的文件名后缀不对: %q", in, got)
		}
	}
}

// 中文默认名必须同时给出 ASCII 兜底与 RFC 5987 UTF-8 编码，浏览器才不会乱码。
func TestDownloadDisposition(t *testing.T) {
	name := "近代中国史纲 1980eink.pdf"
	d := downloadDisposition(name)
	if !strings.Contains(d, `filename="`) || !strings.Contains(d, "filename*=UTF-8''") {
		t.Fatalf("缺少 filename 或 filename*: %s", d)
	}
	encoded := url.PathEscape(name)
	if !strings.Contains(d, encoded) {
		t.Fatalf("UTF-8 编码部分不正确: %s", d)
	}
	fallback := strings.SplitN(strings.SplitN(d, `filename="`, 2)[1], `"`, 2)[0]
	for _, r := range fallback {
		if r > 126 {
			t.Fatalf("ASCII 兜底里仍有非 ASCII 字符: %q", fallback)
		}
	}
	t.Log(d)
}

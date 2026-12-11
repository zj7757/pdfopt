package main

import (
	"strings"

	"github.com/gen2brain/go-fitz"
)

// OutlineItem 是一条已经换算到输出页编号的目录/书签。
// Level 为 1-based 层级；Page 为 0-based 输出页，外部链接时 Page = -1 且 URI 非空。
type OutlineItem struct {
	Title string
	Level int
	Page  int
	URI   string
}

// PageMapping 记录导出时每个输出页来自哪个源页。
// 一个源页经过文字重排可以对应多个连续输出页，目录只需跳到其中的第一页。
type PageMapping struct {
	first    map[int]int // 源页 -> 第一个输出页
	outToSrc []int       // 输出页 -> 源页
}

func NewPageMapping() *PageMapping {
	return &PageMapping{first: make(map[int]int)}
}

// Add 在导出一页后调用，src 为 0-based 源页索引。
func (m *PageMapping) Add(src int) {
	if m == nil {
		return
	}
	if _, ok := m.first[src]; !ok {
		m.first[src] = len(m.outToSrc)
	}
	m.outToSrc = append(m.outToSrc, src)
}

// First 返回源页对应的第一个输出页。
func (m *PageMapping) First(src int) (int, bool) {
	if m == nil {
		return 0, false
	}
	p, ok := m.first[src]
	return p, ok
}

// Len 返回已记录的输出页数。
func (m *PageMapping) Len() int {
	if m == nil {
		return 0
	}
	return len(m.outToSrc)
}

// RemapOutline 把源 PDF 的目录/书签目标页换算到输出页。
// 目标页落在未导出的页面（例如 CLI -pages 截断）时丢弃该条目；
// 外部 URI 书签原样保留。结果保持源目录的先序顺序与层级。
func RemapOutline(toc []fitz.Outline, m *PageMapping) []OutlineItem {
	if len(toc) == 0 || m == nil {
		return nil
	}
	out := make([]OutlineItem, 0, len(toc))
	for _, o := range toc {
		page := o.Page
		if page < 0 {
			page = uriPage(o.URI)
		}
		item := OutlineItem{Title: o.Title, Level: o.Level, Page: -1, URI: o.URI}
		if page >= 0 {
			p, ok := m.First(page)
			if !ok {
				continue
			}
			item.Page, item.URI = p, ""
		} else if o.URI == "" {
			continue
		}
		if item.Title == "" {
			item.Title = "未命名书签"
		}
		if item.Level < 1 {
			item.Level = 1
		}
		out = append(out, item)
	}
	return out
}

// uriPage 解析 MuPDF 为内部链接生成的 "#page=N" URI，取不到返回 -1。
func uriPage(uri string) int {
	i := strings.LastIndex(uri, "#page=")
	if i < 0 {
		return -1
	}
	s := uri[i+len("#page="):]
	j := 0
	for j < len(s) && s[j] >= '0' && s[j] <= '9' {
		j++
	}
	if j == 0 {
		return -1
	}
	n := 0
	for _, c := range s[:j] {
		n = n*10 + int(c-'0')
	}
	if n < 1 {
		return -1
	}
	return n - 1
}

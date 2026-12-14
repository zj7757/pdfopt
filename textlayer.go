package main

import "fmt"

// buildTextLayer 用重排阶段给出的行框裁出每行位图，逐行调用 OCR，
// 把识别结果挂到 PageResult 上供 PDFWriter 写成不可见文字层。
// 没开双层选项、没有重排行框，或页面被后续节点改过尺寸时都不做。
func buildTextLayer(res *PageResult, cfg *Config) error {
	if !cfg.DualLayer || !cfg.ReflowEnabled || len(res.TextLines) == 0 || res.Gray == nil {
		return nil
	}
	if res.Width() != cfg.TargetW || res.Height() != cfg.TargetH {
		return nil
	}
	engine, err := GetOCREngine()
	if err != nil {
		return fmt.Errorf("OCR 初始化失败: %w", err)
	}
	out := make([]OcrTextLine, 0, len(res.TextLines))
	for _, box := range res.TextLines {
		if box.W < 2 || box.H < 2 || box.X < 0 || box.Y < 0 {
			continue
		}
		crop := cropRect(res.Gray, box.X, box.Y, box.X+box.W, box.Y+box.H, 255)
		text, err := engine.RecognizeLine(crop)
		if err != nil {
			return fmt.Errorf("行识别失败: %w", err)
		}
		if text == "" {
			continue
		}
		out = append(out, OcrTextLine{X: box.X, Y: box.Y, W: box.W, H: box.H, Text: text})
	}
	res.OCR = out
	return nil
}

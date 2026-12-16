package modeleval

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/bejix/upstream-ops/backend/storage"
)

// PelicanCaseKey 鹈鹕 HTML 内置用例键。
const PelicanCaseKey = "pelican.html.v1"

// pelicanPrompt 鹈鹕 HTML 题目原文（逐字固定，改动即拒绝运行）。
const pelicanPrompt = "请生成一个完整、可直接在浏览器打开的 HTML 作品：一只鹈鹕在日出时分骑自行车穿过安静的城市。必须包含可见的鹈鹕、自行车、城市和日出元素，并使用内联 CSS 或 SVG 制作动画。只输出完整 HTML 源码，不要解释过程，不要使用 Markdown 代码围栏。"

// pelicanPromptSHA256 pelicanPrompt 的 SHA-256（UTF-8 字节）。
const pelicanPromptSHA256 = "e12319a4b8d63b1e3b10ccdf4bf39c85831be01cf82faaaf6d27ecb194c84cb8"

// pelicanDescription 判定说明。
const pelicanDescription = "回答应是完整 HTML。生成后会在隔离预览中人工复核；脚本、表单、导航和外部资源不会执行。"

// JudgeHTML html 判定器：结构检查通过后进入人工复核。
const JudgeHTML = "html"

var (
	htmlFenceRe  = regexp.MustCompile("(?s)^```[A-Za-z0-9_-]*[ \\t]*\\r?\\n(.*?)\\r?\\n?```$")
	htmlOpenRe   = regexp.MustCompile(`(?i)<html[\s>]|<!doctype\s+html`)
	htmlCloseRe  = regexp.MustCompile(`(?i)</html\s*>`)
	htmlStyledRe = regexp.MustCompile(`(?i)<svg[\s>]|<style[\s>]|\sstyle\s*=`)
)

// ExtractHTML 取最终回答中的 HTML：去首尾空白；整段被 Markdown 代码围栏包住时剥掉围栏（fenced=true）。
func ExtractHTML(text string) (html string, fenced bool) {
	t := strings.TrimSpace(text)
	if m := htmlFenceRe.FindStringSubmatch(t); m != nil {
		return strings.TrimSpace(m[1]), true
	}
	return t, false
}

type htmlJudge struct{}

func (htmlJudge) Type() string { return JudgeHTML }

func (htmlJudge) ValidateConfig(raw json.RawMessage) error {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "{}" || s == "null" {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || len(m) > 0 {
		return errors.New("html 判定器没有配置项，请留空")
	}
	return nil
}

// Judge 只看最终回答（不含推理内容）：结构不完整记 fail；否则 pending_review 等待人工复核。
func (htmlJudge) Judge(_ context.Context, _ *storage.ModelEvalCase, outs []ModelOutput) (Verdict, error) {
	if len(outs) == 0 {
		return Verdict{}, errors.New("没有模型输出")
	}
	html, fenced := ExtractHTML(outs[len(outs)-1].Text)
	detail := map[string]any{"match_target": "answer", "fenced": fenced}
	var missing []string
	if !htmlOpenRe.MatchString(html) {
		missing = append(missing, "缺少 <html 或 <!doctype html")
	}
	if !htmlCloseRe.MatchString(html) {
		missing = append(missing, "缺少 </html>")
	}
	if !htmlStyledRe.MatchString(html) {
		missing = append(missing, "缺少 <svg、<style 或 style= 之一")
	}
	if fenced {
		detail["warning"] = "回答被 Markdown 代码围栏包住，已剥掉围栏再检查"
	}
	if len(missing) > 0 {
		detail["reason"] = strings.Join(missing, "；")
		return Verdict{Status: storage.ModelEvalResultFail, Detail: detail}, nil
	}
	detail["html_bytes"] = len(html)
	return Verdict{Status: storage.ModelEvalResultPendingReview, NeedsReview: true, Detail: detail}, nil
}

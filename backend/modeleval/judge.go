package modeleval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/bejix/upstream-ops/backend/storage"
)

// RegexConfig regex 判定器配置。只匹配最终回答文本（不含推理内容）。
type RegexConfig struct {
	// Pattern RE2 语法（Go regexp），不支持环视；需要数字边界时用 (^|\D)21(\D|$) 这类写法。
	Pattern string `json:"pattern"`
	// CaseInsensitive 忽略大小写。
	CaseInsensitive bool `json:"case_insensitive,omitempty"`
}

func parseRegexConfig(raw json.RawMessage) (*regexp.Regexp, RegexConfig, error) {
	var cfg RegexConfig
	if len(raw) == 0 {
		return nil, cfg, errors.New("regex 判定器需要 pattern")
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, cfg, fmt.Errorf("regex 配置不是合法 JSON：%w", err)
	}
	if strings.TrimSpace(cfg.Pattern) == "" {
		return nil, cfg, errors.New("regex 判定器需要 pattern")
	}
	pattern := cfg.Pattern
	if cfg.CaseInsensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, cfg, fmt.Errorf("pattern 不是合法的 RE2 正则：%w", err)
	}
	return re, cfg, nil
}

type regexJudge struct{}

func (regexJudge) Type() string { return JudgeRegex }

func (regexJudge) ValidateConfig(raw json.RawMessage) error {
	_, _, err := parseRegexConfig(raw)
	return err
}

func (regexJudge) Judge(_ context.Context, c *storage.ModelEvalCase, outs []ModelOutput) (Verdict, error) {
	re, cfg, err := parseRegexConfig(json.RawMessage(c.JudgeConfig))
	if err != nil {
		return Verdict{}, err
	}
	if len(outs) == 0 {
		return Verdict{}, errors.New("没有模型输出")
	}
	text := outs[len(outs)-1].Text
	detail := map[string]any{"pattern": cfg.Pattern, "match_target": "answer"}
	if strings.TrimSpace(text) == "" {
		detail["reason"] = "最终回答为空"
		return Verdict{Status: storage.ModelEvalResultFail, Detail: detail}, nil
	}
	loc := re.FindStringIndex(text)
	if loc == nil {
		detail["reason"] = "最终回答未命中判定正则"
		return Verdict{Status: storage.ModelEvalResultFail, Detail: detail}, nil
	}
	detail["match"] = text[loc[0]:loc[1]]
	detail["snippet"] = snippetAround(text, loc[0], loc[1], 40)
	score := 1.0
	return Verdict{Status: storage.ModelEvalResultPass, Score: &score, Detail: detail}, nil
}

// snippetAround 截取命中位置前后各 radius 个字符。
func snippetAround(text string, start, end, radius int) string {
	rs := []rune(text)
	pre := []rune(text[:start])
	mid := []rune(text[start:end])
	s := len(pre) - radius
	if s < 0 {
		s = 0
	}
	e := len(pre) + len(mid) + radius
	if e > len(rs) {
		e = len(rs)
	}
	return string(rs[s:e])
}

type manualJudge struct{}

func (manualJudge) Type() string { return JudgeManual }

func (manualJudge) ValidateConfig(json.RawMessage) error { return nil }

func (manualJudge) Judge(context.Context, *storage.ModelEvalCase, []ModelOutput) (Verdict, error) {
	return Verdict{Status: storage.ModelEvalResultPendingReview, NeedsReview: true}, nil
}

// JudgeFor 按类型取判定器。
func JudgeFor(typ string) (Judge, error) {
	switch typ {
	case JudgeRegex:
		return regexJudge{}, nil
	case JudgeManual:
		return manualJudge{}, nil
	case JudgeHTML:
		return htmlJudge{}, nil
	case JudgeFingerprint:
		return fingerprintJudge{}, nil
	}
	return nil, fmt.Errorf("不支持的判定器 %q", typ)
}

// JudgeTypes 可用判定器。
var JudgeTypes = []string{JudgeRegex, JudgeManual, JudgeHTML, JudgeFingerprint}

// singlePromptExecutor 单轮提示词用例：用例原文即用户消息。
type singlePromptExecutor struct{}

func (singlePromptExecutor) Prompts(_ context.Context, c *storage.ModelEvalCase) ([]PromptSpec, error) {
	if c.Prompt == "" {
		return nil, errors.New("用例原文为空")
	}
	return []PromptSpec{{
		System:          c.SystemPrompt,
		User:            c.Prompt,
		MaxOutputTokens: c.MaxOutputTokens,
		Temperature:     c.Temperature,
		Stream:          c.Stream,
	}}, nil
}

// ExecutorFor 取执行器：指纹判定器（含克隆出的自定义用例）每次生成随机挑战；
// candy / html / custom 都是单轮提示词。
func ExecutorFor(c *storage.ModelEvalCase) (CaseExecutor, error) {
	if c.JudgeType == JudgeFingerprint {
		return fingerprintExecutor{}, nil
	}
	switch c.Kind {
	case "candy", "custom", "html", "":
		return singlePromptExecutor{}, nil
	}
	return nil, fmt.Errorf("不支持的用例类型 %q", c.Kind)
}

// validateCaseForRun 运行前校验用例：启用、原文 SHA、判定配置、执行器。
func validateCaseForRun(c *storage.ModelEvalCase) error {
	if !c.Enabled {
		return fmt.Errorf("用例 %s 已停用", c.Key)
	}
	if err := VerifyCasePrompt(c); err != nil {
		return err
	}
	j, err := JudgeFor(c.JudgeType)
	if err != nil {
		return err
	}
	if err := j.ValidateConfig(json.RawMessage(c.JudgeConfig)); err != nil {
		return fmt.Errorf("用例 %s 判定配置无效：%w", c.Key, err)
	}
	_, err = ExecutorFor(c)
	return err
}

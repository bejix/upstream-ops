package modeleval

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"github.com/bejix/upstream-ops/backend/storage"
	"gorm.io/gorm"
)

// CandyCaseKey 糖果题内置用例键。
const CandyCaseKey = "candy.v1"

// candyPromptSHA256 糖果题原文的 SHA-256（UTF-8 字节）。原文被改动即拒绝运行。
const candyPromptSHA256 = "6eca5c454c9f9e4b7ce5c5c22c73a2335dc7f7a972098beed2d03c6bdf81c7dc"

// candyAnswerPattern 原脚本 ANSWER_PATTERN 为 (?<!\d)21(?!\d)；RE2 不支持环视，改写为等价的 (^|\D)21(\D|$)。
// 原脚本在模型最终回答的原文上匹配（MARKDOWN_PATTERNS 只用于终端预览），这里同样不去 Markdown。
// 注意：与原脚本一致，「不是 21，而是 29」这类回答也会命中。
const candyAnswerPattern = `(^|\D)21(\D|$)`

// SHA256Hex 返回字符串 UTF-8 字节的 SHA-256 十六进制。
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// builtinCases 内置用例定义（代码为准，数据库只保存启用状态）。
func builtinCases() []storage.ModelEvalCase {
	return []storage.ModelEvalCase{
		{
			Key:          CandyCaseKey,
			Name:         "糖果题",
			Description:  "codex-candy-eval 的摸糖果题，正确答案 21；去掉「手感可分辨」条件后答案会变成 29，所以必须使用原题全文。判定只看最终回答（不含推理内容），与原脚本一致，回答里出现独立的 21 即通过。",
			Kind:         "candy",
			Builtin:      true,
			Version:      1,
			Prompt:       candyPrompt,
			PromptSHA256: candyPromptSHA256,
			JudgeType:    JudgeRegex,
			JudgeConfig:  `{"pattern":"(^|\\D)21(\\D|$)"}`,
			// 高强度推理消耗 token 多，上限给大一些；Anthropic 的 thinking 预算也必须小于它
			MaxOutputTokens: 32768,
			Stream:          true,
			Enabled:         true,
		},
		{
			Key:          PelicanCaseKey,
			Name:         "鹈鹕骑车 HTML",
			Description:  pelicanDescription,
			Kind:         "html",
			Builtin:      true,
			Version:      1,
			Prompt:       pelicanPrompt,
			PromptSHA256: pelicanPromptSHA256,
			JudgeType:    JudgeHTML,
			JudgeConfig:  "{}",
			// 完整 HTML + 动画通常 4k–12k token，留出推理余量
			MaxOutputTokens: 32768,
			Stream:          true,
			Enabled:         true,
		},
		{
			Key:          FingerprintCaseKey,
			Name:         "dubias 模型指纹",
			Description:  fingerprintDescription,
			Kind:         "fingerprint",
			Builtin:      true,
			Version:      1,
			Prompt:       fingerprintPrompt,
			PromptSHA256: fingerprintPromptSHA256,
			JudgeType:    JudgeFingerprint,
			JudgeConfig:  "{}",
			// 每个挑战要 292–332 个数字，回答约 1.5k token；推理模型需要余量
			MaxOutputTokens: 16384,
			Stream:          true,
			Enabled:         true,
		},
	}
}

// builtinByKey 按键取内置用例定义。
func builtinByKey(key string) *storage.ModelEvalCase {
	for _, c := range builtinCases() {
		if c.Key == key {
			c := c
			return &c
		}
	}
	return nil
}

// IsBuiltinKey 是否为内置用例键（自定义用例不能占用）。
func IsBuiltinKey(key string) bool { return builtinByKey(key) != nil }

// verifyBuiltinDefinitions 校验代码里的内置原文与写死的 SHA-256 一致。
func verifyBuiltinDefinitions() error {
	for _, c := range builtinCases() {
		if got := SHA256Hex(c.Prompt); got != c.PromptSHA256 {
			return fmt.Errorf("内置用例 %s 原文校验失败：sha256=%s，期望 %s", c.Key, got, c.PromptSHA256)
		}
	}
	return nil
}

// EnsureBuiltins 启动时同步内置用例：缺失则创建；数据库中的原文、判定配置与代码不一致时
// 以代码为准恢复（保留启用状态）并告警。代码里的原文 SHA 校验失败时返回错误，内置用例会被拒绝运行。
func EnsureBuiltins(store *storage.ModelEvals, log *slog.Logger) error {
	if err := verifyBuiltinDefinitions(); err != nil {
		return err
	}
	for _, def := range builtinCases() {
		existing, err := store.FindCaseByKey(def.Key)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			item := def
			if err := store.CreateCase(&item); err != nil {
				return fmt.Errorf("create builtin case %s: %w", def.Key, err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("load builtin case %s: %w", def.Key, err)
		}
		if builtinMatches(existing, &def) {
			continue
		}
		if log != nil {
			log.Warn("model eval builtin case differs from code, restored", "key", def.Key)
		}
		enabled := existing.Enabled
		id, created := existing.ID, existing.CreatedAt
		*existing = def
		existing.ID, existing.CreatedAt, existing.Enabled = id, created, enabled
		if err := store.SaveCase(existing); err != nil {
			return fmt.Errorf("restore builtin case %s: %w", def.Key, err)
		}
	}
	return nil
}

func builtinMatches(got, def *storage.ModelEvalCase) bool {
	return got.Builtin && got.Prompt == def.Prompt && got.PromptSHA256 == def.PromptSHA256 &&
		got.SystemPrompt == def.SystemPrompt && got.JudgeType == def.JudgeType &&
		got.JudgeConfig == def.JudgeConfig && got.Version == def.Version && got.Kind == def.Kind &&
		got.Name == def.Name && got.Description == def.Description &&
		got.MaxOutputTokens == def.MaxOutputTokens && got.Stream == def.Stream &&
		got.Temperature == nil && def.Temperature == nil
}

// ErrPromptTampered 用例原文与保存的 SHA-256（或内置定义）不一致。
var ErrPromptTampered = errors.New("用例原文校验失败")

// VerifyCasePrompt 运行前校验原文：SHA-256 必须与记录一致；内置用例还必须与代码定义一致。
func VerifyCasePrompt(c *storage.ModelEvalCase) error {
	sum := SHA256Hex(c.Prompt)
	if c.PromptSHA256 == "" || sum != c.PromptSHA256 {
		return fmt.Errorf("%w：%s 的 sha256=%s，记录为 %q", ErrPromptTampered, c.Key, sum, c.PromptSHA256)
	}
	if c.Builtin {
		def := builtinByKey(c.Key)
		if def == nil {
			return fmt.Errorf("%w：未知的内置用例 %s", ErrPromptTampered, c.Key)
		}
		if sum != def.PromptSHA256 || def.PromptSHA256 != SHA256Hex(def.Prompt) {
			return fmt.Errorf("%w：内置用例 %s 与代码定义不一致", ErrPromptTampered, c.Key)
		}
		if c.JudgeType != def.JudgeType || c.JudgeConfig != def.JudgeConfig || c.SystemPrompt != def.SystemPrompt {
			return fmt.Errorf("%w：内置用例 %s 的判定配置被改动", ErrPromptTampered, c.Key)
		}
	}
	return nil
}

package modeleval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	lmfpd "github.com/bejix/upstream-ops/backend/modeleval/dubias"
	"github.com/bejix/upstream-ops/backend/storage"
)

// FingerprintCaseKey dubias 指纹内置用例键。
const FingerprintCaseKey = "dubias.fingerprint.v1"

// fingerprintPrompt 指纹用例的固定说明（挑战由 SDK 每次随机生成；SHA 校验的是这段说明与判定配置）。
const fingerprintPrompt = "dubias 模型指纹：每次运行由 dubias SDK（提交 6140828b5d2831af20851305f1dbd5758d2b041a）随机生成 3 个挑战，每个挑战要求模型给出 292–332 个 1 到 355 之间的整数；挑战原文按次随机，不在此固定。回答用 dubias 的 Analyze 在参考库内排名。"

const fingerprintPromptSHA256 = "61a4dd706f970c9ec4d7ba3e8e8361ebf2ecaacf9ed7bc3488c660df75c6c573"

const fingerprintDescription = "用 dubias 数字选择指纹在参考库内给模型排名，得到 Top-K 候选与置信度。计划可填期望模型族（如 claude-sonnet-4、gpt-5）：Top-K 不含期望记失败；未填只记录（info，不计入通过率）。仅能在参考库内排名，结果不能作为证据。"

// FingerprintNote 结果展示必须附带的说明。
const FingerprintNote = "仅能在参考库内排名，结果不能作为证据"

// FingerprintTokenizerNote tokenizer 探测未实现的说明。
const FingerprintTokenizerNote = "tokenizer 探测只有 TypeScript 实现，本版本未包含"

// fingerprintChallenges 每次运行的挑战数（3 个有效回答才有校准置信度）。
const fingerprintChallenges = 3

// fingerprintMaxCandidates 结果里保存的候选数。
const fingerprintMaxCandidates = 10

var (
	dubiasMu     sync.RWMutex
	dubiasLoader *DubiasLoader
)

// SetDubiasLoader 设置参考数据加载器（服务启动时调用；nil = 未配置，指纹用例报数据缺失）。
func SetDubiasLoader(l *DubiasLoader) {
	dubiasMu.Lock()
	dubiasLoader = l
	dubiasMu.Unlock()
}

func currentDubiasLoader() *DubiasLoader {
	dubiasMu.RLock()
	defer dubiasMu.RUnlock()
	return dubiasLoader
}

// FingerprintExpect 计划中的指纹期望。
type FingerprintExpect struct {
	Families []string `json:"families"`
	TopK     int      `json:"top_k"`
}

type fingerprintCtxKey struct{}

// withFingerprintExpect 把计划的期望放进判定上下文。
func withFingerprintExpect(ctx context.Context, e FingerprintExpect) context.Context {
	return context.WithValue(ctx, fingerprintCtxKey{}, e)
}

func fingerprintExpectFrom(ctx context.Context) FingerprintExpect {
	e, _ := ctx.Value(fingerprintCtxKey{}).(FingerprintExpect)
	return e
}

// NormalizeFingerprintExpect 去空白、小写、去重；TopK 限制在 0–10（0 = 只看 Top-1）。
func NormalizeFingerprintExpect(families []string, topK int) (FingerprintExpect, error) {
	out := FingerprintExpect{Families: dedupeStrings(families, func(s string) string { return strings.ToLower(strings.TrimSpace(s)) })}
	if len(out.Families) > 20 {
		return out, errors.New("期望模型族最多 20 个")
	}
	for _, f := range out.Families {
		if len(f) > 128 {
			return out, fmt.Errorf("期望模型族 %q 过长", f)
		}
	}
	if topK < 0 || topK > fingerprintMaxCandidates {
		return out, fmt.Errorf("Top-K 需在 0–%d 之间", fingerprintMaxCandidates)
	}
	out.TopK = topK
	return out, nil
}

// fingerprintExecutor 每次调用 SDK 生成新的随机挑战（不改写挑战逻辑）。
type fingerprintExecutor struct{}

func (fingerprintExecutor) Prompts(_ context.Context, c *storage.ModelEvalCase) ([]PromptSpec, error) {
	chs, err := lmfpd.GenerateChallenges(fingerprintChallenges)
	if err != nil {
		return nil, err
	}
	out := make([]PromptSpec, 0, len(chs))
	for _, ch := range chs {
		out = append(out, PromptSpec{
			System: c.SystemPrompt, User: ch.Prompt, MaxOutputTokens: c.MaxOutputTokens,
			Temperature: c.Temperature, Stream: c.Stream, ExpectedCount: ch.ExpectedCount,
		})
	}
	return out, nil
}

// FingerprintCandidate 结果详情里的一个候选。
type FingerprintCandidate struct {
	Rank        int      `json:"rank"`
	Model       string   `json:"model"`
	DisplayName string   `json:"display_name"`
	Family      string   `json:"family"`
	FamilyName  string   `json:"family_name"`
	Score       float64  `json:"score"`
	Probability *float64 `json:"probability,omitempty"`
}

// familyMatches 期望 e 与候选模型 id / 模型族匹配：全等，或以 e 为前缀且下一个字符是分隔符。
func familyMatches(e string, c FingerprintCandidate) bool {
	for _, v := range []string{c.Model, c.Family} {
		v = strings.ToLower(v)
		if v == e {
			return true
		}
		if strings.HasPrefix(v, e) && strings.ContainsRune("-._/:@ ", rune(v[len(e)])) {
			return true
		}
	}
	return false
}

// MatchFingerprint 前 K 名中是否有候选匹配任一期望（TopK<=0 视为 1）；返回匹配的名次（1 起，0 = 无）。
func MatchFingerprint(cands []FingerprintCandidate, e FingerprintExpect) int {
	k := e.TopK
	if k <= 0 {
		k = 1
	}
	for i := 0; i < len(cands) && i < k; i++ {
		for _, f := range e.Families {
			if familyMatches(f, cands[i]) {
				return i + 1
			}
		}
	}
	return 0
}

type fingerprintJudge struct{}

func (fingerprintJudge) Type() string { return JudgeFingerprint }

func (fingerprintJudge) ValidateConfig(raw json.RawMessage) error {
	return htmlJudge{}.ValidateConfig(raw)
}

// Judge 用 SDK 的 Analyze 评分（不改写评分逻辑）；数据缺失或无法评分返回错误，不会静默通过。
func (fingerprintJudge) Judge(ctx context.Context, _ *storage.ModelEvalCase, outs []ModelOutput) (Verdict, error) {
	loader := currentDubiasLoader()
	if loader == nil {
		return Verdict{}, fmt.Errorf("%w：未配置 modelEval.dubias", ErrDubiasDataMissing)
	}
	det, err := loader.Detector(ctx)
	if err != nil {
		return Verdict{}, err
	}
	return judgeFingerprint(det, loader.DetectorSHA256(), outs, fingerprintExpectFrom(ctx))
}

func judgeFingerprint(det *lmfpd.Detector, detectorSHA string, outs []ModelOutput, expect FingerprintExpect) (Verdict, error) {
	if len(outs) == 0 {
		return Verdict{}, errors.New("没有模型输出")
	}
	if len(outs) > fingerprintChallenges {
		outs = outs[len(outs)-fingerprintChallenges:]
	}
	inputs := make([]lmfpd.Output, 0, len(outs))
	parsed := make([]int, 0, len(outs))
	for _, o := range outs {
		if o.ExpectedCount <= 0 {
			return Verdict{}, errors.New("指纹输出缺少挑战要求的数字个数")
		}
		inputs = append(inputs, lmfpd.Output{Text: o.Text, ExpectedCount: o.ExpectedCount})
		parsed = append(parsed, len(lmfpd.ParseNumbers(o.Text)))
	}
	a, err := det.Analyze(inputs, false)
	if err != nil {
		return Verdict{}, fmt.Errorf("dubias 评分失败：%v", err)
	}
	detail := map[string]any{
		"match_target": "answer", "note": FingerprintNote, "tokenizer": FingerprintTokenizerNote,
		"decision": a.Decision, "method": a.Method, "probability_status": a.ProbabilityStatus,
		"evidence": a.Evidence, "used_outputs": a.UsedOutputs, "diagnostics": a.Diagnostics,
		"parsed_numbers": parsed, "bank_built_at": det.BuiltAt(), "detector_sha256": detectorSHA,
		"base_sha256": a.ModelVersion.BaseSHA256,
	}
	if len(a.Results) == 0 {
		reason := a.Evidence.Reason
		if reason == "" {
			reason = a.Decision
		}
		return Verdict{}, fmt.Errorf("dubias 无法评分（%s）：%s", a.Decision, reason)
	}
	cands := make([]FingerprintCandidate, 0, fingerprintMaxCandidates)
	for i, r := range a.Results {
		if i == fingerprintMaxCandidates {
			break
		}
		cands = append(cands, FingerprintCandidate{
			Rank: i + 1, Model: r.Model, DisplayName: r.DisplayName, Family: r.Family,
			FamilyName: r.FamilyName, Score: r.Score, Probability: r.Probability,
		})
	}
	detail["candidates"] = cands
	detail["top1"] = cands[0].Model
	if a.Probability != nil {
		detail["confidence"] = *a.Probability
	}
	if len(expect.Families) == 0 {
		detail["reason"] = "未设置期望模型族，只记录排名"
		return Verdict{Status: storage.ModelEvalResultInfo, Detail: detail}, nil
	}
	k := expect.TopK
	if k <= 0 {
		k = 1
	}
	detail["expect"] = expect.Families
	detail["top_k"] = k
	rank := MatchFingerprint(cands, expect)
	detail["fingerprint"] = "mismatch"
	if rank == 0 {
		detail["reason"] = fmt.Sprintf("前 %d 名不含期望模型族（Top-1：%s）", k, cands[0].Model)
		return Verdict{Status: storage.ModelEvalResultFail, Detail: detail}, nil
	}
	detail["fingerprint"] = "match"
	detail["matched_rank"] = rank
	score := 1.0
	return Verdict{Status: storage.ModelEvalResultPass, Score: &score, Detail: detail}, nil
}

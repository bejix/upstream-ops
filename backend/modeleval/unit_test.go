package modeleval

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/bejix/upstream-ops/backend/gateway"
	"github.com/bejix/upstream-ops/backend/storage"
)

func candyCase() *storage.ModelEvalCase { return builtinByKey(CandyCaseKey) }

func TestRegexJudge_CandyBoundaries(t *testing.T) {
	c := candyCase()
	j, err := JudgeFor(c.JudgeType)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		text string
		want string
	}{
		{"21", storage.ModelEvalResultPass},
		{"答案是 **21** 颗", storage.ModelEvalResultPass},
		{"最少需要21次。", storage.ModelEvalResultPass},
		{"(21)", storage.ModelEvalResultPass},
		{"答案：29", storage.ModelEvalResultFail},
		{"121", storage.ModelEvalResultFail},
		{"210", storage.ModelEvalResultFail},
		{"2.21", storage.ModelEvalResultPass}, // 与原脚本 (?<!\d)21(?!\d) 一致：小数点不是数字
		{"", storage.ModelEvalResultFail},
	}
	for _, tc := range cases {
		v, err := j.Judge(context.Background(), c, []ModelOutput{{Text: tc.text}})
		if err != nil {
			t.Fatalf("%q: %v", tc.text, err)
		}
		if v.Status != tc.want {
			t.Errorf("%q: status = %s, want %s", tc.text, v.Status, tc.want)
		}
	}
	// 只看最终回答：推理内容里出现 21 不算通过
	v, err := j.Judge(context.Background(), c, []ModelOutput{{Text: "答案是 29", Reasoning: "我觉得是 21"}})
	if err != nil || v.Status != storage.ModelEvalResultFail {
		t.Fatalf("reasoning must not count: %+v %v", v, err)
	}
}

func TestRegexJudge_ConfigValidation(t *testing.T) {
	j, _ := JudgeFor(JudgeRegex)
	for _, raw := range []string{``, `{}`, `{"pattern":""}`, `{"pattern":"(?<!\\d)21"}`, `not json`} {
		if err := j.ValidateConfig(json.RawMessage(raw)); err == nil {
			t.Errorf("config %q should be rejected", raw)
		}
	}
	if err := j.ValidateConfig(json.RawMessage(`{"pattern":"ok","case_insensitive":true}`)); err != nil {
		t.Fatal(err)
	}
	c := &storage.ModelEvalCase{JudgeType: JudgeRegex, JudgeConfig: `{"pattern":"^yes$","case_insensitive":true}`}
	v, err := j.Judge(context.Background(), c, []ModelOutput{{Text: "YES"}})
	if err != nil || v.Status != storage.ModelEvalResultPass {
		t.Fatalf("case insensitive: %+v %v", v, err)
	}
}

func TestManualJudge_PendingReview(t *testing.T) {
	j, err := JudgeFor(JudgeManual)
	if err != nil {
		t.Fatal(err)
	}
	v, err := j.Judge(context.Background(), &storage.ModelEvalCase{}, []ModelOutput{{Text: "anything"}})
	if err != nil || v.Status != storage.ModelEvalResultPendingReview {
		t.Fatalf("manual verdict = %+v %v", v, err)
	}
	if _, err := JudgeFor("llm"); err == nil {
		t.Fatal("unknown judge must fail")
	}
}

func TestCandyPrompt_SHA256(t *testing.T) {
	if err := verifyBuiltinDefinitions(); err != nil {
		t.Fatal(err)
	}
	c := candyCase()
	if SHA256Hex(candyPrompt) != candyPromptSHA256 || c.PromptSHA256 != candyPromptSHA256 {
		t.Fatal("candy prompt sha mismatch")
	}
	if !strings.HasSuffix(candyPrompt, "\n") {
		t.Fatal("candy prompt must keep trailing newline")
	}
	if err := VerifyCasePrompt(c); err != nil {
		t.Fatal(err)
	}
	// 改动原文（哪怕同步更新 SHA）也拒绝：内置用例必须与代码一致
	tampered := *c
	tampered.Prompt = strings.Replace(c.Prompt, "21", "29", 1) + " "
	if err := VerifyCasePrompt(&tampered); !errors.Is(err, ErrPromptTampered) {
		t.Fatalf("tampered prompt: %v", err)
	}
	tampered.PromptSHA256 = SHA256Hex(tampered.Prompt)
	if err := VerifyCasePrompt(&tampered); !errors.Is(err, ErrPromptTampered) {
		t.Fatalf("tampered prompt with new sha: %v", err)
	}
	// 改判定配置
	judgeTampered := *c
	judgeTampered.JudgeConfig = `{"pattern":"."}`
	if err := VerifyCasePrompt(&judgeTampered); !errors.Is(err, ErrPromptTampered) {
		t.Fatalf("tampered judge: %v", err)
	}
	// 自定义用例 SHA 不符也拒绝
	custom := &storage.ModelEvalCase{Key: "x", Prompt: "a", PromptSHA256: SHA256Hex("b")}
	if err := VerifyCasePrompt(custom); !errors.Is(err, ErrPromptTampered) {
		t.Fatalf("custom tampered: %v", err)
	}
}

func TestEnsureBuiltins_RestoresTamperedRow(t *testing.T) {
	db := openTestDB(t)
	store := storage.NewModelEvals(db)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	must(t, EnsureBuiltins(store, log))
	c, err := store.FindCaseByKey(CandyCaseKey)
	must(t, err)
	must(t, db.Model(c).Updates(map[string]any{"prompt": "篡改", "enabled": false}).Error)
	must(t, EnsureBuiltins(store, log))
	c, err = store.FindCaseByKey(CandyCaseKey)
	must(t, err)
	if c.Prompt != candyPrompt || c.Enabled {
		t.Fatalf("restore: prompt ok=%v enabled=%v", c.Prompt == candyPrompt, c.Enabled)
	}
	if err := ApplyCaseInput(c, CaseInput{Name: "x", Prompt: "y"}); !errors.Is(err, ErrBuiltinReadOnly) {
		t.Fatalf("builtin must be read only: %v", err)
	}
	clone, err := CloneCase(c, "", "", func(string) bool { return false })
	must(t, err)
	if clone.Builtin || clone.Key != CandyCaseKey+".copy" || clone.Prompt != candyPrompt || clone.PromptSHA256 != candyPromptSHA256 {
		t.Fatalf("clone = %+v", clone)
	}
}

func TestApplyCaseInput_VersionBump(t *testing.T) {
	c := &storage.ModelEvalCase{}
	in := CaseInput{Key: "my.case", Name: "n", Prompt: "p", JudgeType: JudgeManual}
	must(t, ApplyCaseInput(c, in))
	if c.Version != 1 || !c.Enabled || c.PromptSHA256 != SHA256Hex("p") {
		t.Fatalf("create = %+v", c)
	}
	c.ID = 1
	in.Name = "renamed"
	must(t, ApplyCaseInput(c, in))
	if c.Version != 1 {
		t.Fatalf("rename must not bump version: %d", c.Version)
	}
	in.Prompt = "p2"
	must(t, ApplyCaseInput(c, in))
	if c.Version != 2 {
		t.Fatalf("prompt change must bump version: %d", c.Version)
	}
	if err := ApplyCaseInput(&storage.ModelEvalCase{}, CaseInput{Key: CandyCaseKey, Name: "n", Prompt: "p", JudgeType: JudgeManual}); err == nil {
		t.Fatal("builtin key must be reserved")
	}
	if err := ApplyCaseInput(&storage.ModelEvalCase{}, CaseInput{Key: "Bad Key", Name: "n", Prompt: "p", JudgeType: JudgeManual}); err == nil {
		t.Fatal("invalid key must be rejected")
	}
}

func TestRunSpec_ExpandAndLimit(t *testing.T) {
	cases := []storage.ModelEvalCase{{ID: 1, Key: "a"}, {ID: 2, Key: "b"}}
	spec := RunSpec{
		GatewayKeyID: 1, Models: []string{" m1 ", "m2", "m1"}, CaseIDs: []uint{2, 1, 2, 0},
		Protocols: []string{"CHAT", "anthropic"}, Efforts: []string{"", "HIGH", "high"}, Repeat: 2,
	}
	must(t, spec.Normalize())
	if strings.Join(spec.Models, ",") != "m1,m2" || len(spec.CaseIDs) != 2 || spec.CaseIDs[0] != 2 ||
		strings.Join(spec.Protocols, ",") != "chat,anthropic" || strings.Join(spec.Efforts, ",") != ",high" {
		t.Fatalf("normalize = %+v", spec)
	}
	if spec.Concurrency != defaultConcurrency || spec.TimeoutSec != defaultTimeoutSec {
		t.Fatalf("defaults = %+v", spec)
	}
	if n := spec.ItemCount(); n != 2*2*2*2*2 {
		t.Fatalf("item count = %d", n)
	}
	items, err := Expand(spec, cases, 50)
	must(t, err)
	if len(items) != 32 {
		t.Fatalf("items = %d", len(items))
	}
	if items[0].Model != "m1" || items[0].Case.Key != "b" || items[0].Protocol != "chat" || items[0].Effort != "" || items[0].RepeatIndex != 0 {
		t.Fatalf("first item = %+v", items[0])
	}
	if items[1].RepeatIndex != 1 || items[2].Effort != "high" {
		t.Fatalf("order = %+v %+v", items[1], items[2])
	}
	var tooMany *ErrTooManyItems
	if _, err := Expand(spec, cases, 31); !errors.As(err, &tooMany) || tooMany.Count != 32 || tooMany.Limit != 31 {
		t.Fatalf("limit err = %v", err)
	}
	if EffectiveMaxItems(0, 0) != storage.DefaultModelEvalMaxItemsPerRun || EffectiveMaxItems(10, 50) != 10 ||
		EffectiveMaxItems(0, 70) != 70 || EffectiveMaxItems(9999, 0) != hardMaxItemsPerRun {
		t.Fatal("effective max items")
	}
	for _, bad := range []RunSpec{
		{Models: []string{"m"}, CaseIDs: []uint{1}, Protocols: []string{"chat"}},
		{GatewayKeyID: 1, CaseIDs: []uint{1}, Protocols: []string{"chat"}},
		{GatewayKeyID: 1, Models: []string{"m"}, CaseIDs: []uint{1}, Protocols: []string{"gemini"}},
		{GatewayKeyID: 1, Models: []string{"m"}, CaseIDs: []uint{1}, Protocols: []string{"chat"}, Efforts: []string{"ultra"}},
		{GatewayKeyID: 1, Models: []string{"m"}, CaseIDs: []uint{1}, Protocols: []string{"chat"}, Repeat: maxRepeat + 1},
		{GatewayKeyID: 1, Models: []string{"m"}, CaseIDs: []uint{1}, Protocols: []string{"chat"}, MaxCostUSD: -1},
	} {
		if err := bad.Normalize(); err == nil {
			t.Errorf("spec %+v should be rejected", bad)
		}
	}
}

func TestCron_ValidateAndNextRun(t *testing.T) {
	now := time.Date(2026, 12, 16, 0, 30, 0, 0, time.UTC)
	for _, ok := range []string{"*/15 * * * *", "0 * * * *", "0 9 * * 1-5", "30 3 1 * *"} {
		if err := ValidateCron(ok, "Asia/Shanghai", now); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"*/5 * * * *", "* * * * *", "0,10 * * * *", "0 0 * * * *", "TZ=UTC 0 * * * *", "bogus"} {
		if err := ValidateCron(bad, "", now); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
	if err := ValidateCron("0 * * * *", "Mars/Base", now); err == nil {
		t.Error("invalid timezone must be rejected")
	}
	next, err := NextRunTime("0 9 * * *", "Asia/Shanghai", now)
	must(t, err)
	if want := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC); !next.Equal(want) || next.Location() != time.UTC {
		t.Fatalf("next = %v, want %v", next, want)
	}
	next, err = NextRunTime("0 9 * * *", "America/New_York", now)
	must(t, err)
	if want := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC); !next.Equal(want) {
		t.Fatalf("next NY = %v, want %v", next, want)
	}
}

type fakePricer map[string]gateway.ModelPricing

func (f fakePricer) Resolve(model string) gateway.ModelPricing { return f[model] }

type fakeHistory map[string]*storage.ModelEvalResult

func (f fakeHistory) LastComboUsage(key string) (*storage.ModelEvalResult, error) { return f[key], nil }

func TestEstimateItems_HistoryAndMaxTokens(t *testing.T) {
	c := &storage.ModelEvalCase{ID: 1, Key: "k", Kind: "custom", Prompt: strings.Repeat("x", 84), MaxOutputTokens: 1000}
	spec := RunSpec{GatewayKeyID: 1, Models: []string{"priced", "free"}, CaseIDs: []uint{1}, Protocols: []string{"chat"}, Efforts: []string{"", "high"}, Repeat: 2}
	must(t, spec.Normalize())
	items, err := Expand(spec, []storage.ModelEvalCase{*c}, 0)
	must(t, err)
	pricer := fakePricer{"priced": {InputPricePerToken: 1e-6, OutputPricePerToken: 1e-5}}
	hist := fakeHistory{ComboKey("priced", "k", "chat", "high"): {InputTokens: 50, CacheReadTokens: 50, OutputTokens: 5000}}
	est, per, err := EstimateItems(pricer, hist, items)
	must(t, err)
	if est.Items != 8 || len(per) != 8 {
		t.Fatalf("items = %d per=%d", est.Items, len(per))
	}
	// 无历史：输入 84+16=100 token，输出按 MaxOutputTokens=1000
	noHist := 100*1e-6 + 1000*1e-5
	// 有历史：输入 100、输出 5000
	withHist := 100*1e-6 + 5000*1e-5
	if !closeTo(per[0], noHist) || !closeTo(per[2], withHist) || per[4] != 0 {
		t.Fatalf("per = %v", per)
	}
	if !closeTo(est.TotalCost, 2*noHist+2*withHist) {
		t.Fatalf("total = %v", est.TotalCost)
	}
	if est.FromHistory != 2 || !est.HighCostEffort {
		t.Fatalf("from history = %d high=%v", est.FromHistory, est.HighCostEffort)
	}
	if len(est.Unpriced) != 1 || est.Unpriced[0] != "free" {
		t.Fatalf("unpriced = %v", est.Unpriced)
	}
}

func closeTo(a, b float64) bool {
	d := a - b
	return d < 1e-12 && d > -1e-12
}

func TestBudgetHelpers(t *testing.T) {
	if !budgetReached(1, 1, -1) || budgetReached(0.5, 1, -1) || budgetReached(100, 0, -1) || !budgetReached(0.3, 0, 0.3) {
		t.Fatal("budgetReached")
	}
	ok := tally{passed: 1}
	if finalRunStatus(false, false, &ok) != storage.ModelEvalRunSucceeded ||
		finalRunStatus(true, false, &ok) != storage.ModelEvalRunCanceled ||
		finalRunStatus(false, true, &ok) != storage.ModelEvalRunBudgetExceeded {
		t.Fatal("final status")
	}
	if finalRunStatus(false, false, &tally{passed: 1, failed: 1}) != storage.ModelEvalRunPartial ||
		finalRunStatus(false, false, &tally{errored: 2}) != storage.ModelEvalRunFailed ||
		finalRunStatus(false, false, &tally{skipped: 2}) != storage.ModelEvalRunFailed {
		t.Fatal("final status mix")
	}
	if v, inc := computeTPS(100, 2000, ptr64(1000), true); v == nil || *v != 100 || inc {
		t.Fatal("stream tps")
	}
	if v, inc := computeTPS(100, 2000, nil, false); v == nil || *v != 50 || !inc {
		t.Fatal("non-stream tps")
	}
	if s, cut := truncateBytes("中文字", 4); s != "中" || !cut {
		t.Fatalf("truncate = %q", s)
	}
}

func ptr64(v int64) *int64 { return &v }

func TestDecideSeries_Dedupe(t *testing.T) {
	now := time.Now()
	agg := func(status string) *seriesAgg { return &seriesAgg{Key: "s", Model: "m", Status: status} }
	step := func(prev *storage.ModelEvalSeriesState, status, policy string) (storage.NotificationEvent, *storage.ModelEvalSeriesState) {
		ev, next := decideSeries(prev, agg(status), 1, 1, policy, now)
		return ev, &next
	}
	// on_change：首次通过只记基线；失败发一次；持续失败不重复；恢复发 recovered
	ev, st := step(nil, seriesPass, NotifyOnChange)
	if ev != "" {
		t.Fatalf("baseline pass sent %s", ev)
	}
	ev, st = step(st, seriesFail, NotifyOnChange)
	if ev != storage.EventModelEvalFailed || st.ConsecutiveFails != 1 {
		t.Fatalf("first fail: %s %+v", ev, st)
	}
	ev, st = step(st, seriesFail, NotifyOnChange)
	if ev != "" || st.ConsecutiveFails != 2 {
		t.Fatalf("repeat fail must be deduped: %s %+v", ev, st)
	}
	ev, st = step(st, seriesPass, NotifyOnChange)
	if ev != storage.EventModelEvalRecovered || st.ConsecutiveFails != 0 {
		t.Fatalf("recover: %s %+v", ev, st)
	}
	ev, _ = step(st, seriesPass, NotifyOnChange)
	if ev != "" {
		t.Fatalf("repeat pass sent %s", ev)
	}
	// 新序列首次就失败也要发
	if ev, _ := step(nil, seriesFail, NotifyOnChange); ev != storage.EventModelEvalFailed {
		t.Fatalf("new series fail: %s", ev)
	}
	// on_fail：每次失败都发
	ev, st = step(nil, seriesFail, NotifyOnFail)
	ev2, st := step(st, seriesFail, NotifyOnFail)
	ev3, _ := step(st, seriesPass, NotifyOnFail)
	if ev != storage.EventModelEvalFailed || ev2 != storage.EventModelEvalFailed || ev3 != storage.EventModelEvalRecovered {
		t.Fatalf("on_fail: %s %s %s", ev, ev2, ev3)
	}
	// never：不发送，但记录状态，切回 on_change 后持续失败不补发
	ev, st = step(nil, seriesFail, NotifyNever)
	if ev != "" || st.LastNotifiedStatus != seriesFail {
		t.Fatalf("never: %s %+v", ev, st)
	}
	if ev, _ := step(st, seriesFail, NotifyOnChange); ev != "" {
		t.Fatalf("after never: %s", ev)
	}
}

func TestAggregateSeries(t *testing.T) {
	res := []storage.ModelEvalResult{
		{Model: "m", CaseKey: "c", Protocol: "chat", Status: storage.ModelEvalResultPass},
		{Model: "m", CaseKey: "c", Protocol: "chat", Status: storage.ModelEvalResultError, ErrorMessage: "boom"},
		{Model: "m", CaseKey: "c", Protocol: "anthropic", Status: storage.ModelEvalResultPass},
		{Model: "m", CaseKey: "c", Protocol: "responses", Status: storage.ModelEvalResultPendingReview},
		{Model: "m", CaseKey: "c", Protocol: "responses", Status: storage.ModelEvalResultSkipped},
	}
	out := aggregateSeries(1, res)
	if len(out) != 2 || out[0].Status != seriesFail || out[0].Sample != "boom" || out[1].Status != seriesPass {
		t.Fatalf("aggregate = %+v", out)
	}
}

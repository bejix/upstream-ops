package modeleval

import (
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/bejix/upstream-ops/backend/notify"
	"github.com/bejix/upstream-ops/backend/storage"
)

const validPelicanHTML = `<!doctype html><html><head><style>@keyframes r{to{transform:rotate(1turn)}}</style></head>` +
	`<body><svg viewBox="0 0 10 10"><circle cx="5" cy="5" r="3"/></svg></body></html>`

func (e *testEnv) caseByKey(t *testing.T, key string) *storage.ModelEvalCase {
	t.Helper()
	c, err := e.store.FindCaseByKey(key)
	must(t, err)
	return c
}

func countEvents(evs []storage.NotificationEvent, want storage.NotificationEvent) int {
	n := 0
	for _, e := range evs {
		if e == want {
			n++
		}
	}
	return n
}

func TestHTMLJudge(t *testing.T) {
	j := htmlJudge{}
	cases := []struct {
		name, text, status string
		fenced             bool
	}{
		{"valid", "  \n" + validPelicanHTML + "\n\n", storage.ModelEvalResultPendingReview, false},
		{"fenced", "```html\n" + validPelicanHTML + "\n```", storage.ModelEvalResultPendingReview, true},
		{"fenced-no-lang", "```\n" + validPelicanHTML + "\n```\n", storage.ModelEvalResultPendingReview, true},
		{"style-attr", `<html><body><div style="color:red">x</div></body></html>`, storage.ModelEvalResultPendingReview, false},
		{"missing-close", `<!DOCTYPE html><html><body><svg></svg></body>`, storage.ModelEvalResultFail, false},
		{"no-style", `<html><body>hi</body></html>`, storage.ModelEvalResultFail, false},
		{"plain-text", "一只鹈鹕骑着自行车。", storage.ModelEvalResultFail, false},
		{"htmlx-not-html", `<htmlx style=""></html>`, storage.ModelEvalResultFail, false},
	}
	for _, c := range cases {
		v, err := j.Judge(nil, nil, []ModelOutput{{Text: c.text, Reasoning: validPelicanHTML}})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if v.Status != c.status || v.Detail["fenced"] != c.fenced {
			t.Fatalf("%s: status=%s fenced=%v detail=%v", c.name, v.Status, v.Detail["fenced"], v.Detail)
		}
		if c.fenced && v.Detail["warning"] == nil {
			t.Fatalf("%s: fenced output should carry a warning", c.name)
		}
		if v.NeedsReview != (c.status == storage.ModelEvalResultPendingReview) {
			t.Fatalf("%s: needs_review=%v", c.name, v.NeedsReview)
		}
	}
	// reasoning 里有完整 HTML 也不算：只看最终回答
	v, _ := j.Judge(nil, nil, []ModelOutput{{Text: "好的", Reasoning: validPelicanHTML}})
	if v.Status != storage.ModelEvalResultFail {
		t.Fatal("reasoning must not be judged")
	}
}

func TestBuiltinPelicanAndFingerprintPrompts(t *testing.T) {
	want := "请生成一个完整、可直接在浏览器打开的 HTML 作品：一只鹈鹕在日出时分骑自行车穿过安静的城市。必须包含可见的鹈鹕、自行车、城市和日出元素，并使用内联 CSS 或 SVG 制作动画。只输出完整 HTML 源码，不要解释过程，不要使用 Markdown 代码围栏。"
	p := builtinByKey(PelicanCaseKey)
	if p == nil || p.Prompt != want || p.PromptSHA256 != SHA256Hex(want) {
		t.Fatal("pelican prompt must match the given text verbatim")
	}
	if p.Description != "回答应是完整 HTML。生成后会在隔离预览中人工复核；脚本、表单、导航和外部资源不会执行。" {
		t.Fatalf("pelican description: %q", p.Description)
	}
	must(t, verifyBuiltinDefinitions())
	for _, key := range []string{PelicanCaseKey, FingerprintCaseKey} {
		c := builtinByKey(key)
		must(t, VerifyCasePrompt(c))
		c.Prompt += " "
		if err := VerifyCasePrompt(c); !errors.Is(err, ErrPromptTampered) {
			t.Fatalf("%s tamper: %v", key, err)
		}
	}
}

func TestPreviewSanitize(t *testing.T) {
	src := `<!doctype html><html><head><meta http-equiv="refresh" content="0;url=https://evil"><base href="https://evil/">` +
		`<link rel="stylesheet" href="https://evil/x.css"><script>parent.document.title='pwned'</script></head>` +
		`<body onload="alert(1)"><a href="https://evil" target="_top">x</a><img src="https://evil/p.png" onerror="x()">` +
		`<img src="data:image/png;base64,AAAA"><svg><script>alert(2)</script><use href="#g"/><a xlink:href="javascript:alert(3)">y</a></svg>` +
		`<form action="https://evil"><button formaction="https://evil">b</button></form><iframe src="https://evil"></iframe>` +
		`<object data="x.swf"></object><div style="animation:r 1s infinite">ok</div></body></html>`
	out, truncated := SanitizePreviewHTML(src)
	if truncated {
		t.Fatal("small input must not be truncated")
	}
	lower := strings.ToLower(out)
	for _, bad := range []string{"<script", "pwned", "alert(", "refresh", "<base", "<link", "onload", "onerror", "https://evil", "target=", "<iframe", "<object", "javascript:", "formaction"} {
		if strings.Contains(lower, bad) {
			t.Fatalf("sanitized output still contains %q:\n%s", bad, out)
		}
	}
	for _, keep := range []string{"data:image/png;base64,aaaa", `href="#g"`, "animation:r 1s infinite", "<svg"} {
		if !strings.Contains(lower, keep) {
			t.Fatalf("sanitized output lost %q:\n%s", keep, out)
		}
	}
	head := strings.Index(lower, "<head>")
	meta := strings.Index(lower, `<meta http-equiv="content-security-policy"`)
	if head < 0 || meta != head+len("<head>") {
		t.Fatalf("CSP meta must be the first child of head:\n%s", out)
	}

	big := "<html><body>" + strings.Repeat("<p>鹈鹕</p>", 40000) + "</body></html>"
	out, truncated = SanitizePreviewHTML(big)
	if !truncated || !strings.Contains(out, "已截断") {
		t.Fatal("oversized preview must be truncated and marked")
	}
}

func TestPreviewWrapperSandbox(t *testing.T) {
	inner, _ := SanitizePreviewHTML(`<html><body><p title='"><script>alert(1)</script>'>x</p></body></html>`)
	page, err := RenderPreviewPage(inner)
	must(t, err)
	if !strings.Contains(page, `<iframe sandbox="" `) || !strings.Contains(page, `srcdoc="`) {
		t.Fatalf("wrapper must use sandbox=\"\" + srcdoc:\n%s", page)
	}
	for _, bad := range []string{"allow-scripts", "allow-same-origin", "allow-forms", "allow-top-navigation", "<script", "<p "} {
		if strings.Contains(page, bad) {
			t.Fatalf("wrapper contains %q (model HTML must stay escaped inside srcdoc):\n%s", bad, page)
		}
	}
	if PreviewCSP != "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; frame-ancestors 'self'" {
		t.Fatalf("CSP changed: %s", PreviewCSP)
	}
}

func TestReview_StateFlowAndNotifyDedupe(t *testing.T) {
	env := newTestEnv(t)
	pel := env.caseByKey(t, PelicanCaseKey)
	p := env.plan(t, PlanInput{Name: "html", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{pel.ID}, Protocols: []string{ProtocolChat},
	}, NotifyPolicy: NotifyOnChange})

	env.upstream.set(validPelicanHTML, 50)
	run1, res1 := env.runPlan(t, p.ID)
	if run1.Status != storage.ModelEvalRunSucceeded || run1.PendingReview != 1 || len(res1) != 1 {
		t.Fatalf("run1=%+v", run1)
	}
	r1 := res1[0]
	if r1.Status != storage.ModelEvalResultPendingReview || !r1.NeedsReview {
		t.Fatalf("result=%+v", r1)
	}
	if got := env.notifier.events(); !slices.Equal(got, []storage.NotificationEvent{storage.EventModelEvalReviewPending}) {
		t.Fatalf("first pending should notify once: %v", got)
	}

	// 还没复核就再跑一次：同一序列已通知过，不重复发
	run2, res2 := env.runPlan(t, p.ID)
	if run2.PendingReview != 1 || countEvents(env.notifier.events(), storage.EventModelEvalReviewPending) != 1 {
		t.Fatalf("pending must be deduped per series: %v", env.notifier.events())
	}
	r2 := res2[0]

	// 非待复核项不能复核；评分越界拒绝
	if _, err := env.runner.Review(r2.ID, ReviewInput{Passed: true, Score: ptrInt(6)}, "admin"); err == nil {
		t.Fatal("score 6 must be rejected")
	}

	// 复核旧运行：只改结果与运行计数，不改序列状态（最新运行是 run2）
	got, err := env.runner.Review(r1.ID, ReviewInput{Passed: false, Score: ptrInt(2), Note: "没有自行车"}, "alice")
	must(t, err)
	if got.Status != storage.ModelEvalResultFail || got.ReviewedBy != "alice" || got.ReviewedAt == nil || *got.ReviewScore != 2 || got.ReviewNote != "没有自行车" || got.ReviewPassed == nil || *got.ReviewPassed {
		t.Fatalf("reviewed=%+v", got)
	}
	if r, _ := env.store.FindRun(run1.ID); r.PendingReview != 0 || r.Failed != 1 {
		t.Fatalf("run1 recount=%+v", r)
	}
	if countEvents(env.notifier.events(), storage.EventModelEvalFailed) != 0 {
		t.Fatal("reviewing an older run must not change the series")
	}
	// 重复复核冲突
	if _, err := env.runner.Review(r1.ID, ReviewInput{Passed: true}, "bob"); !errors.Is(err, storage.ErrReviewConflict) {
		t.Fatalf("double review: %v", err)
	}

	// 复核最新运行为不通过：序列 pass→fail，发 failed
	_, err = env.runner.Review(r2.ID, ReviewInput{Passed: false}, "alice")
	must(t, err)
	if countEvents(env.notifier.events(), storage.EventModelEvalFailed) != 1 {
		t.Fatalf("review fail should notify failed: %v", env.notifier.events())
	}
	st, _ := env.store.FindSeriesState(r2.SeriesKey)
	if st == nil || st.LastStatus != seriesFail || st.LastRunID != run2.ID || st.ReviewNotified {
		t.Fatalf("series after review=%+v", st)
	}

	// 撤销后改判通过：fail→pass，发 recovered
	undone, err := env.runner.UndoReview(r2.ID)
	must(t, err)
	if undone.Status != storage.ModelEvalResultPendingReview || undone.ReviewedAt != nil || undone.ReviewedBy != "" || undone.ReviewScore != nil {
		t.Fatalf("undo=%+v", undone)
	}
	if r, _ := env.store.FindRun(run2.ID); r.PendingReview != 1 || r.Failed != 0 {
		t.Fatalf("run2 after undo=%+v", r)
	}
	if _, err := env.runner.UndoReview(r2.ID); err == nil {
		t.Fatal("undo on unreviewed result must fail")
	}
	_, err = env.runner.Review(r2.ID, ReviewInput{Passed: true, Score: ptrInt(5)}, "alice")
	must(t, err)
	evs := env.notifier.events()
	if countEvents(evs, storage.EventModelEvalRecovered) != 1 || countEvents(evs, storage.EventModelEvalFailed) != 1 {
		t.Fatalf("undo + pass should recover once: %v", evs)
	}
	pending, _, _ := env.store.ListPendingReviews(storage.ModelEvalReviewQuery{})
	if len(pending) != 0 {
		t.Fatalf("pending list should be empty: %d", len(pending))
	}

	// 待复核清空后重置去重标记：下一次运行再发一条汇总
	run3, _ := env.runPlan(t, p.ID)
	if countEvents(env.notifier.events(), storage.EventModelEvalReviewPending) != 2 {
		t.Fatalf("new pending after reset should notify: %v", env.notifier.events())
	}
	list, total, err := env.store.ListPendingReviews(storage.ModelEvalReviewQuery{PlanID: p.ID})
	must(t, err)
	if total != 1 || len(list) != 1 || list[0].RunID != run3.ID {
		t.Fatalf("pending list=%d/%d", len(list), total)
	}
}

func TestReview_PendingSummaryOnePerRun(t *testing.T) {
	env := newTestEnv(t)
	pel := env.caseByKey(t, PelicanCaseKey)
	p := env.plan(t, PlanInput{Name: "many", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model", "test-model-b"}, CaseIDs: []uint{pel.ID},
		Protocols: []string{ProtocolChat, ProtocolResponses}, Repeat: 2,
	}, NotifyPolicy: NotifyOnChange})
	env.upstream.set("```html\n"+validPelicanHTML+"\n```", 50)
	run, results := env.runPlan(t, p.ID)
	pending := 0
	for _, r := range results {
		if r.Status == storage.ModelEvalResultPendingReview {
			pending++
			if !strings.Contains(r.Warning, "代码围栏") {
				t.Fatalf("fenced output should warn: %q", r.Warning)
			}
		}
	}
	if pending == 0 || run.PendingReview != pending || run.Warnings < pending {
		t.Fatalf("run=%+v pending=%d", run, pending)
	}
	msgs := env.notifier.messages()
	n := 0
	for _, m := range msgs {
		if m.Event == storage.EventModelEvalReviewPending {
			n++
			if m.Extra["pending"] != pending || !strings.Contains(m.Body, "等待人工复核") {
				t.Fatalf("summary=%+v", m)
			}
		}
	}
	if n != 1 {
		t.Fatalf("want exactly one review_pending summary per run, got %d", n)
	}

	// NotifyNever 不发
	p2 := env.plan(t, PlanInput{Name: "never", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{pel.ID}, Protocols: []string{ProtocolChat},
	}, NotifyPolicy: NotifyNever})
	before := len(env.notifier.events())
	env.runPlan(t, p2.ID)
	if len(env.notifier.events()) != before {
		t.Fatal("never policy must not notify")
	}

	// 纯文本：fail，不产生待复核
	env.upstream.set("我无法生成 HTML", 10)
	run, results = env.runPlan(t, p2.ID)
	if run.Failed != 1 || results[0].Status != storage.ModelEvalResultFail || results[0].NeedsReview {
		t.Fatalf("plain text run=%+v", run)
	}
}

func TestFingerprintPlan_MismatchNotifyDedupe(t *testing.T) {
	env := newTestEnv(t)
	dir := t.TempDir()
	writeDubiasFixture(t, dir)
	SetDubiasLoader(NewDubiasLoader(DubiasDataConfig{Dir: dir}))
	defer SetDubiasLoader(nil)

	env.upstream.set(fakeModelReply(rand.New(rand.NewPCG(9, 9)), 340), 900)
	fp := env.caseByKey(t, FingerprintCaseKey)

	// 未填期望：info，不计入失败
	infoPlan := env.plan(t, PlanInput{Name: "fp-info", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{fp.ID}, Protocols: []string{ProtocolChat},
	}})
	run, results := env.runPlan(t, infoPlan.ID)
	if run.Status != storage.ModelEvalRunSucceeded || run.Info != 1 || results[0].Status != storage.ModelEvalResultInfo || results[0].FingerprintTop1 == "" {
		t.Fatalf("info run=%+v result=%+v", run, results[0])
	}
	if calls := env.upstream.snapshot(); len(calls) != 3 {
		t.Fatalf("fingerprint should send 3 challenges through the gateway, got %d", len(calls))
	}
	if results[0].InputTokens == 0 || results[0].RequestID == "" {
		t.Fatalf("usage should be recorded: %+v", results[0])
	}
	if len(env.notifier.events()) != 0 {
		t.Fatalf("info must not notify: %v", env.notifier.events())
	}

	// 期望一个不存在的族：fail + fingerprint_mismatch + failed；再跑一次去重
	bad := env.plan(t, PlanInput{Name: "fp-bad", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{fp.ID}, Protocols: []string{ProtocolChat},
		FingerprintExpect: []string{"no-such-family"},
	}, NotifyPolicy: NotifyOnChange})
	run, results = env.runPlan(t, bad.ID)
	if run.Status != storage.ModelEvalRunFailed || results[0].Status != storage.ModelEvalResultFail {
		t.Fatalf("mismatch run=%+v", run)
	}
	evs := env.notifier.events()
	if countEvents(evs, storage.EventModelEvalFingerprintMismatch) != 1 || countEvents(evs, storage.EventModelEvalFailed) != 1 {
		t.Fatalf("mismatch events: %v", evs)
	}
	env.runPlan(t, bad.ID)
	if countEvents(env.notifier.events(), storage.EventModelEvalFingerprintMismatch) != 1 {
		t.Fatalf("mismatch must be deduped: %v", env.notifier.events())
	}
	st, _ := env.store.FindSeriesState(results[0].SeriesKey)
	if st == nil || st.LastFingerprint != "mismatch" {
		t.Fatalf("series=%+v", st)
	}

	// 改成期望 Top-1 的族：match，序列恢复
	top1 := results[0].FingerprintTop1
	family := ""
	for _, m := range fixtureModels {
		if m.ID == top1 {
			family = m.Family
		}
	}
	plan, _ := env.store.FindPlan(bad.ID)
	spec := SpecFromPlan(plan)
	spec.FingerprintExpect = []string{family}
	must(t, ApplyPlanInput(plan, PlanInput{Name: plan.Name, RunSpec: spec, NotifyPolicy: NotifyOnChange}, PlanDeps{Keys: env.keys, Cases: env.store}, plan.CreatedAt))
	must(t, env.store.SavePlan(plan))
	run, results = env.runPlan(t, bad.ID)
	if results[0].Status != storage.ModelEvalResultPass {
		t.Fatalf("expect %s should pass: %+v", family, results[0])
	}
	if countEvents(env.notifier.events(), storage.EventModelEvalRecovered) != 1 {
		t.Fatalf("match should recover: %v", env.notifier.events())
	}
	st, _ = env.store.FindSeriesState(results[0].SeriesKey)
	if st.LastFingerprint != "match" {
		t.Fatalf("series=%+v", st)
	}
	_ = run

	// 数据缺失：明确报错，不静默通过
	SetDubiasLoader(NewDubiasLoader(DubiasDataConfig{Dir: t.TempDir()}))
	run, results = env.runPlan(t, infoPlan.ID)
	if results[0].Status != storage.ModelEvalResultError || !strings.Contains(results[0].ErrorMessage, "dubias 参考数据不可用") {
		t.Fatalf("missing data result=%+v", results[0])
	}
	if run.Status != storage.ModelEvalRunFailed {
		t.Fatalf("missing data run=%+v", run)
	}
}

func ptrInt(v int) *int { return &v }

func (n *recordingNotifier) messages() []notify.Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]notify.Message(nil), n.msgs...)
}

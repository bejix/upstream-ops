package modeleval

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bejix/upstream-ops/backend/storage"
)

func (e *testEnv) candy(t *testing.T) *storage.ModelEvalCase {
	t.Helper()
	c, err := e.store.FindCaseByKey(CandyCaseKey)
	must(t, err)
	return c
}

func (e *testEnv) plan(t *testing.T, in PlanInput) *storage.ModelEvalPlan {
	t.Helper()
	p := &storage.ModelEvalPlan{}
	must(t, ApplyPlanInput(p, in, PlanDeps{Keys: e.keys, Cases: e.store}, time.Now()))
	must(t, e.store.CreatePlan(p))
	return p
}

func (e *testEnv) runPlan(t *testing.T, planID uint) (*storage.ModelEvalRun, []storage.ModelEvalResult) {
	t.Helper()
	p, err := e.store.FindPlan(planID)
	must(t, err)
	run, err := e.runner.StartPlan(p, storage.ModelEvalTriggerManual)
	if err != nil {
		t.Fatalf("start plan: %v", err)
	}
	final := e.waitRun(t, run.ID)
	results, err := e.store.ListResults(run.ID)
	must(t, err)
	return final, results
}

func TestRunner_PlanRunJudgeAndNotifyDedupe(t *testing.T) {
	env := newTestEnv(t)
	candy := env.candy(t)
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{candy.ID},
		Protocols: []string{ProtocolChat, ProtocolAnthropic}, Efforts: []string{"low", "high"},
	}, NotifyPolicy: NotifyOnChange})

	run, results := env.runPlan(t, p.ID)
	if run.Status != storage.ModelEvalRunSucceeded || run.Total != 4 || run.Done != 4 || run.Passed != 4 {
		t.Fatalf("run = %+v", run)
	}
	if run.ActualCost <= 0 || run.OutputTokens <= 0 || run.FinishedAt == nil {
		t.Fatalf("run cost/tokens = %+v", run)
	}
	for _, r := range results {
		if r.RequestID == "" || r.InputTokens == 0 || r.OutputTokens == 0 || r.DurationMS < 0 || r.ActualCost <= 0 || r.AttemptCount != 1 {
			t.Fatalf("result fields missing: %+v", r)
		}
		// Anthropic thinking 预算不会写入用量日志的强度字段，回读为空且不提示
		if r.ReasoningEffort == "" || (r.Protocol != ProtocolAnthropic && r.EffortEcho != r.ReasoningEffort) || r.EffortMismatch || r.Warning != "" {
			t.Fatalf("effort fields: req=%q echo=%q mismatch=%v warn=%q", r.ReasoningEffort, r.EffortEcho, r.EffortMismatch, r.Warning)
		}
		if r.Protocol == ProtocolChat && (r.FirstTokenMS == nil || r.ClientFirstTokenMS == nil || r.TPS == nil) {
			t.Fatalf("stream timing missing: %+v", r)
		}
		if r.UpstreamModel != "test-model" || r.ProviderName != "p" {
			t.Fatalf("upstream info: %+v", r)
		}
	}
	if ev := env.notifier.events(); len(ev) != 0 {
		t.Fatalf("baseline pass must not notify: %v", ev)
	}

	// 答案变成 121：失败，每个序列合并成一条通知（按模型）
	env.upstream.set("答案是 121", 20)
	run, results = env.runPlan(t, p.ID)
	if run.Status != storage.ModelEvalRunFailed || run.Failed != 4 {
		t.Fatalf("fail run = %+v", run)
	}
	var verdict Verdict
	must(t, json.Unmarshal([]byte(results[0].Verdict), &verdict))
	if verdict.Status != storage.ModelEvalResultFail {
		t.Fatalf("verdict = %+v", verdict)
	}
	if ev := env.notifier.events(); !slices.Equal(ev, []storage.NotificationEvent{storage.EventModelEvalFailed}) {
		t.Fatalf("after fail events = %v", ev)
	}
	msg := env.notifier.msgs[0]
	if msg.ChannelID != 0 || msg.ModelName != "test-model" || msg.Extra["run_id"] != run.ID || msg.Extra["plan_id"] != p.ID {
		t.Fatalf("message = %+v", msg)
	}
	// 持续失败不重复发
	env.runPlan(t, p.ID)
	if ev := env.notifier.events(); len(ev) != 1 {
		t.Fatalf("repeat fail must dedupe: %v", ev)
	}
	// 恢复
	env.upstream.set("21", 20)
	env.runPlan(t, p.ID)
	if ev := env.notifier.events(); !slices.Equal(ev, []storage.NotificationEvent{storage.EventModelEvalFailed, storage.EventModelEvalRecovered}) {
		t.Fatalf("after recover events = %v", ev)
	}
}

func TestRunner_NotifyAlwaysSendsRunCompleted(t *testing.T) {
	env := newTestEnv(t)
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{env.candy(t).ID}, Protocols: []string{ProtocolResponses},
	}, NotifyPolicy: NotifyAlways})
	env.runPlan(t, p.ID)
	env.runPlan(t, p.ID)
	want := []storage.NotificationEvent{storage.EventModelEvalRunCompleted, storage.EventModelEvalRunCompleted}
	if ev := env.notifier.events(); !slices.Equal(ev, want) {
		t.Fatalf("events = %v", ev)
	}
}

func TestRunner_RejectsOverEstimate(t *testing.T) {
	env := newTestEnv(t)
	candy := env.candy(t)
	spec := RunSpec{GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{candy.ID}, Protocols: []string{ProtocolChat}, MaxCostUSD: 0.0001}
	_, err := env.runner.Start(StartOptions{Spec: spec})
	var berr *BudgetError
	if !errors.As(err, &berr) || berr.Scope != "run" || berr.Estimate <= spec.MaxCostUSD {
		t.Fatalf("err = %v", err)
	}
	// 每日预算
	must(t, env.store.SaveSettings(&storage.ModelEvalSettings{DailyBudgetUSD: 0.0001, MaxItemsPerRun: 50}))
	spec.MaxCostUSD = 0
	_, err = env.runner.Start(StartOptions{Spec: spec})
	if !errors.As(err, &berr) || berr.Scope != "daily" {
		t.Fatalf("daily err = %v", err)
	}
	// 组合数上限
	must(t, env.store.SaveSettings(&storage.ModelEvalSettings{MaxItemsPerRun: 3}))
	spec.Repeat = 4
	_, err = env.runner.Start(StartOptions{Spec: spec})
	var tooMany *ErrTooManyItems
	if !errors.As(err, &tooMany) {
		t.Fatalf("too many err = %v", err)
	}
	if n := len(env.upstream.snapshot()); n != 0 {
		t.Fatalf("rejected runs must not call upstream: %d", n)
	}
}

func TestRunner_BudgetExceededSkipsRemaining(t *testing.T) {
	env := newTestEnv(t)
	c := env.customCase(t, "cheap", 10, false)
	// 预估：输出 10 token；实际：上游报 100000 输出 token（$1）
	env.upstream.set("21", 100000)
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{c.ID}, Protocols: []string{ProtocolChat},
		Repeat: 3, Concurrency: 1, MaxCostUSD: 0.5,
	}, NotifyPolicy: NotifyOnChange})
	run, results := env.runPlan(t, p.ID)
	if run.Status != storage.ModelEvalRunBudgetExceeded || run.Passed != 1 || run.Skipped != 2 {
		t.Fatalf("run = %+v", run)
	}
	if len(results) != 3 || results[1].Status != storage.ModelEvalResultSkipped || results[2].Status != storage.ModelEvalResultSkipped {
		t.Fatalf("results = %+v", results)
	}
	if !slices.Contains(env.notifier.events(), storage.EventModelEvalBudgetExceeded) {
		t.Fatalf("events = %v", env.notifier.events())
	}
	if n := len(env.upstream.snapshot()); n != 1 {
		t.Fatalf("upstream calls = %d", n)
	}
}

func TestRunner_CancelSkipsRemaining(t *testing.T) {
	env := newTestEnv(t)
	c := env.customCase(t, "slow", 10, true)
	env.upstream.mu.Lock()
	env.upstream.delay = 5 * time.Second
	env.upstream.mu.Unlock()
	run, err := env.runner.Start(StartOptions{Spec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{c.ID}, Protocols: []string{ProtocolChat},
		Repeat: 3, Concurrency: 1,
	}})
	must(t, err)
	time.Sleep(200 * time.Millisecond)
	ok, err := env.runner.Cancel(run.ID)
	if err != nil || !ok {
		t.Fatalf("cancel: %v %v", ok, err)
	}
	final := env.waitRun(t, run.ID)
	if final.Status != storage.ModelEvalRunCanceled || final.Done != 3 || final.Skipped != 3 || final.Errored != 0 {
		t.Fatalf("run = %+v", final)
	}
	results, err := env.store.ListResults(run.ID)
	must(t, err)
	for _, r := range results {
		want := "skipped"
		if r.RepeatIndex == 0 {
			want = "canceled" // 执行中的那一项随 ctx 取消中止
		}
		if r.ErrorType != want {
			t.Fatalf("result #%d error type = %q, want %q", r.RepeatIndex, r.ErrorType, want)
		}
	}
}

func TestRunner_ConsecutiveFailsDisablePlan(t *testing.T) {
	env := newTestEnv(t)
	env.upstream.set("29", 20)
	cron := "0 * * * *"
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{env.candy(t).ID}, Protocols: []string{ProtocolChat},
	}, CronSpec: cron, NotifyPolicy: NotifyOnChange, ConsecutiveFailLimit: 2})
	if p.NextRunAt == nil {
		t.Fatal("enabled cron plan must have next_run_at")
	}
	env.runPlan(t, p.ID)
	env.runPlan(t, p.ID)
	got, err := env.store.FindPlan(p.ID)
	must(t, err)
	if got.Enabled || got.NextRunAt != nil || got.ConsecutiveFails != 2 || got.DisabledReason == "" {
		t.Fatalf("plan = %+v", got)
	}
	// 重新启用：清零计数并重算下次时间
	must(t, SetPlanEnabled(got, true, got.Enabled, time.Now()))
	if got.ConsecutiveFails != 0 || got.DisabledReason != "" || got.NextRunAt == nil {
		t.Fatalf("re-enable = %+v", got)
	}
}

// ---------- 调度器 ----------

func TestClaimPlanRun_OnlyOneWins(t *testing.T) {
	env := newTestEnv(t)
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"m"}, CaseIDs: []uint{env.candy(t).ID}, Protocols: []string{ProtocolChat},
	}, CronSpec: "*/15 * * * *"})
	p, err := env.store.FindPlan(p.ID)
	must(t, err)
	expected := *p.NextRunAt
	next := expected.Add(15 * time.Minute)
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := env.store.ClaimPlanRun(p.ID, expected, &next, time.Now())
			if err != nil {
				t.Error(err)
			}
			if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("wins = %d", wins)
	}
}

func TestScheduler_FiresOnceAndCatchesUpOnce(t *testing.T) {
	env := newTestEnv(t)
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{env.candy(t).ID}, Protocols: []string{ProtocolChat},
	}, CronSpec: "*/15 * * * *", Timezone: "Asia/Shanghai", NotifyPolicy: NotifyNever})
	// 模拟停机 3 小时：next_run_at 拨到过去（错过 12 次）
	past := normalizeScheduleTime(time.Now().Add(-3 * time.Hour))
	must(t, env.store.UpdatePlanFields(p.ID, map[string]any{"next_run_at": past}))

	// 两个实例同时扫描
	s1 := NewScheduler(env.store, env.runner, env.runner.log)
	s2 := NewScheduler(env.store, env.runner, env.runner.log)
	var wg sync.WaitGroup
	for _, s := range []*Scheduler{s1, s2} {
		wg.Add(1)
		go func(s *Scheduler) { defer wg.Done(); s.Tick() }(s)
	}
	wg.Wait()
	env.runner.Wait()
	s1.Tick()
	env.runner.Wait()

	runs, total, err := env.store.ListRuns(storage.ModelEvalRunQuery{PlanID: p.ID})
	must(t, err)
	if total != 1 || runs[0].Trigger != storage.ModelEvalTriggerSchedule || runs[0].Status != storage.ModelEvalRunSucceeded {
		t.Fatalf("runs = %d %+v", total, runs)
	}
	got, err := env.store.FindPlan(p.ID)
	must(t, err)
	if got.NextRunAt == nil || !got.NextRunAt.After(time.Now()) || got.NextRunAt.Sub(time.Now()) > 15*time.Minute {
		t.Fatalf("next_run_at = %v", got.NextRunAt)
	}
	if got.LastRunID != runs[0].ID {
		t.Fatalf("last_run_id = %d", got.LastRunID)
	}
}

func TestScheduler_SkipsWhenPreviousRunActive(t *testing.T) {
	env := newTestEnv(t)
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{env.candy(t).ID}, Protocols: []string{ProtocolChat},
	}, CronSpec: "0 * * * *"})
	id := p.ID
	now := time.Now()
	busy := &storage.ModelEvalRun{PlanID: &id, Trigger: storage.ModelEvalTriggerManual, Status: storage.ModelEvalRunRunning, HeartbeatAt: &now}
	must(t, env.store.CreateRun(busy))
	must(t, env.store.UpdatePlanFields(p.ID, map[string]any{"next_run_at": normalizeScheduleTime(now.Add(-time.Minute))}))
	NewScheduler(env.store, env.runner, env.runner.log).Tick()
	env.runner.Wait()
	_, total, err := env.store.ListRuns(storage.ModelEvalRunQuery{PlanID: p.ID})
	must(t, err)
	if total != 1 {
		t.Fatalf("busy plan must be skipped, runs = %d", total)
	}
	got, _ := env.store.FindPlan(p.ID)
	if got.NextRunAt == nil || !got.NextRunAt.After(now) {
		t.Fatalf("next_run_at must still advance: %v", got.NextRunAt)
	}
}

func TestScheduler_BudgetBlockedRecordsRunAndDisables(t *testing.T) {
	env := newTestEnv(t)
	p := env.plan(t, PlanInput{Name: "p", RunSpec: RunSpec{
		GatewayKeyID: env.key.ID, Models: []string{"test-model"}, CaseIDs: []uint{env.candy(t).ID}, Protocols: []string{ProtocolChat},
		MaxCostUSD: 0.0001,
	}, CronSpec: "0 * * * *", NotifyPolicy: NotifyOnChange})
	must(t, env.store.UpdatePlanFields(p.ID, map[string]any{"next_run_at": normalizeScheduleTime(time.Now().Add(-time.Minute))}))
	NewScheduler(env.store, env.runner, env.runner.log).Tick()
	runs, total, err := env.store.ListRuns(storage.ModelEvalRunQuery{PlanID: p.ID})
	must(t, err)
	if total != 1 || runs[0].Status != storage.ModelEvalRunBudgetExceeded || runs[0].Error == "" {
		t.Fatalf("runs = %+v", runs)
	}
	got, _ := env.store.FindPlan(p.ID)
	if got.Enabled || got.NextRunAt != nil {
		t.Fatalf("plan must be disabled: %+v", got)
	}
	if !slices.Equal(env.notifier.events(), []storage.NotificationEvent{storage.EventModelEvalBudgetExceeded}) {
		t.Fatalf("events = %v", env.notifier.events())
	}
}

func TestScheduler_FailsStaleRuns(t *testing.T) {
	env := newTestEnv(t)
	old := time.Now().Add(-10 * time.Minute)
	stale := &storage.ModelEvalRun{Trigger: storage.ModelEvalTriggerManual, Status: storage.ModelEvalRunRunning, HeartbeatAt: &old}
	must(t, env.store.CreateRun(stale))
	must(t, env.db.Model(stale).Update("created_at", old).Error)
	NewScheduler(env.store, env.runner, env.runner.log).Tick()
	got, _ := env.store.FindRun(stale.ID)
	if got.Status != storage.ModelEvalRunFailed || got.FinishedAt == nil {
		t.Fatalf("stale run = %+v", got)
	}
}

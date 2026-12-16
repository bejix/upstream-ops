package modeleval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/bejix/upstream-ops/backend/notify"
	"github.com/bejix/upstream-ops/backend/storage"
)

// 调度参数。
const (
	defaultScanInterval = 30 * time.Second
	// staleRunAfter 心跳超过该时长未更新的未结束运行视为执行实例已退出（心跳间隔 15 秒）。
	staleRunAfter = 2 * time.Minute
)

// Scheduler 模型测试计划调度器，独立于 runtimeconfig 重建的全局调度器，在 main 里单独启停。
//
// 每 30 秒扫描 next_run_at 已到期的启用计划，用条件 UPDATE（next_run_at 仍等于读到的值）抢占，
// 兼容 MySQL 多实例；下一次时间总是从「现在」起算，因此停机期间错过的多次执行最多补跑 1 次。
// 上一次运行未结束时本次跳过（时间照常推进）。
type Scheduler struct {
	store    *storage.ModelEvals
	runner   *Runner
	log      *slog.Logger
	interval time.Duration
	now      func() time.Time

	mu      sync.Mutex
	stop    chan struct{}
	done    chan struct{}
	running bool
}

// NewScheduler 构造调度器。
func NewScheduler(store *storage.ModelEvals, runner *Runner, log *slog.Logger) *Scheduler {
	if log == nil {
		log = slog.Default()
	}
	return &Scheduler{store: store, runner: runner, log: log, interval: defaultScanInterval, now: time.Now}
}

// Start 启动后台扫描（重复调用无副作用）。启动时立即扫描一次。
func (s *Scheduler) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running {
		return
	}
	s.running = true
	s.stop = make(chan struct{})
	s.done = make(chan struct{})
	go s.loop(s.stop, s.done)
}

// Stop 停止扫描并等待当前一轮结束（不会取消已启动的运行，运行由 Runner.Shutdown 收尾）。
func (s *Scheduler) Stop() {
	s.mu.Lock()
	if !s.running {
		s.mu.Unlock()
		return
	}
	s.running = false
	stop, done := s.stop, s.done
	s.mu.Unlock()
	close(stop)
	<-done
}

func (s *Scheduler) loop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	s.Tick()
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			s.Tick()
		}
	}
}

// Tick 执行一轮：收尾心跳超时的运行，然后触发到期计划。
func (s *Scheduler) Tick() {
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Error("model eval scheduler panic", "panic", rec)
		}
	}()
	now := s.now()
	if n, err := s.store.FailStaleRuns(now.Add(-staleRunAfter), now); err != nil {
		s.log.Warn("model eval fail stale runs failed", "err", err)
	} else if n > 0 {
		s.log.Warn("model eval stale runs marked failed", "rows", n)
	}
	plans, err := s.store.ListDuePlans(now)
	if err != nil {
		s.log.Warn("model eval list due plans failed", "err", err)
		return
	}
	for i := range plans {
		s.fire(&plans[i], now)
	}
}

// fire 抢占并触发一个到期计划。
func (s *Scheduler) fire(plan *storage.ModelEvalPlan, now time.Time) {
	if plan.NextRunAt == nil {
		return
	}
	expected := *plan.NextRunAt
	var next *time.Time
	nextAt, cronErr := NextRunTime(plan.CronSpec, plan.Timezone, now)
	if cronErr == nil {
		next = &nextAt
	}
	claimed, err := s.store.ClaimPlanRun(plan.ID, expected, next, now)
	if err != nil {
		s.log.Warn("model eval claim plan failed", "plan_id", plan.ID, "err", err)
		return
	}
	if !claimed {
		return // 其它实例已抢到，或计划刚被修改
	}
	if cronErr != nil {
		reason := "定时配置无效，已停用：" + cronErr.Error()
		s.disable(plan.ID, reason)
		s.log.Warn("model eval plan cron invalid, disabled", "plan_id", plan.ID, "err", cronErr)
		return
	}
	plan.NextRunAt = next
	_, err = s.runner.StartPlan(plan, storage.ModelEvalTriggerSchedule)
	if err == nil {
		return
	}
	var berr *BudgetError
	switch {
	case errors.Is(err, ErrPlanBusy):
		s.log.Info("model eval plan still running, skip this schedule", "plan_id", plan.ID)
	case errors.As(err, &berr):
		// 单次上限：组合与价格不变时每次都会超，停用计划；每日预算：次日自动恢复，不停用
		disabled := berr.Scope == "run"
		msg := berr.Error() + "，本次定时运行未启动"
		if disabled {
			s.disable(plan.ID, "预估费用超过单次上限，已停用")
			msg += "；计划已停用"
		}
		s.recordRejected(plan, storage.ModelEvalRunBudgetExceeded, msg, now)
		s.runner.notifyBudgetBlocked(plan, berr, disabled)
		s.log.Warn("model eval scheduled run blocked by budget", "plan_id", plan.ID, "err", err)
	default:
		run := s.recordRejected(plan, storage.ModelEvalRunFailed, "定时运行启动失败："+err.Error(), now)
		s.countStartFailure(plan, run, err)
		s.log.Warn("model eval scheduled run start failed", "plan_id", plan.ID, "err", err)
	}
}

func (s *Scheduler) disable(planID uint, reason string) {
	if err := s.store.UpdatePlanFields(planID, map[string]any{
		"enabled": false, "next_run_at": nil, "disabled_reason": truncateRunes(reason, 500),
	}); err != nil {
		s.log.Warn("model eval disable plan failed", "plan_id", planID, "err", err)
	}
}

// recordRejected 为未能启动的定时运行留一条运行记录，便于在运行列表里看到原因。
func (s *Scheduler) recordRejected(plan *storage.ModelEvalPlan, status, msg string, now time.Time) *storage.ModelEvalRun {
	id := plan.ID
	run := &storage.ModelEvalRun{
		PlanID: &id, PlanName: plan.Name, Trigger: storage.ModelEvalTriggerSchedule, Status: status,
		GatewayKeyID: plan.GatewayKeyID, GatewayGroupID: plan.GatewayGroupID,
		ConfigSnapshot: mustJSON(SpecFromPlan(plan)), MaxCost: plan.MaxCostPerRunUSD,
		Error: msg, StartedAt: &now, FinishedAt: &now, HeartbeatAt: &now,
	}
	if err := s.store.CreateRun(run); err != nil {
		s.log.Warn("model eval record rejected run failed", "plan_id", plan.ID, "err", err)
		return nil
	}
	_ = s.store.UpdatePlanFields(plan.ID, map[string]any{"last_run_id": run.ID})
	return run
}

// countStartFailure 启动失败（配置错误等）计入连续失败，达到上限自动停用并通知。
func (s *Scheduler) countStartFailure(plan *storage.ModelEvalPlan, run *storage.ModelEvalRun, cause error) {
	fails := plan.ConsecutiveFails + 1
	fields := map[string]any{"consecutive_fails": fails}
	disabled := plan.ConsecutiveFailLimit > 0 && fails >= plan.ConsecutiveFailLimit
	if disabled {
		fields["enabled"] = false
		fields["next_run_at"] = nil
		fields["disabled_reason"] = truncateRunes(fmt.Sprintf("连续失败 %d 次，已自动停用（最近一次：%s）", fails, cause), 500)
	}
	if err := s.store.UpdatePlanFields(plan.ID, fields); err != nil {
		s.log.Warn("model eval update plan failed", "plan_id", plan.ID, "err", err)
	}
	if !disabled || run == nil || plan.NotifyPolicy == NotifyNever {
		return
	}
	plan.ConsecutiveFails = fails
	spec := SpecFromPlan(plan)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s.runner.send(ctx, []notify.Message{buildPlanDisabledMessage(plan, run, spec.Models)})
}

// ComputeNextRun 计划保存或启用时的下一次执行时间：未启用或没有 cron 时为 nil。
func ComputeNextRun(p *storage.ModelEvalPlan, now time.Time) (*time.Time, error) {
	if !p.Enabled || p.CronSpec == "" {
		return nil, nil
	}
	next, err := NextRunTime(p.CronSpec, p.Timezone, now)
	if err != nil {
		return nil, err
	}
	return &next, nil
}

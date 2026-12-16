package modeleval

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bejix/upstream-ops/backend/notify"
	"github.com/bejix/upstream-ops/backend/storage"
)

// Notifier 通知分发（由 notify.Dispatcher 实现）。
type Notifier interface {
	Dispatch(ctx context.Context, msg notify.Message) error
}

// 序列在一次运行中的汇总状态。
const (
	seriesPass = "pass"
	seriesFail = "fail"
)

// seriesAgg 一次运行中某个序列（多次重复合并）的结果。
type seriesAgg struct {
	Key      string
	Model    string
	CaseKey  string
	Protocol string
	Effort   string
	Status   string
	Passed   int
	Failed   int
	Errored  int
	Sample   string // 失败时的一条错误或判定说明
}

// aggregateSeries 按序列合并结果：任一重复 fail / error 记为 fail；否则有 pass 记为 pass；
// 只有待复核或跳过的序列不参与通知。
func aggregateSeries(planID uint, results []storage.ModelEvalResult) []*seriesAgg {
	byKey := map[string]*seriesAgg{}
	var order []string
	for _, r := range results {
		key := SeriesKey(planID, r.Model, r.CaseKey, r.Protocol, r.ReasoningEffort)
		agg, ok := byKey[key]
		if !ok {
			agg = &seriesAgg{Key: key, Model: r.Model, CaseKey: r.CaseKey, Protocol: r.Protocol, Effort: r.ReasoningEffort}
			byKey[key] = agg
			order = append(order, key)
		}
		switch r.Status {
		case storage.ModelEvalResultPass:
			agg.Passed++
		case storage.ModelEvalResultFail:
			agg.Failed++
			if agg.Sample == "" {
				agg.Sample = "判定未通过"
			}
		case storage.ModelEvalResultError:
			agg.Errored++
			if agg.Sample == "" || agg.Sample == "判定未通过" {
				agg.Sample = truncateRunes(r.ErrorMessage, 200)
			}
		}
	}
	out := make([]*seriesAgg, 0, len(order))
	for _, k := range order {
		agg := byKey[k]
		switch {
		case agg.Failed+agg.Errored > 0:
			agg.Status = seriesFail
		case agg.Passed > 0:
			agg.Status = seriesPass
		default:
			continue
		}
		out = append(out, agg)
	}
	return out
}

// decideSeries 根据上次状态与通知策略决定本次要发的事件，并给出新的序列状态。
//
//   - on_change / always：首次失败或由通过转为失败时发 failed；由失败转为通过时发 recovered；
//     持续失败不重复发送（LastNotifiedStatus 去重）。
//   - on_fail：每次失败都发 failed；恢复时发 recovered。
//   - never：只更新状态，不发送。
//
// 新序列首次通过只记录基线，不发送。
func decideSeries(prev *storage.ModelEvalSeriesState, agg *seriesAgg, planID, runID uint, policy string, now time.Time) (storage.NotificationEvent, storage.ModelEvalSeriesState) {
	next := storage.ModelEvalSeriesState{
		SeriesKey: agg.Key, PlanID: planID, Model: agg.Model, CaseKey: agg.CaseKey,
		Protocol: agg.Protocol, Effort: agg.Effort, LastStatus: agg.Status, LastRunID: runID,
	}
	prevNotified := ""
	if prev != nil {
		next.ID = prev.ID
		next.LastNotifiedStatus = prev.LastNotifiedStatus
		next.LastNotifiedAt = prev.LastNotifiedAt
		next.ReviewNotified = prev.ReviewNotified
		next.LastFingerprint = prev.LastFingerprint
		prevNotified = prev.LastNotifiedStatus
		if agg.Status == seriesFail {
			next.ConsecutiveFails = prev.ConsecutiveFails
		}
	}
	if agg.Status == seriesFail {
		next.ConsecutiveFails++
	}

	var event storage.NotificationEvent
	switch policy {
	case NotifyNever:
		next.LastNotifiedStatus = agg.Status
		return "", next
	case NotifyOnFail:
		if agg.Status == seriesFail {
			event = storage.EventModelEvalFailed
		} else if prevNotified == seriesFail {
			event = storage.EventModelEvalRecovered
		}
	default: // on_change / always
		if agg.Status == seriesFail && prevNotified != seriesFail {
			event = storage.EventModelEvalFailed
		} else if agg.Status == seriesPass && prevNotified == seriesFail {
			event = storage.EventModelEvalRecovered
		}
	}
	if event != "" {
		t := now
		next.LastNotifiedAt = &t
		next.LastNotifiedStatus = agg.Status
	} else if prevNotified == "" {
		// 首次通过：记录基线
		next.LastNotifiedStatus = agg.Status
	}
	return event, next
}

// runLink 前端运行详情链接（相对路径）。
func runLink(runID uint) string { return fmt.Sprintf("/model-tests?run=%d", runID) }

func seriesLabel(a *seriesAgg) string {
	effort := a.Effort
	if effort == "" {
		effort = "默认强度"
	}
	return fmt.Sprintf("%s / %s / %s", a.CaseKey, a.Protocol, effort)
}

// buildSeriesMessages 把同一事件按模型合并成一条消息（ModelName=模型）。
func buildSeriesMessages(event storage.NotificationEvent, run *storage.ModelEvalRun, plan *storage.ModelEvalPlan, series []*seriesAgg) []notify.Message {
	byModel := map[string][]*seriesAgg{}
	for _, s := range series {
		byModel[s.Model] = append(byModel[s.Model], s)
	}
	models := make([]string, 0, len(byModel))
	for m := range byModel {
		models = append(models, m)
	}
	sort.Strings(models)
	out := make([]notify.Message, 0, len(models))
	for _, model := range models {
		list := byModel[model]
		var b strings.Builder
		var subject string
		if event == storage.EventModelEvalRecovered {
			subject = fmt.Sprintf("模型测试恢复：%s", model)
			fmt.Fprintf(&b, "计划「%s」中模型 %s 以下测试已恢复通过：\n", plan.Name, model)
		} else {
			subject = fmt.Sprintf("模型测试失败：%s", model)
			fmt.Fprintf(&b, "计划「%s」中模型 %s 以下测试未通过：\n", plan.Name, model)
		}
		keys := make([]string, 0, len(list))
		for _, s := range list {
			keys = append(keys, seriesLabel(s))
			if event == storage.EventModelEvalFailed {
				fmt.Fprintf(&b, "- %s：通过 %d，失败 %d，错误 %d", seriesLabel(s), s.Passed, s.Failed, s.Errored)
				if s.Sample != "" {
					fmt.Fprintf(&b, "（%s）", s.Sample)
				}
				b.WriteString("\n")
			} else {
				fmt.Fprintf(&b, "- %s\n", seriesLabel(s))
			}
		}
		fmt.Fprintf(&b, "运行 #%d：%s", run.ID, runLink(run.ID))
		out = append(out, notify.Message{
			Event:     event,
			ChannelID: 0,
			ModelName: model,
			Subject:   subject,
			Body:      b.String(),
			Extra: map[string]any{
				"run_id": run.ID, "plan_id": plan.ID, "plan_name": plan.Name,
				"series": keys, "link": runLink(run.ID),
			},
		})
	}
	return out
}

// buildRunCompletedMessage 通知策略 always 时的运行汇总。
func buildRunCompletedMessage(run *storage.ModelEvalRun, plan *storage.ModelEvalPlan, models []string) notify.Message {
	body := fmt.Sprintf("计划「%s」运行 #%d 已结束：%s\n共 %d 项：通过 %d，失败 %d，错误 %d，待复核 %d，跳过 %d\n实际费用 $%.4f（预估 $%.4f）\n%s",
		plan.Name, run.ID, runStatusLabel(run.Status), run.Total, run.Passed, run.Failed, run.Errored,
		run.PendingReview, run.Skipped, run.ActualCost, run.EstimatedCost, runLink(run.ID))
	return notify.Message{
		Event:     storage.EventModelEvalRunCompleted,
		ChannelID: 0,
		ModelName: truncateRunes(strings.Join(models, ","), 200),
		Subject:   fmt.Sprintf("模型测试完成：%s（%s）", plan.Name, runStatusLabel(run.Status)),
		Body:      body,
		Extra: map[string]any{
			"run_id": run.ID, "plan_id": plan.ID, "plan_name": plan.Name, "status": run.Status,
			"actual_cost": run.ActualCost, "link": runLink(run.ID),
		},
	}
}

// buildBudgetMessage 预算触顶通知。
func buildBudgetMessage(plan *storage.ModelEvalPlan, runID uint, models []string, reason string) notify.Message {
	extra := map[string]any{"plan_id": plan.ID, "plan_name": plan.Name, "reason": reason}
	body := fmt.Sprintf("计划「%s」：%s", plan.Name, reason)
	if runID > 0 {
		extra["run_id"] = runID
		extra["link"] = runLink(runID)
		body += "\n" + runLink(runID)
	}
	return notify.Message{
		Event:     storage.EventModelEvalBudgetExceeded,
		ChannelID: 0,
		ModelName: truncateRunes(strings.Join(models, ","), 200),
		Subject:   fmt.Sprintf("模型测试预算触顶：%s", plan.Name),
		Body:      body,
		Extra:     extra,
	}
}

// buildPlanDisabledMessage 连续失败自动停用计划的通知。
func buildPlanDisabledMessage(plan *storage.ModelEvalPlan, run *storage.ModelEvalRun, models []string) notify.Message {
	return notify.Message{
		Event:     storage.EventModelEvalFailed,
		ChannelID: 0,
		ModelName: truncateRunes(strings.Join(models, ","), 200),
		Subject:   fmt.Sprintf("模型测试计划已自动停用：%s", plan.Name),
		Body: fmt.Sprintf("计划「%s」连续失败 %d 次，已自动停用。最近一次运行 #%d：%s",
			plan.Name, plan.ConsecutiveFails, run.ID, runLink(run.ID)),
		Extra: map[string]any{
			"run_id": run.ID, "plan_id": plan.ID, "plan_name": plan.Name,
			"consecutive_fails": plan.ConsecutiveFails, "link": runLink(run.ID),
		},
	}
}

func runStatusLabel(status string) string {
	switch status {
	case storage.ModelEvalRunSucceeded:
		return "全部通过"
	case storage.ModelEvalRunPartial:
		return "部分通过"
	case storage.ModelEvalRunFailed:
		return "失败"
	case storage.ModelEvalRunCanceled:
		return "已取消"
	case storage.ModelEvalRunBudgetExceeded:
		return "预算触顶"
	case storage.ModelEvalRunRunning:
		return "运行中"
	case storage.ModelEvalRunQueued:
		return "排队中"
	}
	return status
}

func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i] + "…"
		}
		count++
	}
	return s
}

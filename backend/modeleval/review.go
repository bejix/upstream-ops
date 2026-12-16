package modeleval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bejix/upstream-ops/backend/notify"
	"github.com/bejix/upstream-ops/backend/storage"
	"gorm.io/gorm"
)

// ErrNotReviewable 结果不需要人工复核。
var ErrNotReviewable = errors.New("该结果不需要人工复核")

// ReviewInput 提交复核。
type ReviewInput struct {
	Passed bool   `json:"passed"`
	Score  *int   `json:"score"`
	Note   string `json:"note"`
}

// maxReviewNoteRunes 复核备注上限。
const maxReviewNoteRunes = 2000

func (in *ReviewInput) normalize() error {
	if in.Score != nil && (*in.Score < 1 || *in.Score > 5) {
		return errors.New("评分需在 1–5 之间")
	}
	in.Note = strings.TrimSpace(in.Note)
	if utf8.RuneCountInString(in.Note) > maxReviewNoteRunes {
		return fmt.Errorf("备注不能超过 %d 个字符", maxReviewNoteRunes)
	}
	return nil
}

// Review 提交人工复核：pending_review → pass / fail，记录复核人与时间，再更新运行计数与序列状态。
func (r *Runner) Review(resultID uint, in ReviewInput, reviewer string) (*storage.ModelEvalResult, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	res, err := r.store.FindResult(resultID)
	if err != nil {
		return nil, err
	}
	if !res.NeedsReview {
		return nil, ErrNotReviewable
	}
	status := storage.ModelEvalResultFail
	if in.Passed {
		status = storage.ModelEvalResultPass
	}
	now := r.now()
	passed := in.Passed
	fields := map[string]any{
		"status": status, "review_passed": &passed, "review_score": in.Score, "review_note": in.Note,
		"reviewed_by": truncateRunes(strings.TrimSpace(reviewer), 120), "reviewed_at": &now,
	}
	if err := r.store.ApplyReview(resultID, storage.ModelEvalResultPendingReview, fields); err != nil {
		return nil, err
	}
	return r.afterReviewChange(resultID)
}

// UndoReview 撤销复核：pass / fail → pending_review，清空复核字段。
func (r *Runner) UndoReview(resultID uint) (*storage.ModelEvalResult, error) {
	res, err := r.store.FindResult(resultID)
	if err != nil {
		return nil, err
	}
	if !res.NeedsReview {
		return nil, ErrNotReviewable
	}
	if res.ReviewedAt == nil {
		return nil, errors.New("该结果尚未复核")
	}
	fields := map[string]any{
		"status": storage.ModelEvalResultPendingReview, "review_passed": nil, "review_score": nil,
		"review_note": "", "reviewed_by": "", "reviewed_at": nil,
	}
	if err := r.store.ApplyReview(resultID, res.Status, fields); err != nil {
		return nil, err
	}
	return r.afterReviewChange(resultID)
}

// afterReviewChange 重算运行计数；计划运行再按复核后的序列结果更新 SeriesState 并发送 failed / recovered。
// 只有当该运行是序列最近一次参与判定的运行时才改序列状态，避免旧运行的复核覆盖新状态。
func (r *Runner) afterReviewChange(resultID uint) (*storage.ModelEvalResult, error) {
	res, err := r.store.FindResult(resultID)
	if err != nil {
		return nil, err
	}
	if err := r.store.RecountRun(res.RunID); err != nil {
		r.log.Warn("model eval recount run failed", "run_id", res.RunID, "err", err)
	}
	r.publish(res.RunID)
	if res.PlanID == 0 || res.SeriesKey == "" {
		return res, nil
	}
	plan, err := r.store.FindPlan(res.PlanID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return res, nil
		}
		return res, err
	}
	run, err := r.store.FindRun(res.RunID)
	if err != nil {
		return res, err
	}
	prev, err := r.store.FindSeriesState(res.SeriesKey)
	if err != nil {
		return res, err
	}
	if prev != nil && prev.LastRunID > run.ID {
		return res, nil
	}
	policy := plan.NotifyPolicy
	if !validNotifyPolicy(policy) {
		policy = NotifyOnChange
	}
	results, err := r.store.ListResultsBySeries(run.ID, res.SeriesKey)
	if err != nil {
		return res, err
	}
	now := r.now()
	var msgs []notify.Message
	aggs := aggregateSeries(plan.ID, results)
	next := prev
	if len(aggs) == 1 {
		event, st := decideSeries(prev, aggs[0], plan.ID, run.ID, policy, now)
		next = &st
		if event != "" {
			msgs = buildSeriesMessages(event, run, plan, aggs)
		}
	}
	if next != nil {
		pending, err := r.store.CountPendingInSeries(res.SeriesKey)
		if err == nil && pending == 0 {
			next.ReviewNotified = false
		}
		if err := r.store.UpsertSeriesState(next); err != nil {
			return res, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	r.send(ctx, msgs)
	return res, nil
}

// reviewSeries 一次运行中某序列的待复核与指纹汇总。
type reviewSeries struct {
	agg      *seriesAgg
	pending  int
	mismatch int
	match    int
	top1     string
}

// resultFingerprint 从 Verdict.detail 取指纹判定（match / mismatch / ""）。
func resultFingerprint(res *storage.ModelEvalResult) string {
	if res.Verdict == "" {
		return ""
	}
	var v struct {
		Detail struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"detail"`
	}
	if json.Unmarshal([]byte(res.Verdict), &v) != nil {
		return ""
	}
	return v.Detail.Fingerprint
}

// reviewAndFingerprintNotices 运行结束后：新的待复核项汇总成一条 review_pending；
// 指纹不在期望内按序列去重发 fingerprint_mismatch。两者的去重状态都记在 SeriesState。
func (r *Runner) reviewAndFingerprintNotices(plan *storage.ModelEvalPlan, run *storage.ModelEvalRun, results []storage.ModelEvalResult, policy string, now time.Time) []notify.Message {
	byKey := map[string]*reviewSeries{}
	var order []string
	for i := range results {
		res := &results[i]
		fp := resultFingerprint(res)
		if res.Status != storage.ModelEvalResultPendingReview && fp == "" {
			continue
		}
		key := SeriesKey(plan.ID, res.Model, res.CaseKey, res.Protocol, res.ReasoningEffort)
		s, ok := byKey[key]
		if !ok {
			s = &reviewSeries{agg: &seriesAgg{Key: key, Model: res.Model, CaseKey: res.CaseKey, Protocol: res.Protocol, Effort: res.ReasoningEffort}}
			byKey[key] = s
			order = append(order, key)
		}
		if res.Status == storage.ModelEvalResultPendingReview {
			s.pending++
		}
		switch fp {
		case "mismatch":
			s.mismatch++
			if s.top1 == "" {
				s.top1 = res.FingerprintTop1
			}
		case "match":
			s.match++
		}
	}
	var pendingNew, mismatchNew []*reviewSeries
	for _, key := range order {
		s := byKey[key]
		prev, err := r.store.FindSeriesState(key)
		if err != nil {
			continue
		}
		next := prev
		if next == nil {
			next = &storage.ModelEvalSeriesState{
				SeriesKey: key, PlanID: plan.ID, Model: s.agg.Model, CaseKey: s.agg.CaseKey,
				Protocol: s.agg.Protocol, Effort: s.agg.Effort, LastStatus: storage.ModelEvalResultPendingReview, LastRunID: run.ID,
			}
		}
		changed := prev == nil
		// 只有待复核项的序列不经过 decideSeries，这里推进最近运行，复核旧运行时才能识别出「不是最新」
		if next.LastRunID < run.ID {
			next.LastRunID = run.ID
			changed = true
		}
		if s.pending > 0 && !next.ReviewNotified && policy != NotifyNever {
			next.ReviewNotified = true
			pendingNew = append(pendingNew, s)
			changed = true
		}
		if s.mismatch+s.match > 0 {
			fp := "match"
			if s.mismatch > 0 {
				fp = "mismatch"
			}
			if fp == "mismatch" && policy != NotifyNever && (policy == NotifyOnFail || next.LastFingerprint != "mismatch") {
				mismatchNew = append(mismatchNew, s)
				t := now
				next.LastNotifiedAt = &t
			}
			if next.LastFingerprint != fp {
				next.LastFingerprint = fp
				changed = true
			}
			if fp == "mismatch" {
				changed = true
			}
		}
		if changed {
			if err := r.store.UpsertSeriesState(next); err != nil {
				r.log.Warn("model eval save series state failed", "err", err)
			}
		}
	}
	var msgs []notify.Message
	if len(pendingNew) > 0 {
		msgs = append(msgs, buildReviewPendingMessage(run, plan, pendingNew))
	}
	msgs = append(msgs, buildFingerprintMessages(run, plan, mismatchNew)...)
	return msgs
}

// buildReviewPendingMessage 每次运行最多一条的待复核汇总。
func buildReviewPendingMessage(run *storage.ModelEvalRun, plan *storage.ModelEvalPlan, list []*reviewSeries) notify.Message {
	total := 0
	models := map[string]bool{}
	keys := make([]string, 0, len(list))
	var b strings.Builder
	for _, s := range list {
		total += s.pending
		models[s.agg.Model] = true
	}
	fmt.Fprintf(&b, "计划「%s」运行 #%d 有 %d 项结果等待人工复核：\n", plan.Name, run.ID, total)
	for _, s := range list {
		keys = append(keys, s.agg.Model+" "+seriesLabel(s.agg))
		fmt.Fprintf(&b, "- %s %s：%d 项\n", s.agg.Model, seriesLabel(s.agg), s.pending)
	}
	fmt.Fprintf(&b, "复核入口：%s", reviewLink(run.ID))
	names := make([]string, 0, len(models))
	for m := range models {
		names = append(names, m)
	}
	sort.Strings(names)
	return notify.Message{
		Event:     storage.EventModelEvalReviewPending,
		ChannelID: 0,
		ModelName: truncateRunes(strings.Join(names, ","), 200),
		Subject:   fmt.Sprintf("模型测试待复核：%s（%d 项）", plan.Name, total),
		Body:      b.String(),
		Extra: map[string]any{
			"run_id": run.ID, "plan_id": plan.ID, "plan_name": plan.Name, "pending": total,
			"series": keys, "link": reviewLink(run.ID),
		},
	}
}

// buildFingerprintMessages 指纹不一致按模型合并。
func buildFingerprintMessages(run *storage.ModelEvalRun, plan *storage.ModelEvalPlan, list []*reviewSeries) []notify.Message {
	byModel := map[string][]*reviewSeries{}
	for _, s := range list {
		byModel[s.agg.Model] = append(byModel[s.agg.Model], s)
	}
	models := make([]string, 0, len(byModel))
	for m := range byModel {
		models = append(models, m)
	}
	sort.Strings(models)
	expect := strings.Join(SpecFromPlan(plan).FingerprintExpect, ", ")
	out := make([]notify.Message, 0, len(models))
	for _, model := range models {
		var b strings.Builder
		fmt.Fprintf(&b, "计划「%s」中模型 %s 的指纹排名不在期望模型族（%s）内：\n", plan.Name, model, expect)
		keys := []string{}
		for _, s := range byModel[model] {
			keys = append(keys, seriesLabel(s.agg))
			fmt.Fprintf(&b, "- %s：Top-1 %s（%d/%d 次不一致）\n", seriesLabel(s.agg), s.top1, s.mismatch, s.mismatch+s.match)
		}
		fmt.Fprintf(&b, "%s。运行 #%d：%s", FingerprintNote, run.ID, runLink(run.ID))
		out = append(out, notify.Message{
			Event:     storage.EventModelEvalFingerprintMismatch,
			ChannelID: 0,
			ModelName: model,
			Subject:   fmt.Sprintf("模型指纹不一致：%s", model),
			Body:      b.String(),
			Extra: map[string]any{
				"run_id": run.ID, "plan_id": plan.ID, "plan_name": plan.Name, "series": keys,
				"expect": SpecFromPlan(plan).FingerprintExpect, "link": runLink(run.ID),
			},
		})
	}
	return out
}

// reviewLink 前端待复核筛选链接。
func reviewLink(runID uint) string {
	return fmt.Sprintf("/model-tests?run=%d&status=pending_review", runID)
}

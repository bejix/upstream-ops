// 模型测试库 HTTP 适配层：用例 / 计划 / 运行 / 结果 / 概览 / 设置。
// 风格与 gateway_admin.go 一致：func(c *gin.Context, d *Deps)。
package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bejix/upstream-ops/backend/gateway/protocol"
	"github.com/bejix/upstream-ops/backend/modeleval"
	"github.com/bejix/upstream-ops/backend/storage"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// registerModelEvals 在管理 API 下注册 /model-evals/* 路由。
func registerModelEvals(g *gin.RouterGroup, d *Deps) {
	if d.ModelEvals == nil || d.ModelEvalRunner == nil {
		return
	}
	me := g.Group("/model-evals")
	{
		me.GET("/options", func(c *gin.Context) { modelEvalOptions(c, d) })
		me.GET("/summary", func(c *gin.Context) { modelEvalSummary(c, d) })
		me.GET("/settings", func(c *gin.Context) { getModelEvalSettings(c, d) })
		me.PUT("/settings", func(c *gin.Context) { updateModelEvalSettings(c, d) })

		me.GET("/cases", func(c *gin.Context) { listModelEvalCases(c, d) })
		me.POST("/cases", func(c *gin.Context) { createModelEvalCase(c, d) })
		me.GET("/cases/:id", func(c *gin.Context) { getModelEvalCase(c, d) })
		me.PUT("/cases/:id", func(c *gin.Context) { updateModelEvalCase(c, d) })
		me.DELETE("/cases/:id", func(c *gin.Context) { deleteModelEvalCase(c, d) })
		me.PUT("/cases/:id/enabled", func(c *gin.Context) { setModelEvalCaseEnabled(c, d) })
		me.POST("/cases/:id/clone", func(c *gin.Context) { cloneModelEvalCase(c, d) })

		me.GET("/plans", func(c *gin.Context) { listModelEvalPlans(c, d) })
		me.POST("/plans", func(c *gin.Context) { createModelEvalPlan(c, d) })
		me.GET("/plans/:id", func(c *gin.Context) { getModelEvalPlan(c, d) })
		me.PUT("/plans/:id", func(c *gin.Context) { updateModelEvalPlan(c, d) })
		me.DELETE("/plans/:id", func(c *gin.Context) { deleteModelEvalPlan(c, d) })
		me.PUT("/plans/:id/enabled", func(c *gin.Context) { setModelEvalPlanEnabled(c, d) })
		me.POST("/plans/:id/run", func(c *gin.Context) { runModelEvalPlan(c, d) })
		me.GET("/plans/:id/estimate", func(c *gin.Context) { estimateModelEvalPlan(c, d) })

		me.POST("/estimate", func(c *gin.Context) { estimateModelEvalSpec(c, d) })
		me.POST("/runs", func(c *gin.Context) { createModelEvalRun(c, d) })
		me.GET("/runs", func(c *gin.Context) { listModelEvalRuns(c, d) })
		me.GET("/runs/:id", func(c *gin.Context) { getModelEvalRun(c, d) })
		me.POST("/runs/:id/cancel", func(c *gin.Context) { cancelModelEvalRun(c, d) })
		me.GET("/runs/:id/results", func(c *gin.Context) { listModelEvalRunResults(c, d) })
		me.GET("/runs/:id/events", func(c *gin.Context) { streamModelEvalRun(c, d) })
		me.GET("/results/:id", func(c *gin.Context) { getModelEvalResult(c, d) })
		me.GET("/results/:id/preview", func(c *gin.Context) { previewModelEvalResult(c, d) })
		me.POST("/results/:id/review", func(c *gin.Context) { reviewModelEvalResult(c, d) })
		me.DELETE("/results/:id/review", func(c *gin.Context) { undoReviewModelEvalResult(c, d) })
		me.GET("/reviews/pending", func(c *gin.Context) { listModelEvalPendingReviews(c, d) })
		me.GET("/fingerprint/data", func(c *gin.Context) { modelEvalFingerprintData(c, d) })
	}
}

// ---------- 选项与概览 ----------

type modelEvalEffortOption struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	HighCost bool   `json:"high_cost"`
	// BudgetTokens Anthropic thinking 预算（none/auto 为 0）
	BudgetTokens int `json:"budget_tokens"`
}

type modelEvalKeyOption struct {
	ID        uint   `json:"id"`
	Name      string `json:"name"`
	KeyPrefix string `json:"key_prefix"`
	GroupID   uint   `json:"group_id"`
	GroupName string `json:"group_name"`
	Active    bool   `json:"active"`
	// Models 分组模型清单（同步 + 自定义），供模型多选；也可手动输入清单外的模型
	Models []string `json:"models"`
}

var modelEvalEffortLabels = map[string]string{
	"":        "默认（不发送推理参数）",
	"none":    "none（关闭推理）",
	"minimal": "minimal",
	"low":     "low",
	"medium":  "medium",
	"high":    "high",
	"xhigh":   "xhigh",
	"max":     "max",
	"auto":    "auto（动态）",
}

// modelEvalOptions 编辑计划所需的枚举：推理强度、协议、判定器、通知策略、网关密钥。
func modelEvalOptions(c *gin.Context, d *Deps) {
	efforts := make([]modelEvalEffortOption, 0, len(modeleval.EffortOptions))
	for _, e := range modeleval.EffortOptions {
		opt := modelEvalEffortOption{Value: e, Label: modelEvalEffortLabels[e], HighCost: modeleval.IsHighCostEffort(e)}
		if e != "" {
			// 不受 max_tokens 收紧时的预算；实际请求会按用例的最大输出 token 收紧
			if budget, ok := protocol.IntentFromLevel(e).AnthropicBudget(1 << 30); ok {
				opt.BudgetTokens = budget
			}
		}
		efforts = append(efforts, opt)
	}
	keys := []modelEvalKeyOption{}
	if d.GatewayKeys != nil {
		list, err := d.GatewayKeys.List()
		if err != nil {
			fail(c, http.StatusInternalServerError, err)
			return
		}
		groupNames := map[uint]string{}
		groupModels := map[uint][]string{}
		if d.GatewayGroups != nil {
			if groups, err := d.GatewayGroups.List(); err == nil {
				for _, g := range groups {
					groupNames[g.ID] = g.Name
					ids := []string{}
					if d.Gateway != nil {
						for _, m := range d.Gateway.ParseModelsJSON(g.ModelsJSON) {
							ids = append(ids, m.ID)
						}
					}
					groupModels[g.ID] = ids
				}
			}
		}
		for _, k := range list {
			models := groupModels[k.GroupID]
			if models == nil {
				models = []string{}
			}
			keys = append(keys, modelEvalKeyOption{
				ID: k.ID, Name: k.Name, KeyPrefix: k.KeyPrefix, GroupID: k.GroupID, GroupName: groupNames[k.GroupID],
				Active: k.Status == storage.GatewayKeyStatusActive, Models: models,
			})
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"efforts":                   efforts,
		"protocols":                 modeleval.SupportedProtocols,
		"judge_types":               modeleval.JudgeTypes,
		"notify_policies":           []string{modeleval.NotifyOnChange, modeleval.NotifyOnFail, modeleval.NotifyAlways, modeleval.NotifyNever},
		"gateway_keys":              keys,
		"min_cron_interval_minutes": int(modeleval.MinCronInterval / time.Minute),
		"user_agent":                modeleval.UserAgent,
	})
}

// modelEvalSummary 概览矩阵：模型 × 用例（默认近 7 天，最多 90 天）。
func modelEvalSummary(c *gin.Context, d *Deps) {
	days := queryInt(c, "days", 7)
	if days < 1 {
		days = 1
	}
	if days > 90 {
		days = 90
	}
	q := storage.ModelEvalSummaryQuery{
		Since:        time.Now().AddDate(0, 0, -days),
		PlanID:       uint(max(queryInt(c, "plan_id", 0), 0)),
		GatewayKeyID: uint(max(queryInt(c, "gateway_key_id", 0), 0)),
	}
	if v, ok := c.GetQuery("effort"); ok {
		v = strings.TrimSpace(v)
		if v != "" && v != "default" {
			v = protocol.NormalizeReasoningLevel(v)
		} else {
			v = ""
		}
		q.ReasoningEffort = &v
	}
	rows, err := d.ModelEvals.Summary(q)
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	models := []string{}
	cases := []string{}
	for _, r := range rows {
		if !slices.Contains(models, r.Model) {
			models = append(models, r.Model)
		}
		if !slices.Contains(cases, r.CaseKey) {
			cases = append(cases, r.CaseKey)
		}
	}
	slices.Sort(cases)
	settings, _ := d.ModelEvals.GetSettings()
	var spent float64
	y, m, dd := time.Now().Date()
	if v, err := d.ModelEvals.SumActualCostSince(time.Date(y, m, dd, 0, 0, 0, 0, time.Local)); err == nil {
		spent = v
	}
	pending, _ := d.ModelEvals.CountPendingReviews()
	c.JSON(http.StatusOK, gin.H{
		"days": days, "models": models, "cases": cases, "cells": rows,
		"daily_spent_usd": spent, "settings": settings, "pending_review_total": pending,
	})
}

func getModelEvalSettings(c *gin.Context, d *Deps) {
	s, err := d.ModelEvals.GetSettings()
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, s)
}

func updateModelEvalSettings(c *gin.Context, d *Deps) {
	var in struct {
		DailyBudgetUSD *float64 `json:"daily_budget_usd"`
		MaxItemsPerRun *int     `json:"max_items_per_run"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	s, err := d.ModelEvals.GetSettings()
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	if in.DailyBudgetUSD != nil {
		if *in.DailyBudgetUSD < 0 {
			fail(c, http.StatusBadRequest, errors.New("每日预算不能为负数"))
			return
		}
		s.DailyBudgetUSD = *in.DailyBudgetUSD
	}
	if in.MaxItemsPerRun != nil {
		if *in.MaxItemsPerRun < 1 || *in.MaxItemsPerRun > 500 {
			fail(c, http.StatusBadRequest, errors.New("单次组合数上限需在 1-500 之间"))
			return
		}
		s.MaxItemsPerRun = *in.MaxItemsPerRun
	}
	if err := d.ModelEvals.SaveSettings(s); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, s)
}

// ---------- 用例 ----------

func listModelEvalCases(c *gin.Context, d *Deps) {
	items, err := d.ModelEvals.ListCases()
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func loadModelEvalCase(c *gin.Context, d *Deps) (*storage.ModelEvalCase, bool) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("invalid id"))
		return nil, false
	}
	item, err := d.ModelEvals.FindCase(id)
	if err != nil {
		failModelEvalLookup(c, err, "用例不存在")
		return nil, false
	}
	return item, true
}

func failModelEvalLookup(c *gin.Context, err error, notFound string) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		fail(c, http.StatusNotFound, errors.New(notFound))
		return
	}
	fail(c, http.StatusInternalServerError, err)
}

func getModelEvalCase(c *gin.Context, d *Deps) {
	item, ok := loadModelEvalCase(c, d)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, item)
}

func caseKeyExists(d *Deps) func(string) bool {
	return func(key string) bool {
		_, err := d.ModelEvals.FindCaseByKey(key)
		return err == nil
	}
}

func createModelEvalCase(c *gin.Context, d *Deps) {
	var in modeleval.CaseInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	item := &storage.ModelEvalCase{}
	if err := modeleval.ApplyCaseInput(item, in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if caseKeyExists(d)(item.Key) {
		fail(c, http.StatusConflict, errors.New("用例键已存在"))
		return
	}
	if err := d.ModelEvals.CreateCase(item); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

func updateModelEvalCase(c *gin.Context, d *Deps) {
	item, ok := loadModelEvalCase(c, d)
	if !ok {
		return
	}
	var in modeleval.CaseInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if err := modeleval.ApplyCaseInput(item, in); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, modeleval.ErrBuiltinReadOnly) {
			status = http.StatusForbidden
		}
		fail(c, status, err)
		return
	}
	if err := d.ModelEvals.SaveCase(item); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func deleteModelEvalCase(c *gin.Context, d *Deps) {
	item, ok := loadModelEvalCase(c, d)
	if !ok {
		return
	}
	if item.Builtin {
		fail(c, http.StatusForbidden, modeleval.ErrBuiltinReadOnly)
		return
	}
	plans, err := d.ModelEvals.ListPlans()
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	var used []string
	for i := range plans {
		if modeleval.PlanUsesCase(&plans[i], item.ID) {
			used = append(used, plans[i].Name)
		}
	}
	if len(used) > 0 {
		fail(c, http.StatusConflict, errors.New("用例被计划引用，请先从计划中移除："+strings.Join(used, "、")))
		return
	}
	if err := d.ModelEvals.DeleteCase(item.ID); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func setModelEvalCaseEnabled(c *gin.Context, d *Deps) {
	item, ok := loadModelEvalCase(c, d)
	if !ok {
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	item.Enabled = in.Enabled
	if err := d.ModelEvals.SaveCase(item); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, item)
}

func cloneModelEvalCase(c *gin.Context, d *Deps) {
	src, ok := loadModelEvalCase(c, d)
	if !ok {
		return
	}
	var in struct {
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&in); err != nil && !errors.Is(err, io.EOF) {
		fail(c, http.StatusBadRequest, err)
		return
	}
	item, err := modeleval.CloneCase(src, in.Key, in.Name, caseKeyExists(d))
	if err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if err := d.ModelEvals.CreateCase(item); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusCreated, item)
}

// ---------- 计划 ----------

func modelEvalPlanDeps(d *Deps) modeleval.PlanDeps {
	return modeleval.PlanDeps{Keys: d.GatewayKeys, Cases: d.ModelEvals}
}

func listModelEvalPlans(c *gin.Context, d *Deps) {
	plans, err := d.ModelEvals.ListPlans()
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	items := make([]modeleval.PlanView, 0, len(plans))
	for i := range plans {
		items = append(items, modeleval.NewPlanView(&plans[i]))
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func loadModelEvalPlan(c *gin.Context, d *Deps) (*storage.ModelEvalPlan, bool) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("invalid id"))
		return nil, false
	}
	plan, err := d.ModelEvals.FindPlan(id)
	if err != nil {
		failModelEvalLookup(c, err, "计划不存在")
		return nil, false
	}
	return plan, true
}

func getModelEvalPlan(c *gin.Context, d *Deps) {
	plan, ok := loadModelEvalPlan(c, d)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, modeleval.NewPlanView(plan))
}

func createModelEvalPlan(c *gin.Context, d *Deps) {
	var in modeleval.PlanInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	plan := &storage.ModelEvalPlan{}
	if err := modeleval.ApplyPlanInput(plan, in, modelEvalPlanDeps(d), time.Now()); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if err := d.ModelEvals.CreatePlan(plan); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusCreated, modeleval.NewPlanView(plan))
}

func updateModelEvalPlan(c *gin.Context, d *Deps) {
	plan, ok := loadModelEvalPlan(c, d)
	if !ok {
		return
	}
	var in modeleval.PlanInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if err := modeleval.ApplyPlanInput(plan, in, modelEvalPlanDeps(d), time.Now()); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if err := d.ModelEvals.SavePlan(plan); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, modeleval.NewPlanView(plan))
}

func deleteModelEvalPlan(c *gin.Context, d *Deps) {
	plan, ok := loadModelEvalPlan(c, d)
	if !ok {
		return
	}
	busy, err := d.ModelEvals.HasActiveRun(plan.ID)
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	if busy {
		fail(c, http.StatusConflict, errors.New("计划有运行尚未结束，请先取消"))
		return
	}
	if err := d.ModelEvals.DeletePlan(plan.ID); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func setModelEvalPlanEnabled(c *gin.Context, d *Deps) {
	plan, ok := loadModelEvalPlan(c, d)
	if !ok {
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if err := modeleval.SetPlanEnabled(plan, in.Enabled, plan.Enabled, time.Now()); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	if err := d.ModelEvals.SavePlan(plan); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, modeleval.NewPlanView(plan))
}

// failModelEvalStart 启动失败：预算超限 422（带预估），计划忙 409，其它 400。
func failModelEvalStart(c *gin.Context, d *Deps, spec modeleval.RunSpec, err error) {
	var berr *modeleval.BudgetError
	switch {
	case errors.As(err, &berr):
		body := gin.H{"error": err.Error(), "budget_scope": berr.Scope}
		if prep, perr := d.ModelEvalRunner.Prepare(spec); perr == nil {
			body["estimate"] = prep.Estimate
		}
		c.JSON(http.StatusUnprocessableEntity, body)
	case errors.Is(err, modeleval.ErrPlanBusy):
		fail(c, http.StatusConflict, err)
	default:
		fail(c, http.StatusBadRequest, err)
	}
}

func runModelEvalPlan(c *gin.Context, d *Deps) {
	plan, ok := loadModelEvalPlan(c, d)
	if !ok {
		return
	}
	run, err := d.ModelEvalRunner.StartPlan(plan, storage.ModelEvalTriggerManual)
	if err != nil {
		failModelEvalStart(c, d, modeleval.SpecFromPlan(plan), err)
		return
	}
	c.JSON(http.StatusAccepted, run)
}

func respondModelEvalEstimate(c *gin.Context, d *Deps, spec modeleval.RunSpec) {
	prep, err := d.ModelEvalRunner.Prepare(spec)
	if err != nil {
		var tooMany *modeleval.ErrTooManyItems
		if errors.As(err, &tooMany) {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error(), "items": tooMany.Count, "max_items": tooMany.Limit})
			return
		}
		fail(c, http.StatusBadRequest, err)
		return
	}
	c.JSON(http.StatusOK, prep.Estimate)
}

func estimateModelEvalPlan(c *gin.Context, d *Deps) {
	plan, ok := loadModelEvalPlan(c, d)
	if !ok {
		return
	}
	respondModelEvalEstimate(c, d, modeleval.SpecFromPlan(plan))
}

func estimateModelEvalSpec(c *gin.Context, d *Deps) {
	var spec modeleval.RunSpec
	if err := c.ShouldBindJSON(&spec); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	respondModelEvalEstimate(c, d, spec)
}

// ---------- 运行 ----------

// createModelEvalRun 临时运行（不保存计划，不发通知）。
func createModelEvalRun(c *gin.Context, d *Deps) {
	var spec modeleval.RunSpec
	if err := c.ShouldBindJSON(&spec); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	run, err := d.ModelEvalRunner.Start(modeleval.StartOptions{Spec: spec, Trigger: storage.ModelEvalTriggerManual})
	if err != nil {
		failModelEvalStart(c, d, spec, err)
		return
	}
	c.JSON(http.StatusAccepted, run)
}

func listModelEvalRuns(c *gin.Context, d *Deps) {
	items, total, err := d.ModelEvals.ListRuns(storage.ModelEvalRunQuery{
		PlanID:   uint(max(queryInt(c, "plan_id", 0), 0)),
		Status:   strings.TrimSpace(c.Query("status")),
		Page:     queryInt(c, "page", 1),
		PageSize: queryInt(c, "page_size", 20),
	})
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

func loadModelEvalRun(c *gin.Context, d *Deps) (*storage.ModelEvalRun, bool) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("invalid id"))
		return nil, false
	}
	run, err := d.ModelEvals.FindRun(id)
	if err != nil {
		failModelEvalLookup(c, err, "运行不存在")
		return nil, false
	}
	return run, true
}

func getModelEvalRun(c *gin.Context, d *Deps) {
	run, ok := loadModelEvalRun(c, d)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, run)
}

func cancelModelEvalRun(c *gin.Context, d *Deps) {
	run, ok := loadModelEvalRun(c, d)
	if !ok {
		return
	}
	if !slices.Contains(storage.ModelEvalRunActive, run.Status) {
		fail(c, http.StatusConflict, errors.New("运行已结束"))
		return
	}
	if _, err := d.ModelEvalRunner.Cancel(run.ID); err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

func listModelEvalRunResults(c *gin.Context, d *Deps) {
	run, ok := loadModelEvalRun(c, d)
	if !ok {
		return
	}
	items, err := d.ModelEvals.ListResults(run.ID)
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func getModelEvalResult(c *gin.Context, d *Deps) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("invalid id"))
		return
	}
	item, err := d.ModelEvals.FindResult(id)
	if err != nil {
		failModelEvalLookup(c, err, "结果不存在")
		return
	}
	c.JSON(http.StatusOK, item)
}

// modelEvalStreamEvent SSE 帧：progress（运行快照 + 新增结果）| done（运行已结束）。
type modelEvalStreamEvent struct {
	Type    string                    `json:"type"`
	Run     *storage.ModelEvalRun     `json:"run"`
	Results []storage.ModelEvalResult `json:"results"`
}

// streamModelEvalRun 运行进度 SSE：每完成一项推送一次（本实例执行时即时，其它实例执行时每 2 秒轮询），
// 运行结束后推送 done 并关闭。
func streamModelEvalRun(c *gin.Context, d *Deps) {
	run, ok := loadModelEvalRun(c, d)
	if !ok {
		return
	}
	signal, unsubscribe := d.ModelEvalRunner.Subscribe(run.ID)
	defer unsubscribe()

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache, no-transform")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)
	flush := func() {
		if f, ok := c.Writer.(http.Flusher); ok {
			f.Flush()
		}
	}
	write := func(ev modelEvalStreamEvent) bool {
		if ev.Results == nil {
			ev.Results = []storage.ModelEvalResult{}
		}
		payload, err := json.Marshal(ev)
		if err != nil {
			return false
		}
		if _, err := io.WriteString(c.Writer, "data: "+string(payload)+"\n\n"); err != nil {
			return false
		}
		flush()
		return true
	}

	var lastID uint
	push := func() (finished, ok bool) {
		cur, err := d.ModelEvals.FindRun(run.ID)
		if err != nil {
			return true, false
		}
		results, err := d.ModelEvals.ListResultsAfter(run.ID, lastID)
		if err != nil {
			return true, false
		}
		if n := len(results); n > 0 {
			lastID = results[n-1].ID
		}
		done := !slices.Contains(storage.ModelEvalRunActive, cur.Status)
		typ := "progress"
		if done {
			typ = "done"
		}
		return done, write(modelEvalStreamEvent{Type: typ, Run: cur, Results: results})
	}

	if finished, ok := push(); finished || !ok {
		return
	}
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	ctx := c.Request.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			if _, err := io.WriteString(c.Writer, ": keepalive\n\n"); err != nil {
				return
			}
			flush()
			continue
		case <-signal:
		case <-poll.C:
		}
		if finished, ok := push(); finished || !ok {
			return
		}
	}
}

// ---------- HTML 预览与人工复核 ----------

// previewModelEvalResult 返回结果的隔离预览包装页：模型 HTML 经服务端清洗、注入 meta CSP 后，
// 只放进 sandbox="" 的 iframe srcdoc；响应头 CSP 禁止脚本与外部资源，nosniff 防止类型猜测。
func previewModelEvalResult(c *gin.Context, d *Deps) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("invalid id"))
		return
	}
	item, err := d.ModelEvals.FindResult(id)
	if err != nil {
		failModelEvalLookup(c, err, "结果不存在")
		return
	}
	html, _ := modeleval.ExtractHTML(item.OutputText)
	sanitized, _ := modeleval.SanitizePreviewHTML(html)
	page, err := modeleval.RenderPreviewPage(sanitized)
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	h := c.Writer.Header()
	h.Set("Content-Security-Policy", modeleval.PreviewCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(page))
}

func reviewModelEvalResult(c *gin.Context, d *Deps) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("invalid id"))
		return
	}
	var in modeleval.ReviewInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, err)
		return
	}
	reviewer := c.GetString("authSubject")
	if reviewer == "" {
		reviewer = "admin"
	}
	res, err := d.ModelEvalRunner.Review(id, in, reviewer)
	if err != nil {
		failModelEvalReview(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

func undoReviewModelEvalResult(c *gin.Context, d *Deps) {
	id, err := parseUintParam(c, "id")
	if err != nil {
		fail(c, http.StatusBadRequest, errors.New("invalid id"))
		return
	}
	res, err := d.ModelEvalRunner.UndoReview(id)
	if err != nil {
		failModelEvalReview(c, err)
		return
	}
	c.JSON(http.StatusOK, res)
}

func failModelEvalReview(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		fail(c, http.StatusNotFound, errors.New("结果不存在"))
	case errors.Is(err, storage.ErrReviewConflict):
		fail(c, http.StatusConflict, err)
	default:
		fail(c, http.StatusBadRequest, err)
	}
}

func listModelEvalPendingReviews(c *gin.Context, d *Deps) {
	q := storage.ModelEvalReviewQuery{
		PlanID:  uint(max(queryInt(c, "plan_id", 0), 0)),
		RunID:   uint(max(queryInt(c, "run_id", 0), 0)),
		Model:   strings.TrimSpace(c.Query("model")),
		CaseKey: strings.TrimSpace(c.Query("case_key")),
		Limit:   queryInt(c, "limit", 50),
		Offset:  max(queryInt(c, "offset", 0), 0),
	}
	items, total, err := d.ModelEvals.ListPendingReviews(q)
	if err != nil {
		fail(c, http.StatusInternalServerError, err)
		return
	}
	if items == nil {
		items = []storage.ModelEvalResult{}
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total})
}

// modelEvalFingerprintData 指纹参考数据状态（不触发下载；数据缺失时运行会报错）。
func modelEvalFingerprintData(c *gin.Context, d *Deps) {
	st := modeleval.DubiasStatus()
	c.JSON(http.StatusOK, st)
}

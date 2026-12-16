// 模型测试库：用例、计划、运行、结果、序列状态与全局设置。
package storage

import (
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 运行状态。
const (
	ModelEvalRunQueued         = "queued"
	ModelEvalRunRunning        = "running"
	ModelEvalRunSucceeded      = "succeeded"
	ModelEvalRunPartial        = "partial"
	ModelEvalRunFailed         = "failed"
	ModelEvalRunCanceled       = "canceled"
	ModelEvalRunBudgetExceeded = "budget_exceeded"
)

// 单项结果状态。
const (
	ModelEvalResultPass          = "pass"
	ModelEvalResultFail          = "fail"
	ModelEvalResultError         = "error"
	ModelEvalResultPendingReview = "pending_review"
	ModelEvalResultSkipped       = "skipped"
	// ModelEvalResultInfo 只记录不判定（如未填期望模型族的指纹），不计入通过率。
	ModelEvalResultInfo = "info"
)

// 运行触发来源。
const (
	ModelEvalTriggerManual   = "manual"
	ModelEvalTriggerSchedule = "schedule"
	ModelEvalTriggerAPI      = "api"
)

// ModelEvalRunActive 未结束的运行状态。
var ModelEvalRunActive = []string{ModelEvalRunQueued, ModelEvalRunRunning}

// ModelEvalCase 测试用例。内置用例（Builtin=true）只允许启用/停用与克隆。
type ModelEvalCase struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	Key         string `gorm:"size:64;not null;uniqueIndex" json:"key"`
	Name        string `gorm:"size:128;not null" json:"name"`
	Description string `gorm:"size:1024;not null;default:''" json:"description"`
	// Kind：candy | custom | html | fingerprint
	Kind    string `gorm:"size:32;not null;default:'custom'" json:"kind"`
	Builtin bool   `gorm:"not null" json:"builtin"`
	Version int    `gorm:"not null;default:1" json:"version"`
	// Prompt 题目原文；PromptSHA256 为其 UTF-8 字节的 SHA-256，运行前校验。
	Prompt       string `gorm:"type:text;not null" json:"prompt"`
	PromptSHA256 string `gorm:"size:64;not null;default:''" json:"prompt_sha256"`
	SystemPrompt string `gorm:"type:text" json:"system_prompt"`
	// JudgeType：regex | manual | html | fingerprint；JudgeConfig 为判定器 JSON 配置。
	JudgeType       string    `gorm:"size:32;not null" json:"judge_type"`
	JudgeConfig     string    `gorm:"type:text" json:"judge_config"`
	MaxOutputTokens int       `gorm:"not null;default:0" json:"max_output_tokens"`
	Temperature     *float64  `json:"temperature,omitempty"`
	Stream          bool      `gorm:"not null" json:"stream"`
	Enabled         bool      `gorm:"not null" json:"enabled"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (ModelEvalCase) TableName() string { return "model_eval_cases" }

// ModelEvalPlan 测试计划。数组字段以 JSON 文本保存，运行时做 模型 × 用例 × 协议 × 强度 × 重复 的组合。
// CronSpec 为空表示只能手动运行。
type ModelEvalPlan struct {
	ID      uint   `gorm:"primaryKey" json:"id"`
	Name    string `gorm:"size:128;not null" json:"name"`
	Enabled bool   `gorm:"not null;index" json:"enabled"`
	// 分组由网关密钥决定；GatewayGroupID 为保存时的快照，仅用于展示与校验。
	GatewayKeyID   uint   `gorm:"not null;index" json:"gateway_key_id"`
	GatewayGroupID uint   `gorm:"not null;default:0" json:"gateway_group_id"`
	ModelsJSON     string `gorm:"type:text" json:"-"`
	CaseIDsJSON    string `gorm:"type:text" json:"-"`
	ProtocolsJSON  string `gorm:"type:text" json:"-"`
	EffortsJSON    string `gorm:"type:text" json:"-"`
	Repeat         int    `gorm:"not null;default:1" json:"repeat"`
	Concurrency    int    `gorm:"not null;default:2" json:"concurrency"`
	TimeoutSec     int    `gorm:"not null;default:300" json:"timeout_sec"`
	// CronSpec 5 字段标准 cron；Timezone 为 IANA 时区名，空表示服务器本地时区。
	CronSpec  string     `gorm:"size:128;not null;default:''" json:"cron_spec"`
	Timezone  string     `gorm:"size:64;not null;default:''" json:"timezone"`
	NextRunAt *time.Time `gorm:"index" json:"next_run_at,omitempty"`
	LastRunAt *time.Time `json:"last_run_at,omitempty"`
	LastRunID uint       `gorm:"not null;default:0" json:"last_run_id"`
	// MaxItemsPerRun 单次组合数上限（0 = 用全局设置）；MaxCostPerRunUSD 单次费用上限（0 = 不限）。
	MaxItemsPerRun   int     `gorm:"not null;default:0" json:"max_items_per_run"`
	MaxCostPerRunUSD float64 `gorm:"not null;default:0" json:"max_cost_per_run_usd"`
	// NotifyPolicy：on_change | on_fail | always | never
	NotifyPolicy string `gorm:"size:16;not null;default:'on_change'" json:"notify_policy"`
	// ConsecutiveFailLimit 连续失败多少次自动停用（0 = 不停用）；ConsecutiveFails 当前连续失败次数。
	ConsecutiveFailLimit int `gorm:"not null;default:0" json:"consecutive_fail_limit"`
	// FingerprintExpectJSON 指纹用例的期望模型族（JSON 数组，空 = 只记录）；FingerprintTopK 期望命中前 K 名（0 = 只看 Top-1）。
	FingerprintExpectJSON string    `gorm:"type:text" json:"-"`
	FingerprintTopK       int       `gorm:"not null;default:0" json:"fingerprint_top_k"`
	ConsecutiveFails      int       `gorm:"not null;default:0" json:"consecutive_fails"`
	DisabledReason        string    `gorm:"size:512;not null;default:''" json:"disabled_reason"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

func (ModelEvalPlan) TableName() string { return "model_eval_plans" }

// ModelEvalRun 一次运行。
type ModelEvalRun struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	PlanID         *uint  `gorm:"index" json:"plan_id,omitempty"`
	PlanName       string `gorm:"size:128;not null;default:''" json:"plan_name"`
	Trigger        string `gorm:"size:16;not null" json:"trigger"`
	Status         string `gorm:"size:24;not null;index" json:"status"`
	GatewayKeyID   uint   `gorm:"not null;default:0" json:"gateway_key_id"`
	GatewayGroupID uint   `gorm:"not null;default:0" json:"gateway_group_id"`
	// ConfigSnapshot 运行时的组合配置 JSON（模型 / 用例 / 协议 / 强度 / 重复 / 上限）。
	ConfigSnapshot  string     `gorm:"type:text" json:"config_snapshot"`
	Total           int        `gorm:"not null;default:0" json:"total"`
	Done            int        `gorm:"not null;default:0" json:"done"`
	Passed          int        `gorm:"not null;default:0" json:"passed"`
	Failed          int        `gorm:"not null;default:0" json:"failed"`
	Errored         int        `gorm:"not null;default:0" json:"errored"`
	PendingReview   int        `gorm:"not null;default:0" json:"pending_review"`
	Skipped         int        `gorm:"not null;default:0" json:"skipped"`
	Info            int        `gorm:"not null;default:0" json:"info"`
	Warnings        int        `gorm:"not null;default:0" json:"warnings"`
	InputTokens     int64      `gorm:"not null;default:0" json:"input_tokens"`
	OutputTokens    int64      `gorm:"not null;default:0" json:"output_tokens"`
	ReasoningTokens int64      `gorm:"not null;default:0" json:"reasoning_tokens"`
	EstimatedCost   float64    `gorm:"not null;default:0" json:"estimated_cost"`
	MaxCost         float64    `gorm:"not null;default:0" json:"max_cost"`
	TotalCost       float64    `gorm:"not null;default:0" json:"total_cost"`
	ActualCost      float64    `gorm:"not null;default:0" json:"actual_cost"`
	Error           string     `gorm:"type:text" json:"error,omitempty"`
	CancelRequested bool       `gorm:"not null" json:"cancel_requested"`
	HeartbeatAt     *time.Time `json:"heartbeat_at,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	FinishedAt      *time.Time `json:"finished_at,omitempty"`
	CreatedAt       time.Time  `gorm:"index" json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

func (ModelEvalRun) TableName() string { return "model_eval_runs" }

// ModelEvalResult 单个组合（模型 × 用例 × 协议 × 强度 × 第 N 次）的结果。
type ModelEvalResult struct {
	ID          uint   `gorm:"primaryKey" json:"id"`
	RunID       uint   `gorm:"not null;index" json:"run_id"`
	PlanID      uint   `gorm:"not null;default:0;index" json:"plan_id"`
	CaseID      uint   `gorm:"not null;index" json:"case_id"`
	CaseKey     string `gorm:"size:64;not null" json:"case_key"`
	CaseVersion int    `gorm:"not null;default:1" json:"case_version"`
	Model       string `gorm:"size:256;not null;index" json:"model"`
	Protocol    string `gorm:"size:24;not null" json:"protocol"`
	// ReasoningEffort 请求强度（空 = 不发送推理参数）；EffortEcho 为用量日志回读的实际强度。
	ReasoningEffort string `gorm:"size:16;not null;default:''" json:"reasoning_effort"`
	EffortEcho      string `gorm:"size:32;not null;default:''" json:"effort_echo"`
	EffortMismatch  bool   `gorm:"not null" json:"effort_mismatch"`
	RepeatIndex     int    `gorm:"not null;default:0" json:"repeat_index"`
	// SeriesKey 含计划的序列键（通知去重）；ComboKey 不含计划（费用预估取历史用量）。
	SeriesKey       string  `gorm:"size:64;not null;default:'';index" json:"series_key"`
	ComboKey        string  `gorm:"size:64;not null;default:'';index" json:"combo_key"`
	RequestID       string  `gorm:"size:64;not null;default:'';index" json:"request_id"`
	Status          string  `gorm:"size:24;not null;index" json:"status"`
	Verdict         string  `gorm:"type:text" json:"verdict,omitempty"`
	Warning         string  `gorm:"type:text" json:"warning,omitempty"`
	OutputText      string  `gorm:"type:text" json:"output_text,omitempty"`
	ReasoningText   string  `gorm:"type:text" json:"reasoning_text,omitempty"`
	RawOutput       string  `gorm:"type:text" json:"raw_output,omitempty"`
	OutputTruncated bool    `gorm:"not null" json:"output_truncated"`
	OutputSHA256    string  `gorm:"size:64;not null;default:''" json:"output_sha256"`
	FinishReason    string  `gorm:"size:64;not null;default:''" json:"finish_reason"`
	HTTPStatus      int     `gorm:"not null;default:0" json:"http_status"`
	ErrorType       string  `gorm:"size:32;not null;default:''" json:"error_type,omitempty"`
	ErrorMessage    string  `gorm:"type:text" json:"error_message,omitempty"`
	InputTokens     int     `gorm:"not null;default:0" json:"input_tokens"`
	OutputTokens    int     `gorm:"not null;default:0" json:"output_tokens"`
	ReasoningTokens int     `gorm:"not null;default:0" json:"reasoning_tokens"`
	CacheReadTokens int     `gorm:"not null;default:0" json:"cache_read_tokens"`
	TotalCost       float64 `gorm:"not null;default:0" json:"total_cost"`
	ActualCost      float64 `gorm:"not null;default:0" json:"actual_cost"`
	EstimatedCost   float64 `gorm:"not null;default:0" json:"estimated_cost"`
	// DurationMS / FirstTokenMS 取自最终一次尝试的用量日志；ClientFirstTokenMS 为进程内客户端侧测量。
	DurationMS         int64    `gorm:"not null;default:0" json:"duration_ms"`
	FirstTokenMS       *int64   `json:"first_token_ms,omitempty"`
	ClientDurationMS   int64    `gorm:"not null;default:0" json:"client_duration_ms"`
	ClientFirstTokenMS *int64   `json:"client_first_token_ms,omitempty"`
	TPS                *float64 `json:"tps,omitempty"`
	// TPSIncludesFirstToken 非流式时 TPS 按总耗时计算（含首字等待）。
	TPSIncludesFirstToken bool   `gorm:"not null" json:"tps_includes_first_token"`
	Stream                bool   `gorm:"not null" json:"stream"`
	UpstreamModel         string `gorm:"size:256;not null;default:''" json:"upstream_model"`
	UpstreamProtocol      string `gorm:"size:24;not null;default:''" json:"upstream_protocol"`
	ProviderName          string `gorm:"size:128;not null;default:''" json:"provider_name"`
	SourceGroupName       string `gorm:"size:256;not null;default:''" json:"source_group_name"`
	RouteID               uint   `gorm:"not null;default:0" json:"route_id"`
	ChannelID             uint   `gorm:"not null;default:0" json:"channel_id"`
	GatewayProviderID     uint   `gorm:"not null;default:0" json:"gateway_provider_id"`
	AttemptCount          int    `gorm:"not null;default:0" json:"attempt_count"`
	// 人工复核：NeedsReview 判定器要求复核；复核后 Status 改为 pass / fail，撤销复核恢复 pending_review。
	NeedsReview  bool       `gorm:"not null;default:false;index" json:"needs_review"`
	ReviewPassed *bool      `json:"review_passed,omitempty"`
	ReviewScore  *int       `json:"review_score,omitempty"`
	ReviewNote   string     `gorm:"type:text" json:"review_note,omitempty"`
	ReviewedBy   string     `gorm:"size:128;not null;default:''" json:"reviewed_by,omitempty"`
	ReviewedAt   *time.Time `json:"reviewed_at,omitempty"`
	// FingerprintTop1 指纹 Top-1 模型（概览与通知用；完整排名在 Verdict.detail）。
	FingerprintTop1 string     `gorm:"size:256;not null;default:''" json:"fingerprint_top1,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	CreatedAt       time.Time  `gorm:"index" json:"created_at"`
}

func (ModelEvalResult) TableName() string { return "model_eval_results" }

// ModelEvalSeriesState 序列（计划 × 模型 × 用例 × 协议 × 强度）的最近状态，用于通知去重。
type ModelEvalSeriesState struct {
	ID                 uint       `gorm:"primaryKey" json:"id"`
	SeriesKey          string     `gorm:"size:64;not null;uniqueIndex" json:"series_key"`
	PlanID             uint       `gorm:"not null;default:0;index" json:"plan_id"`
	Model              string     `gorm:"size:256;not null;default:''" json:"model"`
	CaseKey            string     `gorm:"size:64;not null;default:''" json:"case_key"`
	Protocol           string     `gorm:"size:24;not null;default:''" json:"protocol"`
	Effort             string     `gorm:"size:16;not null;default:''" json:"effort"`
	LastStatus         string     `gorm:"size:24;not null;default:''" json:"last_status"`
	LastRunID          uint       `gorm:"not null;default:0" json:"last_run_id"`
	ConsecutiveFails   int        `gorm:"not null;default:0" json:"consecutive_fails"`
	LastNotifiedStatus string     `gorm:"size:24;not null;default:''" json:"last_notified_status"`
	LastNotifiedAt     *time.Time `json:"last_notified_at,omitempty"`
	// ReviewNotified 该序列当前未处理的待复核项已发过 review_pending 汇总；复核清空后重置。
	ReviewNotified bool `gorm:"not null;default:false" json:"review_notified"`
	// LastFingerprint 上次指纹判定：match | mismatch | ""（fingerprint_mismatch 去重）。
	LastFingerprint string    `gorm:"size:16;not null;default:''" json:"last_fingerprint"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (ModelEvalSeriesState) TableName() string { return "model_eval_series_states" }

// ModelEvalSettings 全局设置（单行，ID 固定为 1）。
type ModelEvalSettings struct {
	ID uint `gorm:"primaryKey" json:"-"`
	// DailyBudgetUSD 全局每日测试预算（按 ActualCost 累计，0 = 不限）。
	DailyBudgetUSD float64 `gorm:"not null;default:0" json:"daily_budget_usd"`
	// MaxItemsPerRun 单次运行组合数上限（计划未单独设置时使用）。
	MaxItemsPerRun int       `gorm:"not null;default:50" json:"max_items_per_run"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func (ModelEvalSettings) TableName() string { return "model_eval_settings" }

// 全局设置默认值。
const (
	DefaultModelEvalDailyBudgetUSD = 10.0
	DefaultModelEvalMaxItemsPerRun = 50
)

// ModelEvals 模型测试仓储。
type ModelEvals struct {
	db *gorm.DB
}

// NewModelEvals 构造仓储。
func NewModelEvals(db *gorm.DB) *ModelEvals { return &ModelEvals{db: db} }

// DB 返回底层连接（测试与事务用）。
func (r *ModelEvals) DB() *gorm.DB { return r.db }

// ---------- 用例 ----------

// ListCases 全部用例（内置在前）。
func (r *ModelEvals) ListCases() ([]ModelEvalCase, error) {
	var out []ModelEvalCase
	err := r.db.Order("builtin DESC, id ASC").Find(&out).Error
	return out, err
}

// FindCase 按 ID 查用例。
func (r *ModelEvals) FindCase(id uint) (*ModelEvalCase, error) {
	var item ModelEvalCase
	if err := r.db.First(&item, id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

// FindCaseByKey 按 Key 查用例。
func (r *ModelEvals) FindCaseByKey(key string) (*ModelEvalCase, error) {
	var item ModelEvalCase
	if err := r.db.Where("`key` = ?", key).First(&item).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

// FindCasesByIDs 批量查用例（按 ID 升序）。
func (r *ModelEvals) FindCasesByIDs(ids []uint) ([]ModelEvalCase, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []ModelEvalCase
	err := r.db.Where("id IN ?", ids).Order("id ASC").Find(&out).Error
	return out, err
}

// CreateCase 新建用例。
func (r *ModelEvals) CreateCase(item *ModelEvalCase) error { return r.db.Create(item).Error }

// SaveCase 保存用例。
func (r *ModelEvals) SaveCase(item *ModelEvalCase) error { return r.db.Save(item).Error }

// DeleteCase 删除用例。
func (r *ModelEvals) DeleteCase(id uint) error {
	return r.db.Delete(&ModelEvalCase{}, id).Error
}

// ---------- 计划 ----------

// ListPlans 全部计划。
func (r *ModelEvals) ListPlans() ([]ModelEvalPlan, error) {
	var out []ModelEvalPlan
	err := r.db.Order("id ASC").Find(&out).Error
	return out, err
}

// FindPlan 按 ID 查计划。
func (r *ModelEvals) FindPlan(id uint) (*ModelEvalPlan, error) {
	var item ModelEvalPlan
	if err := r.db.First(&item, id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

// CreatePlan 新建计划。
func (r *ModelEvals) CreatePlan(item *ModelEvalPlan) error { return r.db.Create(item).Error }

// SavePlan 保存计划。
func (r *ModelEvals) SavePlan(item *ModelEvalPlan) error { return r.db.Save(item).Error }

// DeletePlan 删除计划及其序列状态（历史运行保留，plan_id 置空）。
func (r *ModelEvals) DeletePlan(id uint) error {
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&ModelEvalRun{}).Where("plan_id = ?", id).Update("plan_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Where("plan_id = ?", id).Delete(&ModelEvalSeriesState{}).Error; err != nil {
			return err
		}
		return tx.Delete(&ModelEvalPlan{}, id).Error
	})
}

// ListDuePlans 已到期的定时计划。
func (r *ModelEvals) ListDuePlans(now time.Time) ([]ModelEvalPlan, error) {
	var out []ModelEvalPlan
	// next_run_at 统一按 UTC 写入；SQLite 按文本比较时间，参数也必须是 UTC 才能正确比较
	err := r.db.Where("enabled = ? AND cron_spec <> '' AND next_run_at IS NOT NULL AND next_run_at <= ?", true, now.UTC()).
		Order("next_run_at ASC").Find(&out).Error
	return out, err
}

// ClaimPlanRun 用条件 UPDATE 抢占一次到期执行：只有 next_run_at 仍等于读到的值时才推进，
// 多实例同时扫描时只有一个实例的 RowsAffected 为 1。
func (r *ModelEvals) ClaimPlanRun(id uint, expected time.Time, next *time.Time, now time.Time) (bool, error) {
	res := r.db.Model(&ModelEvalPlan{}).
		Where("id = ? AND enabled = ? AND next_run_at = ?", id, true, expected.UTC()).
		Updates(map[string]any{"next_run_at": next, "last_run_at": now, "updated_at": now})
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected == 1, nil
}

// UpdatePlanFields 局部更新计划字段。
func (r *ModelEvals) UpdatePlanFields(id uint, fields map[string]any) error {
	return r.db.Model(&ModelEvalPlan{}).Where("id = ?", id).Updates(fields).Error
}

// ---------- 运行 ----------

// CreateRun 新建运行。
func (r *ModelEvals) CreateRun(item *ModelEvalRun) error { return r.db.Create(item).Error }

// SaveRun 保存运行。
func (r *ModelEvals) SaveRun(item *ModelEvalRun) error { return r.db.Save(item).Error }

// UpdateRunFields 局部更新运行字段。
func (r *ModelEvals) UpdateRunFields(id uint, fields map[string]any) error {
	return r.db.Model(&ModelEvalRun{}).Where("id = ?", id).Updates(fields).Error
}

// FindRun 按 ID 查运行。
func (r *ModelEvals) FindRun(id uint) (*ModelEvalRun, error) {
	var item ModelEvalRun
	if err := r.db.First(&item, id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

// ModelEvalRunQuery 运行列表过滤。
type ModelEvalRunQuery struct {
	PlanID   uint
	Status   string
	Page     int
	PageSize int
}

// ListRuns 分页列出运行（新的在前）。
func (r *ModelEvals) ListRuns(q ModelEvalRunQuery) ([]ModelEvalRun, int64, error) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 || q.PageSize > 200 {
		q.PageSize = 20
	}
	db := r.db.Model(&ModelEvalRun{})
	if q.PlanID > 0 {
		db = db.Where("plan_id = ?", q.PlanID)
	}
	if q.Status != "" {
		db = db.Where("status = ?", q.Status)
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var out []ModelEvalRun
	err := db.Order("id DESC").Offset((q.Page - 1) * q.PageSize).Limit(q.PageSize).Find(&out).Error
	return out, total, err
}

// HasActiveRun 计划是否有未结束的运行。
func (r *ModelEvals) HasActiveRun(planID uint) (bool, error) {
	var n int64
	err := r.db.Model(&ModelEvalRun{}).Where("plan_id = ? AND status IN ?", planID, ModelEvalRunActive).Count(&n).Error
	return n > 0, err
}

// SumActualCostSince 自 since 起所有运行的实际费用合计（每日预算用）。
func (r *ModelEvals) SumActualCostSince(since time.Time) (float64, error) {
	var sum struct{ Total float64 }
	err := r.db.Model(&ModelEvalRun{}).Select("COALESCE(SUM(actual_cost), 0) AS total").
		Where("created_at >= ?", since).Scan(&sum).Error
	return sum.Total, err
}

// RequestCancel 标记取消（多实例时由执行该运行的实例在心跳里读取）。
func (r *ModelEvals) RequestCancel(id uint) (bool, error) {
	res := r.db.Model(&ModelEvalRun{}).Where("id = ? AND status IN ?", id, ModelEvalRunActive).
		Update("cancel_requested", true)
	return res.RowsAffected > 0, res.Error
}

// IsCancelRequested 运行是否被请求取消。
func (r *ModelEvals) IsCancelRequested(id uint) (bool, error) {
	var run ModelEvalRun
	if err := r.db.Select("id", "cancel_requested").First(&run, id).Error; err != nil {
		return false, err
	}
	return run.CancelRequested, nil
}

// FailStaleRuns 把心跳超时（执行实例已退出）的未结束运行标为失败，返回处理行数。
func (r *ModelEvals) FailStaleRuns(heartbeatBefore, now time.Time) (int64, error) {
	res := r.db.Model(&ModelEvalRun{}).
		Where("status IN ? AND (heartbeat_at IS NULL OR heartbeat_at < ?) AND created_at < ?", ModelEvalRunActive, heartbeatBefore, heartbeatBefore).
		Updates(map[string]any{"status": ModelEvalRunFailed, "error": "执行实例已停止（心跳超时），运行中断", "finished_at": now})
	return res.RowsAffected, res.Error
}

// DeleteRunsBefore 删除 before 之前创建且已结束的运行及其结果。
func (r *ModelEvals) DeleteRunsBefore(before time.Time) (int64, error) {
	var deleted int64
	err := r.db.Transaction(func(tx *gorm.DB) error {
		sub := tx.Model(&ModelEvalRun{}).Select("id").Where("created_at < ? AND status NOT IN ?", before, ModelEvalRunActive)
		if err := tx.Where("run_id IN (?)", sub).Delete(&ModelEvalResult{}).Error; err != nil {
			return err
		}
		res := tx.Where("created_at < ? AND status NOT IN ?", before, ModelEvalRunActive).Delete(&ModelEvalRun{})
		deleted = res.RowsAffected
		return res.Error
	})
	return deleted, err
}

// ---------- 结果 ----------

// CreateResult 新建结果。
func (r *ModelEvals) CreateResult(item *ModelEvalResult) error { return r.db.Create(item).Error }

// FindResult 按 ID 查结果。
func (r *ModelEvals) FindResult(id uint) (*ModelEvalResult, error) {
	var item ModelEvalResult
	if err := r.db.First(&item, id).Error; err != nil {
		return nil, err
	}
	return &item, nil
}

// modelEvalResultListColumns 列表不带输出原文等大文本字段（判定结果很小，保留）。
var modelEvalResultListColumns = []string{
	"id", "run_id", "plan_id", "case_id", "case_key", "case_version", "model", "protocol",
	"reasoning_effort", "effort_echo", "effort_mismatch", "repeat_index", "series_key", "combo_key",
	"request_id", "status", "verdict", "warning", "output_truncated", "output_sha256", "finish_reason",
	"http_status", "error_type", "error_message", "input_tokens", "output_tokens", "reasoning_tokens",
	"cache_read_tokens", "total_cost", "actual_cost", "estimated_cost", "duration_ms", "first_token_ms",
	"client_duration_ms", "client_first_token_ms", "tps", "tps_includes_first_token", "stream",
	"upstream_model", "upstream_protocol", "provider_name", "source_group_name", "route_id",
	"channel_id", "gateway_provider_id", "attempt_count", "started_at", "created_at",
	"needs_review", "review_passed", "review_score", "review_note", "reviewed_by", "reviewed_at",
	"fingerprint_top1",
}

// ListResults 某次运行的全部结果（不含原始输出等大字段）。
func (r *ModelEvals) ListResults(runID uint) ([]ModelEvalResult, error) {
	var out []ModelEvalResult
	err := r.db.Select(modelEvalResultListColumns).Where("run_id = ?", runID).Order("id ASC").Find(&out).Error
	return out, err
}

// ListResultsAfter 某次运行中 ID 大于 afterID 的结果（SSE 增量推送）。
func (r *ModelEvals) ListResultsAfter(runID, afterID uint) ([]ModelEvalResult, error) {
	var out []ModelEvalResult
	err := r.db.Select(modelEvalResultListColumns).Where("run_id = ? AND id > ?", runID, afterID).Order("id ASC").Find(&out).Error
	return out, err
}

// LastComboUsage 同组合（模型 × 用例 × 协议 × 强度，不分计划）最近一次有 token 用量的结果。
func (r *ModelEvals) LastComboUsage(comboKey string) (*ModelEvalResult, error) {
	var item ModelEvalResult
	err := r.db.Select("id", "input_tokens", "output_tokens", "reasoning_tokens", "cache_read_tokens", "actual_cost").
		Where("combo_key = ? AND (input_tokens > 0 OR output_tokens > 0)", comboKey).
		Order("id DESC").First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// ModelEvalSummaryRow 概览矩阵的一格（模型 × 用例）。
type ModelEvalSummaryRow struct {
	Model           string    `json:"model"`
	CaseKey         string    `json:"case_key"`
	Total           int64     `json:"total"`
	Passed          int64     `json:"passed"`
	Failed          int64     `json:"failed"`
	Errored         int64     `json:"errored"`
	PendingReview   int64     `json:"pending_review"`
	Info            int64     `json:"info"`
	AvgFirstTokenMS *float64  `json:"avg_first_token_ms,omitempty"`
	AvgTPS          *float64  `json:"avg_tps,omitempty"`
	AvgDurationMS   *float64  `json:"avg_duration_ms,omitempty"`
	ActualCost      float64   `json:"actual_cost"`
	LastStatus      string    `json:"last_status"`
	LastResultID    uint      `json:"last_result_id"`
	LastAt          time.Time `json:"last_at"`
}

// ModelEvalSummaryQuery 概览过滤。
type ModelEvalSummaryQuery struct {
	Since           time.Time
	PlanID          uint
	GatewayKeyID    uint
	ReasoningEffort *string
}

// Summary 按 模型 × 用例 聚合（跳过 skipped）。
func (r *ModelEvals) Summary(q ModelEvalSummaryQuery) ([]ModelEvalSummaryRow, error) {
	base := func() *gorm.DB {
		db := r.db.Table("model_eval_results AS res").
			Where("res.created_at >= ? AND res.status <> ?", q.Since, ModelEvalResultSkipped)
		if q.PlanID > 0 {
			db = db.Where("res.plan_id = ?", q.PlanID)
		}
		if q.GatewayKeyID > 0 {
			db = db.Where("res.run_id IN (?)", r.db.Model(&ModelEvalRun{}).Select("id").Where("gateway_key_id = ?", q.GatewayKeyID))
		}
		if q.ReasoningEffort != nil {
			db = db.Where("res.reasoning_effort = ?", *q.ReasoningEffort)
		}
		return db
	}
	var rows []ModelEvalSummaryRow
	err := base().Select(`res.model AS model, res.case_key AS case_key, COUNT(*) AS total,
		SUM(CASE WHEN res.status = 'pass' THEN 1 ELSE 0 END) AS passed,
		SUM(CASE WHEN res.status = 'fail' THEN 1 ELSE 0 END) AS failed,
		SUM(CASE WHEN res.status = 'error' THEN 1 ELSE 0 END) AS errored,
		SUM(CASE WHEN res.status = 'pending_review' THEN 1 ELSE 0 END) AS pending_review,
		SUM(CASE WHEN res.status = 'info' THEN 1 ELSE 0 END) AS info,
		AVG(res.first_token_ms) AS avg_first_token_ms, AVG(res.tps) AS avg_tps,
		AVG(CASE WHEN res.duration_ms > 0 THEN res.duration_ms END) AS avg_duration_ms,
		COALESCE(SUM(res.actual_cost), 0) AS actual_cost, MAX(res.id) AS last_result_id`).
		Group("res.model, res.case_key").Order("res.model ASC, res.case_key ASC").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return rows, nil
	}
	ids := make([]uint, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.LastResultID)
	}
	var last []ModelEvalResult
	if err := r.db.Select("id", "status", "created_at").Where("id IN ?", ids).Find(&last).Error; err != nil {
		return nil, err
	}
	byID := make(map[uint]ModelEvalResult, len(last))
	for _, it := range last {
		byID[it.ID] = it
	}
	for i := range rows {
		if it, ok := byID[rows[i].LastResultID]; ok {
			rows[i].LastStatus = it.Status
			rows[i].LastAt = it.CreatedAt
		}
	}
	return rows, nil
}

// ---------- 人工复核 ----------

// ModelEvalReviewQuery 待复核列表过滤。
type ModelEvalReviewQuery struct {
	PlanID  uint
	RunID   uint
	Model   string
	CaseKey string
	Limit   int
	Offset  int
}

// ListPendingReviews 待复核结果（新的在前）；不含大字段原始输出。
func (r *ModelEvals) ListPendingReviews(q ModelEvalReviewQuery) ([]ModelEvalResult, int64, error) {
	db := r.db.Model(&ModelEvalResult{}).Where("status = ?", ModelEvalResultPendingReview)
	if q.PlanID > 0 {
		db = db.Where("plan_id = ?", q.PlanID)
	}
	if q.RunID > 0 {
		db = db.Where("run_id = ?", q.RunID)
	}
	if q.Model != "" {
		db = db.Where("model = ?", q.Model)
	}
	if q.CaseKey != "" {
		db = db.Where("case_key = ?", q.CaseKey)
	}
	var total int64
	if err := db.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	limit := q.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []ModelEvalResult
	err := db.Omit("raw_output", "reasoning_text", "output_text").Order("id DESC").Limit(limit).Offset(q.Offset).Find(&out).Error
	return out, total, err
}

// CountPendingReviews 待复核总数（概览角标）。
func (r *ModelEvals) CountPendingReviews() (int64, error) {
	var n int64
	err := r.db.Model(&ModelEvalResult{}).Where("status = ?", ModelEvalResultPendingReview).Count(&n).Error
	return n, err
}

// ErrReviewConflict 结果状态已被他人改动（并发复核或撤销）。
var ErrReviewConflict = errors.New("结果状态已变化，请刷新后重试")

// ApplyReview 以 fromStatus 为前提条件更新复核字段（乐观并发）。
func (r *ModelEvals) ApplyReview(id uint, fromStatus string, fields map[string]any) error {
	tx := r.db.Model(&ModelEvalResult{}).Where("id = ? AND status = ? AND needs_review = ?", id, fromStatus, true).Updates(fields)
	if tx.Error != nil {
		return tx.Error
	}
	if tx.RowsAffected == 0 {
		return ErrReviewConflict
	}
	return nil
}

// ListResultsBySeries 某次运行中同一序列的全部结果（复核后重新聚合序列状态）。
func (r *ModelEvals) ListResultsBySeries(runID uint, seriesKey string) ([]ModelEvalResult, error) {
	var out []ModelEvalResult
	err := r.db.Omit("raw_output", "reasoning_text").Where("run_id = ? AND series_key = ?", runID, seriesKey).Order("id ASC").Find(&out).Error
	return out, err
}

// CountPendingInSeries 序列中仍待复核的数量（决定是否重置 ReviewNotified）。
func (r *ModelEvals) CountPendingInSeries(seriesKey string) (int64, error) {
	var n int64
	err := r.db.Model(&ModelEvalResult{}).Where("series_key = ? AND status = ?", seriesKey, ModelEvalResultPendingReview).Count(&n).Error
	return n, err
}

// RecountRun 按结果重算运行计数（复核改变状态后）。
func (r *ModelEvals) RecountRun(runID uint) error {
	type row struct {
		Status string
		N      int
	}
	var rows []row
	if err := r.db.Model(&ModelEvalResult{}).Select("status, COUNT(*) AS n").Where("run_id = ?", runID).Group("status").Scan(&rows).Error; err != nil {
		return err
	}
	fields := map[string]any{"passed": 0, "failed": 0, "errored": 0, "pending_review": 0, "skipped": 0, "info": 0}
	col := map[string]string{
		ModelEvalResultPass: "passed", ModelEvalResultFail: "failed", ModelEvalResultError: "errored",
		ModelEvalResultPendingReview: "pending_review", ModelEvalResultSkipped: "skipped", ModelEvalResultInfo: "info",
	}
	for _, it := range rows {
		if c, ok := col[it.Status]; ok {
			fields[c] = it.N
		}
	}
	return r.UpdateRunFields(runID, fields)
}

// ---------- 序列状态 ----------

// FindSeriesState 按序列键查状态，不存在返回 nil。
func (r *ModelEvals) FindSeriesState(key string) (*ModelEvalSeriesState, error) {
	var item ModelEvalSeriesState
	err := r.db.Where("series_key = ?", key).First(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// UpsertSeriesState 按序列键写入状态。
func (r *ModelEvals) UpsertSeriesState(item *ModelEvalSeriesState) error {
	item.UpdatedAt = time.Now()
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "series_key"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"plan_id", "model", "case_key", "protocol", "effort", "last_status", "last_run_id",
			"consecutive_fails", "last_notified_status", "last_notified_at", "review_notified",
			"last_fingerprint", "updated_at",
		}),
	}).Create(item).Error
}

// ---------- 全局设置 ----------

// GetSettings 读取全局设置，不存在时返回默认值。
func (r *ModelEvals) GetSettings() (*ModelEvalSettings, error) {
	var item ModelEvalSettings
	err := r.db.First(&item, 1).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &ModelEvalSettings{ID: 1, DailyBudgetUSD: DefaultModelEvalDailyBudgetUSD, MaxItemsPerRun: DefaultModelEvalMaxItemsPerRun}, nil
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

// SaveSettings 保存全局设置。
func (r *ModelEvals) SaveSettings(item *ModelEvalSettings) error {
	item.ID = 1
	return r.db.Save(item).Error
}

// ListByRequestID 同一网关 request id 的全部尝试（按 attempt 升序）。
func (r *GatewayUsageLogs) ListByRequestID(requestID string) ([]GatewayUsageLog, error) {
	var out []GatewayUsageLog
	err := r.db.Where("request_id = ?", requestID).Order("attempt ASC, id ASC").Find(&out).Error
	return out, err
}

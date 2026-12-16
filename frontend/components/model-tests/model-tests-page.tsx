"use client"

import { useCallback, useEffect, useState } from "react"
import { useSearchParams } from "react-router-dom"
import { toast } from "sonner"
import { FlaskConical, Pencil, Play, Plus, RefreshCw, Trash2 } from "lucide-react"
import { apiFetch } from "@/lib/api"
import { dateTime, relativeTime } from "@/lib/format"
import type {
  ModelEvalCase,
  ModelEvalOptions,
  ModelEvalPlan,
  ModelEvalRun,
  ModelEvalSettings,
  ModelEvalSummary,
  ModelEvalSummaryCell,
} from "@/lib/api-types"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { useConfirm } from "@/components/ui/confirm-dialog"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { CasesPanel } from "./cases-panel"
import { PlanDrawer } from "./plan-drawer"
import { RunDetail } from "./run-detail"
import { ReviewsPanel } from "./reviews-panel"
import {
  effortLabel,
  errorMessage,
  isRunActive,
  ms,
  notifyPolicyLabels,
  protocolLabels,
  resultStatusLabels,
  runStatusLabels,
  statusTone,
  tps,
  usd,
} from "./model-tests-utils"

const RUNS_PAGE_SIZE = 20

function OverviewMatrix({
  plans,
  onOpenResultRun,
  onOpenReviews,
}: {
  plans: ModelEvalPlan[]
  onOpenResultRun: (runID: number) => void
  onOpenReviews: () => void
}) {
  const [days, setDays] = useState(7)
  const [planID, setPlanID] = useState("all")
  const [summary, setSummary] = useState<ModelEvalSummary | null>(null)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(() => {
    const q = new URLSearchParams({ days: String(days) })
    if (planID !== "all") q.set("plan_id", planID)
    apiFetch<ModelEvalSummary>(`/model-evals/summary?${q}`)
      .then((s) => {
        setSummary(s)
        setError(null)
      })
      .catch((e) => setError(errorMessage(e)))
  }, [days, planID])
  useEffect(load, [load])

  const openCell = async (c: ModelEvalSummaryCell) => {
    try {
      const r = await apiFetch<{ run_id: number }>(`/model-evals/results/${c.last_result_id}`)
      onOpenResultRun(r.run_id)
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2 text-xs">
        <Select value={String(days)} onValueChange={(v) => setDays(Number(v))}>
          <SelectTrigger className="h-8 w-28">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {[1, 7, 30, 90].map((d) => (
              <SelectItem key={d} value={String(d)}>{`近 ${d} 天`}</SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Select value={planID} onValueChange={setPlanID}>
          <SelectTrigger className="h-8 w-48">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="all">{"全部计划与临时运行"}</SelectItem>
            {plans.map((p) => (
              <SelectItem key={p.id} value={String(p.id)}>
                {p.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <Button size="sm" variant="ghost" onClick={load}>
          <RefreshCw className="size-3.5" />
        </Button>
        {summary ? (
          <span className="text-muted-foreground">
            {`今日测试费用 ${usd(summary.daily_spent_usd)}`}
            {summary.settings.daily_budget_usd > 0 ? ` / 每日预算 ${usd(summary.settings.daily_budget_usd)}` : "（每日预算不限）"}
          </span>
        ) : null}
        {summary && summary.pending_review_total > 0 ? (
          <Button size="sm" variant="outline" className="h-7 text-warning" onClick={onOpenReviews} data-testid="overview-pending">
            {`待复核 ${summary.pending_review_total}`}
          </Button>
        ) : null}
      </div>
      {error ? <p className="text-xs text-danger">{error}</p> : null}
      {summary && summary.models.length === 0 ? (
        <div className="rounded-lg border border-dashed p-8 text-center text-xs text-muted-foreground">
          {"还没有测试结果。新建一个计划或临时运行一次。"}
        </div>
      ) : null}
      {summary && summary.models.length > 0 ? (
        <div className="overflow-x-auto rounded-lg border">
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{"模型 \\ 用例"}</TableHead>
                {summary.cases.map((k) => (
                  <TableHead key={k} className="font-mono">
                    {k}
                  </TableHead>
                ))}
              </TableRow>
            </TableHeader>
            <TableBody>
              {summary.models.map((m) => (
                <TableRow key={m}>
                  <TableCell className="font-mono text-xs">{m}</TableCell>
                  {summary.cases.map((k) => {
                    const c = summary.cells.find((x) => x.model === m && x.case_key === k)
                    if (!c) return <TableCell key={k} className="text-xs text-muted-foreground">{"—"}</TableCell>
                    // 通过率不计待复核与仅记录（指纹未设期望）
                    const judged = c.total - c.pending_review - (c.info ?? 0)
                    const rate = judged > 0 ? Math.round((c.passed / judged) * 100) : 0
                    return (
                      <TableCell key={k} className="cursor-pointer text-xs hover:bg-muted/50" onClick={() => openCell(c)}>
                        <div className="flex items-center gap-2">
                          <span className={statusTone(c.last_status)}>{resultStatusLabels[c.last_status] ?? c.last_status}</span>
                          {judged > 0 ? (
                            <span className="text-muted-foreground">{`通过率 ${rate}%（${c.passed}/${judged}）`}</span>
                          ) : (
                            <span className="text-muted-foreground">{`${c.total} 次`}</span>
                          )}
                          {c.pending_review > 0 ? <span className="text-warning">{`待复核 ${c.pending_review}`}</span> : null}
                        </div>
                        <div className="mt-0.5 text-[11px] text-muted-foreground">
                          {`首字 ${ms(c.avg_first_token_ms)} · TPS ${tps(c.avg_tps)} · 耗时 ${ms(c.avg_duration_ms)} · ${usd(c.actual_cost)}`}
                        </div>
                        <div className="text-[11px] text-muted-foreground">{`最近 ${relativeTime(c.last_at)}`}</div>
                      </TableCell>
                    )
                  })}
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      ) : null}
    </div>
  )
}

function PlansPanel({
  plans,
  cases,
  onEdit,
  onChanged,
  onRunStarted,
  onOpenRun,
}: {
  plans: ModelEvalPlan[]
  cases: ModelEvalCase[]
  onEdit: (p: ModelEvalPlan) => void
  onChanged: () => void
  onRunStarted: (run: ModelEvalRun) => void
  onOpenRun: (id: number) => void
}) {
  const { confirm, dialog } = useConfirm()
  const caseKey = (id: number) => cases.find((c) => c.id === id)?.key ?? `#${id}`

  const run = async (p: ModelEvalPlan) => {
    if (p.high_cost_effort && !(await confirm({ title: "包含高强度推理", description: "高强度推理可能产生较高费用，确认立即运行？" }))) return
    try {
      onRunStarted(await apiFetch<ModelEvalRun>(`/model-evals/plans/${p.id}/run`, { method: "POST" }))
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }
  const setEnabled = async (p: ModelEvalPlan, enabled: boolean) => {
    try {
      await apiFetch(`/model-evals/plans/${p.id}/enabled`, { method: "PUT", body: JSON.stringify({ enabled }) })
      onChanged()
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }
  const remove = async (p: ModelEvalPlan) => {
    if (!(await confirm({ title: `删除计划「${p.name}」？`, description: "历史运行记录保留。", destructive: true }))) return
    try {
      await apiFetch(`/model-evals/plans/${p.id}`, { method: "DELETE" })
      onChanged()
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }

  if (plans.length === 0) {
    return <div className="rounded-lg border border-dashed p-8 text-center text-xs text-muted-foreground">{"还没有计划。"}</div>
  }
  return (
    <div className="grid gap-3 lg:grid-cols-2">
      {plans.map((p) => (
        <div key={p.id} className="space-y-2 rounded-lg border bg-card p-3 text-xs">
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <div className="flex flex-wrap items-center gap-1.5">
                <span className="text-sm font-medium">{p.name}</span>
                {p.high_cost_effort ? <Badge variant="outline" className="text-warning">{"高强度推理"}</Badge> : null}
                {p.cron_spec ? <Badge variant="outline" className="font-mono">{p.cron_spec}</Badge> : <Badge variant="secondary">{"仅手动"}</Badge>}
              </div>
              <p className="mt-1 text-muted-foreground">
                {`${p.models.length} 个模型 × ${p.case_ids.length} 个用例 × ${p.protocols.length} 种协议 × ${Math.max(1, p.efforts.length)} 档强度 × ${p.repeat} 次 = ${p.item_count} 项`}
              </p>
            </div>
            <Switch checked={p.enabled} onCheckedChange={(v) => setEnabled(p, v)} aria-label="启用定时" />
          </div>
          <div className="space-y-0.5 text-muted-foreground">
            <p className="break-all">{`模型：${p.models.join("、")}`}</p>
            <p>{`用例：${p.case_ids.map(caseKey).join("、")} · 协议：${p.protocols.map((x) => protocolLabels[x] ?? x).join("、")}`}</p>
            <p>{`强度：${(p.efforts.length ? p.efforts : [""]).map(effortLabel).join("、")} · 并发 ${p.concurrency} · 超时 ${p.timeout_sec}s`}</p>
            <p>
              {`单次上限 ${p.max_cost_per_run_usd > 0 ? usd(p.max_cost_per_run_usd) : "不限"} · 通知：${notifyPolicyLabels[p.notify_policy] ?? p.notify_policy}`}
              {p.consecutive_fail_limit > 0 ? ` · 连续失败 ${p.consecutive_fails}/${p.consecutive_fail_limit} 次停用` : ""}
            </p>
            <p>
              {p.enabled && p.next_run_at ? `下次 ${dateTime(p.next_run_at)}${p.timezone ? `（${p.timezone}）` : ""}` : "未排定定时运行"}
              {p.last_run_at ? ` · 上次 ${relativeTime(p.last_run_at)}` : ""}
            </p>
            {p.disabled_reason ? <p className="text-danger">{p.disabled_reason}</p> : null}
          </div>
          <div className="flex flex-wrap gap-1.5">
            <Button size="sm" onClick={() => run(p)}>
              <Play className="size-3.5" />
              {"立即运行"}
            </Button>
            <Button size="sm" variant="outline" onClick={() => onEdit(p)}>
              <Pencil className="size-3.5" />
              {"编辑"}
            </Button>
            {p.last_run_id > 0 ? (
              <Button size="sm" variant="outline" onClick={() => onOpenRun(p.last_run_id)}>
                {"最近一次运行"}
              </Button>
            ) : null}
            <Button size="sm" variant="outline" className="text-danger" onClick={() => remove(p)}>
              <Trash2 className="size-3.5" />
              {"删除"}
            </Button>
          </div>
        </div>
      ))}
      {dialog}
    </div>
  )
}

function RunsPanel({ refreshKey, onOpenRun }: { refreshKey: number; onOpenRun: (id: number) => void }) {
  const [page, setPage] = useState(1)
  const [data, setData] = useState<{ items: ModelEvalRun[]; total: number } | null>(null)
  const [error, setError] = useState<string | null>(null)
  const load = useCallback(() => {
    apiFetch<{ items: ModelEvalRun[]; total: number }>(`/model-evals/runs?page=${page}&page_size=${RUNS_PAGE_SIZE}`)
      .then((d) => {
        setData(d)
        setError(null)
      })
      .catch((e) => setError(errorMessage(e)))
  }, [page])
  useEffect(load, [load, refreshKey])
  // 有运行中的记录时每 5 秒刷新一次列表
  const hasActive = data?.items.some((r) => isRunActive(r.status)) ?? false
  useEffect(() => {
    if (!hasActive) return
    const t = window.setInterval(load, 5000)
    return () => window.clearInterval(t)
  }, [hasActive, load])

  const pages = data ? Math.max(1, Math.ceil(data.total / RUNS_PAGE_SIZE)) : 1
  return (
    <div className="space-y-2">
      {error ? <p className="text-xs text-danger">{error}</p> : null}
      <div className="overflow-x-auto rounded-lg border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{"#"}</TableHead>
              <TableHead>{"计划"}</TableHead>
              <TableHead>{"触发"}</TableHead>
              <TableHead>{"状态"}</TableHead>
              <TableHead>{"进度"}</TableHead>
              <TableHead>{"通过 / 未通过 / 错误 / 跳过"}</TableHead>
              <TableHead className="text-right">{"实际 / 预估费用"}</TableHead>
              <TableHead>{"开始时间"}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {(data?.items ?? []).map((r) => (
              <TableRow key={r.id} className="cursor-pointer text-xs" onClick={() => onOpenRun(r.id)}>
                <TableCell className="tabular-nums">{r.id}</TableCell>
                <TableCell>{r.plan_name || "临时运行"}</TableCell>
                <TableCell>{r.trigger === "schedule" ? "定时" : "手动"}</TableCell>
                <TableCell className={statusTone(r.status)} title={r.error ?? ""}>
                  {runStatusLabels[r.status] ?? r.status}
                </TableCell>
                <TableCell className="tabular-nums">{`${r.done}/${r.total}`}</TableCell>
                <TableCell className="tabular-nums">{`${r.passed} / ${r.failed} / ${r.errored} / ${r.skipped}`}</TableCell>
                <TableCell className="text-right tabular-nums">{`${usd(r.actual_cost)} / ${usd(r.estimated_cost)}`}</TableCell>
                <TableCell>{dateTime(r.started_at ?? r.created_at)}</TableCell>
              </TableRow>
            ))}
            {data && data.items.length === 0 ? (
              <TableRow>
                <TableCell colSpan={8} className="text-center text-xs text-muted-foreground">
                  {"暂无运行记录"}
                </TableCell>
              </TableRow>
            ) : null}
          </TableBody>
        </Table>
      </div>
      {pages > 1 ? (
        <div className="flex items-center justify-end gap-2 text-xs">
          <Button size="sm" variant="outline" disabled={page <= 1} onClick={() => setPage((p) => p - 1)}>
            {"上一页"}
          </Button>
          <span>{`${page} / ${pages}`}</span>
          <Button size="sm" variant="outline" disabled={page >= pages} onClick={() => setPage((p) => p + 1)}>
            {"下一页"}
          </Button>
        </div>
      ) : null}
    </div>
  )
}

function SettingsPanel() {
  const [form, setForm] = useState<ModelEvalSettings | null>(null)
  useEffect(() => {
    apiFetch<ModelEvalSettings>("/model-evals/settings").then(setForm).catch((e) => toast.error(errorMessage(e)))
  }, [])
  if (!form) return null
  const save = async () => {
    try {
      setForm(await apiFetch<ModelEvalSettings>("/model-evals/settings", { method: "PUT", body: JSON.stringify(form) }))
      toast.success("已保存")
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }
  return (
    <div className="max-w-xl space-y-4 rounded-lg border bg-card p-4 text-xs">
      <div className="space-y-1.5">
        <Label className="text-xs">{"每日测试预算（USD，0 = 不限）"}</Label>
        <Input type="number" min={0} step="0.1" value={form.daily_budget_usd} onChange={(e) => setForm({ ...form, daily_budget_usd: Number(e.target.value) || 0 })} />
        <p className="text-muted-foreground">{"按所有运行的实际费用（自然日）累计；预估加上今日已用超过预算时拒绝启动，运行中触顶则剩余项跳过。"}</p>
      </div>
      <div className="space-y-1.5">
        <Label className="text-xs">{"单次运行组合数上限"}</Label>
        <Input type="number" min={1} max={500} value={form.max_items_per_run} onChange={(e) => setForm({ ...form, max_items_per_run: Number(e.target.value) || 1 })} />
        <p className="text-muted-foreground">{"计划未单独设置时使用，最大 500。"}</p>
      </div>
      <Button size="sm" onClick={save}>
        {"保存"}
      </Button>
    </div>
  )
}

export function ModelTestsPage() {
  const [searchParams, setSearchParams] = useSearchParams()
  const [tab, setTab] = useState(searchParams.get("status") === "pending_review" ? "reviews" : "overview")
  const [pendingTotal, setPendingTotal] = useState(0)
  const [options, setOptions] = useState<ModelEvalOptions | null>(null)
  const [cases, setCases] = useState<ModelEvalCase[]>([])
  const [plans, setPlans] = useState<ModelEvalPlan[]>([])
  const [drawerOpen, setDrawerOpen] = useState(false)
  const [editing, setEditing] = useState<ModelEvalPlan | null>(null)
  const [runsKey, setRunsKey] = useState(0)
  const runParam = Number(searchParams.get("run") || 0)
  const openRunID = runParam > 0 ? runParam : null

  const loadAll = useCallback(() => {
    apiFetch<ModelEvalOptions>("/model-evals/options").then(setOptions).catch((e) => toast.error(errorMessage(e)))
    apiFetch<{ items: ModelEvalCase[] }>("/model-evals/cases").then((d) => setCases(d.items ?? [])).catch((e) => toast.error(errorMessage(e)))
    apiFetch<{ items: ModelEvalPlan[] }>("/model-evals/plans").then((d) => setPlans(d.items ?? [])).catch((e) => toast.error(errorMessage(e)))
    apiFetch<{ total: number }>("/model-evals/reviews/pending?limit=1").then((d) => setPendingTotal(d.total ?? 0)).catch(() => {})
  }, [])
  useEffect(loadAll, [loadAll])

  const openRun = useCallback(
    (id: number | null) => {
      const next = new URLSearchParams(searchParams)
      if (id) next.set("run", String(id))
      else next.delete("run")
      setSearchParams(next, { replace: true })
    },
    [searchParams, setSearchParams],
  )
  const onRunStarted = (run: ModelEvalRun) => {
    toast.success(`运行 #${run.id} 已开始，共 ${run.total} 项`)
    setRunsKey((k) => k + 1)
    loadAll()
    openRun(run.id)
  }
  const onRunChanged = useCallback(() => {
    setRunsKey((k) => k + 1)
    apiFetch<{ total: number }>("/model-evals/reviews/pending?limit=1").then((d) => setPendingTotal(d.total ?? 0)).catch(() => {})
  }, [])

  return (
    <section className="space-y-3">
      <header className="flex flex-wrap items-baseline justify-between gap-2">
        <div>
          <h1 className="flex items-center gap-2 text-lg font-semibold text-foreground">
            <FlaskConical className="size-4" />
            {"模型测试"}
          </h1>
          <p className="text-xs text-muted-foreground">
            {"通过网关密钥走真实路由测试模型：判定回答、记录首字时间 / TPS / 费用，并按计划定时运行。"}
            {options ? <span className="font-mono">{` User-Agent: ${options.user_agent}`}</span> : null}
          </p>
        </div>
        <Button
          size="sm"
          onClick={() => {
            setEditing(null)
            setDrawerOpen(true)
          }}
        >
          <Plus className="size-3.5" />
          {"新建计划 / 临时运行"}
        </Button>
      </header>

      <Tabs value={tab} onValueChange={setTab}>
        <TabsList>
          <TabsTrigger value="overview">{"概览"}</TabsTrigger>
          <TabsTrigger value="plans">{`计划（${plans.length}）`}</TabsTrigger>
          <TabsTrigger value="runs">{"运行记录"}</TabsTrigger>
          <TabsTrigger value="reviews" data-testid="tab-reviews">
            {"待复核"}
            {pendingTotal > 0 ? <Badge variant="secondary" className="ml-1 h-4 px-1 text-[10px]">{pendingTotal}</Badge> : null}
          </TabsTrigger>
          <TabsTrigger value="cases">{`用例库（${cases.length}）`}</TabsTrigger>
          <TabsTrigger value="settings">{"费用设置"}</TabsTrigger>
        </TabsList>
        <TabsContent value="overview">
          <OverviewMatrix key={runsKey} plans={plans} onOpenResultRun={(id) => openRun(id)} onOpenReviews={() => setTab("reviews")} />
        </TabsContent>
        <TabsContent value="plans">
          <PlansPanel
            plans={plans}
            cases={cases}
            onEdit={(p) => {
              setEditing(p)
              setDrawerOpen(true)
            }}
            onChanged={loadAll}
            onRunStarted={onRunStarted}
            onOpenRun={(id) => openRun(id)}
          />
        </TabsContent>
        <TabsContent value="runs">
          <RunsPanel refreshKey={runsKey} onOpenRun={(id) => openRun(id)} />
        </TabsContent>
        <TabsContent value="reviews">
          <ReviewsPanel
            plans={plans}
            refreshKey={runsKey}
            initialRunID={searchParams.get("status") === "pending_review" ? runParam : 0}
            onOpenRun={(id) => openRun(id)}
            onChanged={onRunChanged}
          />
        </TabsContent>
        <TabsContent value="cases">
          <CasesPanel cases={cases} onChanged={loadAll} />
        </TabsContent>
        <TabsContent value="settings">
          <SettingsPanel />
        </TabsContent>
      </Tabs>

      <PlanDrawer
        open={drawerOpen}
        onOpenChange={setDrawerOpen}
        plan={editing}
        options={options}
        cases={cases}
        onSaved={loadAll}
        onRunStarted={onRunStarted}
      />
      <RunDetail runID={openRunID} onOpenChange={(open) => (!open ? openRun(null) : undefined)} onChanged={onRunChanged} />
    </section>
  )
}

"use client"

import { useEffect, useMemo, useState } from "react"
import { toast } from "sonner"
import { AlertTriangle, Calculator, Play, Plus, Save } from "lucide-react"
import { apiFetch } from "@/lib/api"
import type {
  ModelEvalCase,
  ModelEvalEstimate,
  ModelEvalNotifyPolicy,
  ModelEvalOptions,
  ModelEvalPlan,
  ModelEvalPlanInput,
  ModelEvalProtocol,
  ModelEvalRun,
  ModelEvalRunSpec,
} from "@/lib/api-types"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { Badge } from "@/components/ui/badge"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import {
  effortLabel,
  emptyPlanInput,
  errorMessage,
  notifyPolicyLabels,
  planToInput,
  protocolLabels,
  usd,
} from "./model-tests-utils"

interface PlanDrawerProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  plan: ModelEvalPlan | null
  options: ModelEvalOptions | null
  cases: ModelEvalCase[]
  onSaved: () => void
  onRunStarted: (run: ModelEvalRun) => void
}

function toggle<T>(list: T[], v: T, on: boolean): T[] {
  if (on) return list.includes(v) ? list : [...list, v]
  return list.filter((x) => x !== v)
}

function FieldRow({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="space-y-1.5">
      <Label className="text-xs font-medium">{label}</Label>
      {children}
      {hint ? <p className="text-[11px] leading-relaxed text-muted-foreground">{hint}</p> : null}
    </div>
  )
}

function parseFamilies(text: string) {
  return text
    .split(/[,，\s]+/)
    .map((x) => x.trim())
    .filter(Boolean)
}

/** FamiliesInput 逗号分隔的期望模型族：保留输入原文，只把解析结果写回表单。 */
function FamiliesInput({ value, onChange }: { value: string[]; onChange: (v: string[]) => void }) {
  const [text, setText] = useState(value.join(", "))
  useEffect(() => {
    // 外部值变化（打开另一个计划）时同步；与当前输入解析结果一致时保留原文
    setText((cur) => (parseFamilies(cur).join(",") === value.join(",") ? cur : value.join(", ")))
  }, [value])
  return (
    <Input
      value={text}
      placeholder="留空 = 只记录"
      onChange={(e) => {
        setText(e.target.value)
        onChange(parseFamilies(e.target.value))
      }}
    />
  )
}

function specOf(form: ModelEvalPlanInput): ModelEvalRunSpec {
  return {
    gateway_key_id: form.gateway_key_id,
    models: form.models,
    case_ids: form.case_ids,
    protocols: form.protocols,
    efforts: form.efforts,
    repeat: form.repeat,
    concurrency: form.concurrency,
    timeout_sec: form.timeout_sec,
    max_items: form.max_items,
    max_cost_usd: form.max_cost_usd,
    fingerprint_expect: form.fingerprint_expect ?? [],
    fingerprint_top_k: form.fingerprint_top_k ?? 0,
  }
}

export function PlanDrawer({ open, onOpenChange, plan, options, cases, onSaved, onRunStarted }: PlanDrawerProps) {
  const [form, setForm] = useState<ModelEvalPlanInput>(emptyPlanInput())
  const [customModel, setCustomModel] = useState("")
  const [estimate, setEstimate] = useState<ModelEvalEstimate | null>(null)
  const [estimateError, setEstimateError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (!open) return
    const next = plan ? planToInput(plan) : emptyPlanInput()
    if (!plan && options) {
      const firstKey = options.gateway_keys.find((k) => k.active)
      if (firstKey) next.gateway_key_id = firstKey.id
      const candy = cases.find((c) => c.key === "candy.v1" && c.enabled)
      if (candy) next.case_ids = [candy.id]
    }
    setForm(next)
    setEstimate(null)
    setEstimateError(null)
    setCustomModel("")
  }, [open, plan, options, cases])

  const key = options?.gateway_keys.find((k) => k.id === form.gateway_key_id)
  const modelChoices = useMemo(() => {
    const set = new Set<string>(key?.models ?? [])
    for (const m of form.models) set.add(m)
    return Array.from(set)
  }, [key, form.models])
  const highCost = form.efforts.some((e) => options?.efforts.find((o) => o.value === e)?.high_cost)
  const efforts = form.efforts.length > 0 ? form.efforts.length : 1
  const itemCount = form.models.length * form.case_ids.length * form.protocols.length * efforts * Math.max(1, form.repeat)

  const set = <K extends keyof ModelEvalPlanInput>(k: K, v: ModelEvalPlanInput[K]) => {
    setForm((prev) => ({ ...prev, [k]: v }))
    setEstimate(null)
  }

  const runEstimate = async () => {
    setEstimateError(null)
    try {
      const est = await apiFetch<ModelEvalEstimate>("/model-evals/estimate", {
        method: "POST",
        body: JSON.stringify(specOf(form)),
      })
      setEstimate(est)
    } catch (e) {
      setEstimate(null)
      setEstimateError(errorMessage(e))
    }
  }

  const save = async (): Promise<ModelEvalPlan | null> => {
    try {
      const saved = await apiFetch<ModelEvalPlan>(plan ? `/model-evals/plans/${plan.id}` : "/model-evals/plans", {
        method: plan ? "PUT" : "POST",
        body: JSON.stringify(form),
      })
      toast.success(plan ? "计划已保存" : "计划已创建")
      onSaved()
      return saved
    } catch (e) {
      toast.error(errorMessage(e))
      return null
    }
  }

  const handleSave = async (andRun: boolean) => {
    setBusy(true)
    try {
      const saved = await save()
      if (!saved) return
      if (andRun) {
        const run = await apiFetch<ModelEvalRun>(`/model-evals/plans/${saved.id}/run`, { method: "POST" })
        onRunStarted(run)
      }
      onOpenChange(false)
    } catch (e) {
      toast.error(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }

  const handleAdhocRun = async () => {
    setBusy(true)
    try {
      const run = await apiFetch<ModelEvalRun>("/model-evals/runs", {
        method: "POST",
        body: JSON.stringify(specOf(form)),
      })
      onRunStarted(run)
      onOpenChange(false)
    } catch (e) {
      toast.error(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }

  const addCustomModel = () => {
    const m = customModel.trim()
    if (!m) return
    set("models", toggle(form.models, m, true))
    setCustomModel("")
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="w-full gap-0 sm:max-w-2xl">
        <SheetHeader className="border-b">
          <SheetTitle>{plan ? `编辑计划：${plan.name}` : "新建测试计划"}</SheetTitle>
          <SheetDescription>
            {"按 模型 × 用例 × 协议 × 推理强度 × 重复次数 组合运行，请求走真实网关路由与网关密钥。"}
          </SheetDescription>
        </SheetHeader>

        <div className="flex-1 space-y-5 overflow-y-auto px-4 py-4">
          <div className="grid gap-4 sm:grid-cols-2">
            <FieldRow label="计划名称">
              <Input value={form.name} onChange={(e) => set("name", e.target.value)} placeholder="例如：每日糖果题" />
            </FieldRow>
            <FieldRow label="网关密钥" hint="分组由密钥决定，模型列表取自该分组的模型清单。">
              <Select
                value={form.gateway_key_id ? String(form.gateway_key_id) : ""}
                onValueChange={(v) => set("gateway_key_id", Number(v))}
              >
                <SelectTrigger className="w-full">
                  <SelectValue placeholder="选择网关密钥" />
                </SelectTrigger>
                <SelectContent>
                  {(options?.gateway_keys ?? []).map((k) => (
                    <SelectItem key={k.id} value={String(k.id)} disabled={!k.active}>
                      {k.name}
                      <span className="text-muted-foreground">
                        {` · ${k.group_name || `分组 #${k.group_id}`}${k.active ? "" : "（已停用）"}`}
                      </span>
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </FieldRow>
          </div>

          <FieldRow label={`模型（已选 ${form.models.length}）`} hint="可以勾选分组模型清单，也可以手动添加清单外的模型名。">
            <div className="max-h-44 space-y-1 overflow-y-auto rounded-md border p-2">
              {modelChoices.length === 0 ? (
                <p className="text-xs text-muted-foreground">{"该分组还没有模型清单，请手动添加。"}</p>
              ) : (
                modelChoices.map((m) => (
                  <label key={m} className="flex cursor-pointer items-center gap-2 text-xs">
                    <Checkbox
                      checked={form.models.includes(m)}
                      onCheckedChange={(v) => set("models", toggle(form.models, m, v === true))}
                    />
                    <span className="font-mono">{m}</span>
                  </label>
                ))
              )}
            </div>
            <div className="flex gap-2">
              <Input
                value={customModel}
                onChange={(e) => setCustomModel(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") {
                    e.preventDefault()
                    addCustomModel()
                  }
                }}
                placeholder="手动输入模型名"
                className="h-8 text-xs"
              />
              <Button type="button" size="sm" variant="outline" onClick={addCustomModel}>
                <Plus className="size-3.5" />
                {"添加"}
              </Button>
            </div>
          </FieldRow>

          <FieldRow label={`用例（已选 ${form.case_ids.length}）`}>
            <div className="space-y-1 rounded-md border p-2">
              {cases.map((c) => (
                <label key={c.id} className="flex cursor-pointer items-center gap-2 text-xs">
                  <Checkbox
                    checked={form.case_ids.includes(c.id)}
                    disabled={!c.enabled && !form.case_ids.includes(c.id)}
                    onCheckedChange={(v) => set("case_ids", toggle(form.case_ids, c.id, v === true))}
                  />
                  <span className="font-mono">{c.key}</span>
                  <span className="text-muted-foreground">{c.name}</span>
                  {c.builtin ? <Badge variant="secondary">{"内置"}</Badge> : null}
                  {!c.enabled ? <Badge variant="outline">{"已停用"}</Badge> : null}
                </label>
              ))}
            </div>
          </FieldRow>

          {cases.some((c) => c.judge_type === "fingerprint" && form.case_ids.includes(c.id)) ? (
            <div className="grid gap-4 sm:grid-cols-[1fr_8rem]" data-testid="fingerprint-expect">
              <FieldRow
                label="指纹期望模型族"
                hint="逗号分隔，如 claude-sonnet-4, gpt-5。按模型 id 或模型族匹配（全等或前缀加分隔符）；留空只记录排名，不计入通过率。仅能在参考库内排名，结果不能作为证据。"
              >
                <FamiliesInput value={form.fingerprint_expect ?? []} onChange={(v) => set("fingerprint_expect", v)} />
              </FieldRow>
              <FieldRow label="Top-K" hint="0 = 只看 Top-1">
                <Input
                  type="number"
                  min={0}
                  max={10}
                  value={form.fingerprint_top_k ?? 0}
                  onChange={(e) => set("fingerprint_top_k", Math.max(0, Math.min(10, Number(e.target.value) || 0)))}
                />
              </FieldRow>
            </div>
          ) : null}

          <div className="grid gap-4 sm:grid-cols-2">
            <FieldRow label="协议">
              <div className="space-y-1 rounded-md border p-2">
                {(options?.protocols ?? []).map((p: ModelEvalProtocol) => (
                  <label key={p} className="flex cursor-pointer items-center gap-2 text-xs">
                    <Checkbox
                      checked={form.protocols.includes(p)}
                      onCheckedChange={(v) => set("protocols", toggle(form.protocols, p, v === true))}
                    />
                    {protocolLabels[p] ?? p}
                  </label>
                ))}
              </div>
            </FieldRow>
            <FieldRow label="推理强度" hint="「默认」不发送推理参数；Anthropic 按档位换算 thinking 预算。">
              <div className="grid grid-cols-2 gap-1 rounded-md border p-2">
                {(options?.efforts ?? []).map((o) => (
                  <label key={o.value || "default"} className="flex cursor-pointer items-center gap-2 text-xs">
                    <Checkbox
                      checked={form.efforts.includes(o.value)}
                      onCheckedChange={(v) => set("efforts", toggle(form.efforts, o.value, v === true))}
                    />
                    <span>{effortLabel(o.value)}</span>
                    {o.high_cost ? <span className="text-[10px] text-warning">{"高费用"}</span> : null}
                  </label>
                ))}
              </div>
            </FieldRow>
          </div>

          {highCost ? (
            <div className="flex items-start gap-2 rounded-md border border-warning/40 bg-warning/10 p-2 text-xs text-warning">
              <AlertTriangle className="mt-0.5 size-3.5 shrink-0" />
              {"已选高强度推理（high / xhigh / max / auto），推理 token 可能是普通请求的数倍到数十倍，请先预估费用并设置单次上限。"}
            </div>
          ) : null}

          <div className="grid gap-4 sm:grid-cols-3">
            <FieldRow label="重复次数">
              <Input type="number" min={1} max={20} value={form.repeat} onChange={(e) => set("repeat", Number(e.target.value) || 1)} />
            </FieldRow>
            <FieldRow label="并发">
              <Input type="number" min={1} max={16} value={form.concurrency} onChange={(e) => set("concurrency", Number(e.target.value) || 1)} />
            </FieldRow>
            <FieldRow label="单项超时（秒）">
              <Input type="number" min={10} max={1800} value={form.timeout_sec} onChange={(e) => set("timeout_sec", Number(e.target.value) || 300)} />
            </FieldRow>
          </div>

          <div className="grid gap-4 sm:grid-cols-2">
            <FieldRow
              label="Cron（5 字段，可留空）"
              hint={`留空表示只手动运行；最小间隔 ${options?.min_cron_interval_minutes ?? 15} 分钟，例如 0 9 * * *（每天 9 点）。`}
            >
              <Input value={form.cron_spec} onChange={(e) => set("cron_spec", e.target.value)} placeholder="0 9 * * *" className="font-mono" />
            </FieldRow>
            <FieldRow label="时区" hint="IANA 时区名，留空使用服务器时区。">
              <Input value={form.timezone} onChange={(e) => set("timezone", e.target.value)} placeholder="Asia/Shanghai" className="font-mono" />
            </FieldRow>
          </div>

          <div className="grid gap-4 sm:grid-cols-3">
            <FieldRow label="单次费用上限（USD）" hint="0 = 不限；预估超过即拒绝启动，运行中实际费用触顶后剩余项跳过。">
              <Input type="number" min={0} step="0.01" value={form.max_cost_usd} onChange={(e) => set("max_cost_usd", Number(e.target.value) || 0)} />
            </FieldRow>
            <FieldRow label="组合数上限" hint="0 = 使用全局设置。">
              <Input type="number" min={0} max={500} value={form.max_items} onChange={(e) => set("max_items", Number(e.target.value) || 0)} />
            </FieldRow>
            <FieldRow label="连续失败停用" hint="0 = 不自动停用。">
              <Input
                type="number"
                min={0}
                max={100}
                value={form.consecutive_fail_limit}
                onChange={(e) => set("consecutive_fail_limit", Number(e.target.value) || 0)}
              />
            </FieldRow>
          </div>

          <div className="grid gap-4 sm:grid-cols-2">
            <FieldRow label="通知策略" hint="在「通知渠道」里订阅「模型测试」事件后生效。">
              <Select value={form.notify_policy} onValueChange={(v) => set("notify_policy", v as ModelEvalNotifyPolicy)}>
                <SelectTrigger className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(Object.keys(notifyPolicyLabels) as ModelEvalNotifyPolicy[]).map((p) => (
                    <SelectItem key={p} value={p}>
                      {notifyPolicyLabels[p]}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </FieldRow>
            <FieldRow label="启用定时">
              <div className="flex h-9 items-center gap-2">
                <Switch checked={form.enabled} onCheckedChange={(v) => set("enabled", v)} />
                <span className="text-xs text-muted-foreground">{form.enabled ? "按 cron 自动运行" : "已停用（仍可手动运行）"}</span>
              </div>
            </FieldRow>
          </div>

          <div className="space-y-2 rounded-md border bg-muted/30 p-3 text-xs">
            <div className="flex items-center justify-between gap-2">
              <span>
                {"组合数 "}
                <span className="font-semibold text-foreground">{itemCount}</span>
                {estimate ? (
                  <>
                    {" · 预估 "}
                    <span className="font-semibold text-foreground">{usd(estimate.total_cost)}</span>
                    {` · ${estimate.from_history} 项参考历史用量`}
                  </>
                ) : null}
              </span>
              <Button type="button" size="sm" variant="outline" onClick={runEstimate}>
                <Calculator className="size-3.5" />
                {"预估费用"}
              </Button>
            </div>
            {estimateError ? <p className="text-danger">{estimateError}</p> : null}
            {estimate ? (
              <div className="space-y-1 text-muted-foreground">
                {estimate.exceeds_max_cost ? <p className="text-danger">{`预估超过单次上限 ${usd(estimate.max_cost_usd)}，将被拒绝启动。`}</p> : null}
                {estimate.exceeds_daily_budget ? (
                  <p className="text-danger">
                    {`今日已用 ${usd(estimate.daily_spent_usd)}，加上本次预估超过每日预算 ${usd(estimate.daily_budget_usd)}。`}
                  </p>
                ) : null}
                {estimate.unpriced_models.length > 0 ? (
                  <p className="text-warning">{`以下模型查不到单价，按 $0 预估：${estimate.unpriced_models.join("、")}`}</p>
                ) : null}
                <p>{"无历史用量时，输出按用例的最大输出 token 估算（偏保守）。"}</p>
              </div>
            ) : null}
          </div>
        </div>

        <SheetFooter className="flex-row flex-wrap justify-end gap-2 border-t">
          <Button type="button" variant="outline" disabled={busy} onClick={handleAdhocRun}>
            <Play className="size-3.5" />
            {"临时运行（不保存）"}
          </Button>
          <Button type="button" variant="outline" disabled={busy} onClick={() => handleSave(true)}>
            <Play className="size-3.5" />
            {"保存并运行"}
          </Button>
          <Button type="button" disabled={busy} onClick={() => handleSave(false)}>
            <Save className="size-3.5" />
            {"保存"}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}

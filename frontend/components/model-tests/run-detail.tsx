"use client"

import { Fragment, useCallback, useEffect, useState } from "react"
import { toast } from "sonner"
import { ChevronDown, ChevronRight, Copy, Square } from "lucide-react"
import { apiFetch } from "@/lib/api"
import { copyText } from "@/lib/clipboard"
import { dateTime } from "@/lib/format"
import type { ModelEvalResult, ModelEvalRun, ModelEvalVerdict } from "@/lib/api-types"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
import { Progress } from "@/components/ui/progress"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import {
  effortLabel,
  errorMessage,
  isRunActive,
  ms,
  protocolLabels,
  resultStatusLabels,
  runStatusLabels,
  statusTone,
  streamRunEvents,
  tps,
  usd,
} from "./model-tests-utils"
import { FingerprintCandidates, HtmlPreview, ReviewForm } from "./result-review"

interface RunDetailProps {
  runID: number | null
  onOpenChange: (open: boolean) => void
  onChanged?: () => void
}

function mergeResults(prev: ModelEvalResult[], incoming: ModelEvalResult[]) {
  if (incoming.length === 0) return prev
  const byID = new Map(prev.map((r) => [r.id, r]))
  for (const r of incoming) byID.set(r.id, r)
  return Array.from(byID.values()).sort((a, b) => a.id - b.id)
}

function verdictText(raw?: string) {
  if (!raw) return ""
  try {
    const v = JSON.parse(raw) as ModelEvalVerdict
    const d = v.detail ?? {}
    const parts: string[] = []
    if (typeof d.pattern === "string") parts.push(`正则 ${d.pattern}`)
    if (typeof d.match === "string") parts.push(`命中「${d.match}」`)
    if (typeof d.snippet === "string") parts.push(`上下文：${d.snippet}`)
    if (typeof d.reason === "string") parts.push(d.reason)
    if (parts.length === 0 && v.needs_review) return "需要人工复核"
    return parts.join(" · ") || resultStatusLabels[v.status] || v.status
  } catch {
    return raw
  }
}

function verdictDetail(raw?: string): Record<string, unknown> {
  if (!raw) return {}
  try {
    return (JSON.parse(raw) as ModelEvalVerdict).detail ?? {}
  } catch {
    return {}
  }
}

export function ResultDetail({ id, onReviewed }: { id: number; onReviewed?: (r: ModelEvalResult) => void }) {
  const [item, setItem] = useState<ModelEvalResult | null>(null)
  const [error, setError] = useState<string | null>(null)
  useEffect(() => {
    apiFetch<ModelEvalResult>(`/model-evals/results/${id}`).then(setItem).catch((e) => setError(errorMessage(e)))
  }, [id])
  if (error) return <p className="text-xs text-danger">{error}</p>
  if (!item) return <p className="text-xs text-muted-foreground">{"加载中…"}</p>
  const detail = verdictDetail(item.verdict)
  const rows: Array<[string, string]> = [
    ["request id", item.request_id || "—"],
    ["上游", `${item.provider_name || item.source_group_name || "—"} · ${item.upstream_model || "—"} · ${item.upstream_protocol || "—"}`],
    ["HTTP / 结束原因", `${item.http_status || "—"} / ${item.finish_reason || "—"}`],
    ["请求强度 / 回读强度", `${effortLabel(item.reasoning_effort)} / ${item.effort_echo || "—"}${item.effort_mismatch ? "（不一致）" : ""}`],
    ["token（输入 / 缓存读 / 输出 / 推理）", `${item.input_tokens} / ${item.cache_read_tokens} / ${item.output_tokens} / ${item.reasoning_tokens}`],
    ["耗时 / 首字（网关）", `${ms(item.duration_ms)} / ${ms(item.first_token_ms)}`],
    ["耗时 / 首字（客户端）", `${ms(item.client_duration_ms)} / ${ms(item.client_first_token_ms)}`],
    ["TPS", `${tps(item.tps)}${item.tps_includes_first_token ? "（含首字等待）" : ""}`],
    ["费用（实际 / 原价 / 预估）", `${usd(item.actual_cost)} / ${usd(item.total_cost)} / ${usd(item.estimated_cost)}`],
    ["尝试次数", String(item.attempt_count)],
    ["输出 SHA-256", item.output_sha256 || "—"],
  ]
  return (
    <div className="space-y-3 text-xs">
      <div className="grid gap-x-4 gap-y-1 sm:grid-cols-2">
        {rows.map(([k, v]) => (
          <div key={k} className="flex gap-2">
            <span className="shrink-0 text-muted-foreground">{k}</span>
            <span className="break-all font-mono">{v}</span>
            {k === "request id" && item.request_id ? (
              <button
                type="button"
                className="text-muted-foreground hover:text-foreground"
                onClick={() => copyText(item.request_id).then(() => toast.success("已复制 request id"))}
                aria-label="复制 request id"
              >
                <Copy className="size-3" />
              </button>
            ) : null}
          </div>
        ))}
      </div>
      {item.warning ? <p className="text-warning">{item.warning}</p> : null}
      {item.error_message ? <p className="text-danger">{`${item.error_type}：${item.error_message}`}</p> : null}
      {item.verdict ? <p className="text-muted-foreground">{`判定：${verdictText(item.verdict)}`}</p> : null}
      {item.output_truncated ? <p className="text-warning">{"输出过长，已截断保存。"}</p> : null}
      <FingerprintCandidates detail={detail} />
      {item.needs_review || "fenced" in detail ? <HtmlPreview resultID={item.id} /> : null}
      <ReviewForm
        item={item}
        onChanged={(r) => {
          setItem({ ...item, ...r })
          onReviewed?.(r)
        }}
      />
      <details open>
        <summary className="cursor-pointer font-medium">{"最终回答（判定只看这一段）"}</summary>
        <pre className="mt-1 max-h-64 overflow-auto whitespace-pre-wrap rounded bg-muted p-2">{item.output_text || "（空）"}</pre>
      </details>
      {item.reasoning_text ? (
        <details>
          <summary className="cursor-pointer font-medium">{"推理内容"}</summary>
          <pre className="mt-1 max-h-64 overflow-auto whitespace-pre-wrap rounded bg-muted p-2">{item.reasoning_text}</pre>
        </details>
      ) : null}
      <details>
        <summary className="cursor-pointer font-medium">{"原始输出"}</summary>
        <pre className="mt-1 max-h-80 overflow-auto whitespace-pre-wrap break-all rounded bg-muted p-2 font-mono text-[11px]">
          {item.raw_output || "（空）"}
        </pre>
      </details>
    </div>
  )
}

export function RunDetail({ runID, onOpenChange, onChanged }: RunDetailProps) {
  const [run, setRun] = useState<ModelEvalRun | null>(null)
  const [results, setResults] = useState<ModelEvalResult[]>([])
  const [expanded, setExpanded] = useState<number | null>(null)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(async (id: number) => {
    const [r, list] = await Promise.all([
      apiFetch<ModelEvalRun>(`/model-evals/runs/${id}`),
      apiFetch<{ items: ModelEvalResult[] }>(`/model-evals/runs/${id}/results`),
    ])
    setRun(r)
    setResults(list.items ?? [])
    return r
  }, [])

  useEffect(() => {
    if (runID == null) return
    setRun(null)
    setResults([])
    setExpanded(null)
    setError(null)
    const ctrl = new AbortController()
    load(runID)
      .then((r) => {
        if (!isRunActive(r.status) || ctrl.signal.aborted) return
        return streamRunEvents(
          runID,
          (ev) => {
            setRun(ev.run)
            setResults((prev) => mergeResults(prev, ev.results))
            if (ev.type === "done") onChanged?.()
          },
          ctrl.signal,
        )
      })
      .catch((e) => {
        if (!ctrl.signal.aborted) setError(errorMessage(e))
      })
    return () => ctrl.abort()
  }, [runID, load, onChanged])

  const cancel = async () => {
    if (!run) return
    try {
      await apiFetch(`/model-evals/runs/${run.id}/cancel`, { method: "POST" })
      toast.success("已请求取消，正在执行的请求会被中止，剩余项标记为跳过")
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }

  const pct = run && run.total > 0 ? Math.round((run.done / run.total) * 100) : 0

  return (
    <Sheet open={runID != null} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="w-full gap-0 sm:max-w-4xl">
        <SheetHeader className="border-b">
          <SheetTitle>
            {run ? `运行 #${run.id}${run.plan_name ? ` · ${run.plan_name}` : " · 临时运行"}` : "运行详情"}
          </SheetTitle>
          <SheetDescription asChild>
            <div className="space-y-2">
              {run ? (
                <>
                  <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                    <span className={statusTone(run.status)}>{runStatusLabels[run.status] ?? run.status}</span>
                    <span>{`${run.done}/${run.total} 项`}</span>
                    <span>{`通过 ${run.passed} · 未通过 ${run.failed} · 错误 ${run.errored} · 待复核 ${run.pending_review} · 仅记录 ${run.info ?? 0} · 跳过 ${run.skipped}`}</span>
                    {run.warnings > 0 ? <span className="text-warning">{`${run.warnings} 项有提示`}</span> : null}
                    <span>{`实际 ${usd(run.actual_cost)} / 预估 ${usd(run.estimated_cost)}${run.max_cost > 0 ? ` / 上限 ${usd(run.max_cost)}` : ""}`}</span>
                    <span>{`token 入 ${run.input_tokens} · 出 ${run.output_tokens} · 推理 ${run.reasoning_tokens}`}</span>
                    <span>{dateTime(run.started_at ?? run.created_at)}</span>
                  </div>
                  {isRunActive(run.status) ? (
                    <div className="flex items-center gap-2">
                      <Progress value={pct} className="h-1.5 flex-1" />
                      <Button size="sm" variant="outline" onClick={cancel} disabled={run.cancel_requested}>
                        <Square className="size-3.5" />
                        {run.cancel_requested ? "正在取消" : "取消运行"}
                      </Button>
                    </div>
                  ) : null}
                  {run.error ? <p className="text-xs text-danger">{run.error}</p> : null}
                </>
              ) : (
                <span className="text-xs">{error ?? "加载中…"}</span>
              )}
            </div>
          </SheetDescription>
        </SheetHeader>
        <div className="flex-1 overflow-y-auto px-2 py-2">
          {error && run ? <p className="px-2 text-xs text-danger">{error}</p> : null}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead className="w-6" />
                <TableHead>{"模型"}</TableHead>
                <TableHead>{"用例"}</TableHead>
                <TableHead>{"协议"}</TableHead>
                <TableHead>{"强度"}</TableHead>
                <TableHead>{"结果"}</TableHead>
                <TableHead className="text-right">{"首字"}</TableHead>
                <TableHead className="text-right">{"耗时"}</TableHead>
                <TableHead className="text-right">{"TPS"}</TableHead>
                <TableHead className="text-right">{"输出 token"}</TableHead>
                <TableHead className="text-right">{"费用"}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {results.map((r) => (
                <Fragment key={r.id}>
                  <TableRow
                    className="cursor-pointer text-xs"
                    onClick={() => setExpanded((cur) => (cur === r.id ? null : r.id))}
                  >
                    <TableCell>{expanded === r.id ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}</TableCell>
                    <TableCell className="font-mono">{r.model}</TableCell>
                    <TableCell className="font-mono">
                      {r.case_key}
                      {r.repeat_index > 0 ? <span className="text-muted-foreground">{` #${r.repeat_index + 1}`}</span> : null}
                    </TableCell>
                    <TableCell>{protocolLabels[r.protocol] ?? r.protocol}</TableCell>
                    <TableCell>
                      {effortLabel(r.reasoning_effort)}
                      {r.effort_mismatch ? <Badge variant="outline" className="ml-1 text-warning">{`回读 ${r.effort_echo}`}</Badge> : null}
                    </TableCell>
                    <TableCell className={statusTone(r.status)} title={r.error_message || r.warning || ""}>
                      {resultStatusLabels[r.status] ?? r.status}
                      {r.warning ? <span className="ml-1 text-warning">{"⚠"}</span> : null}
                    </TableCell>
                    <TableCell className="text-right tabular-nums">{ms(r.first_token_ms ?? r.client_first_token_ms)}</TableCell>
                    <TableCell className="text-right tabular-nums">{ms(r.duration_ms)}</TableCell>
                    <TableCell className="text-right tabular-nums">{tps(r.tps)}</TableCell>
                    <TableCell className="text-right tabular-nums">{r.output_tokens}</TableCell>
                    <TableCell className="text-right tabular-nums">{usd(r.actual_cost)}</TableCell>
                  </TableRow>
                  {expanded === r.id ? (
                    <TableRow>
                      <TableCell colSpan={11} className="bg-muted/20 whitespace-normal">
                        <ResultDetail
                          id={r.id}
                          onReviewed={(updated) => {
                            setResults((prev) => prev.map((x) => (x.id === updated.id ? { ...x, ...updated } : x)))
                            if (run) apiFetch<ModelEvalRun>(`/model-evals/runs/${run.id}`).then(setRun).catch(() => {})
                            onChanged?.()
                          }}
                        />
                      </TableCell>
                    </TableRow>
                  ) : null}
                </Fragment>
              ))}
              {results.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={11} className="text-center text-xs text-muted-foreground">
                    {run && isRunActive(run.status) ? "等待第一项完成…" : "没有结果"}
                  </TableCell>
                </TableRow>
              ) : null}
            </TableBody>
          </Table>
        </div>
      </SheetContent>
    </Sheet>
  )
}

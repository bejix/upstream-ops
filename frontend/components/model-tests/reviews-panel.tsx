"use client"

import { Fragment, useCallback, useEffect, useState } from "react"
import { ChevronDown, ChevronRight, RefreshCw } from "lucide-react"
import { apiFetch } from "@/lib/api"
import { relativeTime } from "@/lib/format"
import type { ModelEvalPendingReviews, ModelEvalPlan, ModelEvalResult } from "@/lib/api-types"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { effortLabel, errorMessage, protocolLabels } from "./model-tests-utils"
import { ResultDetail } from "./run-detail"

interface ReviewsPanelProps {
  plans: ModelEvalPlan[]
  refreshKey: number
  initialRunID?: number
  onOpenRun: (id: number) => void
  onChanged: () => void
}

/** ReviewsPanel 待复核列表：按计划 / 模型 / 用例筛选，展开即可预览与复核。 */
export function ReviewsPanel({ plans, refreshKey, initialRunID, onOpenRun, onChanged }: ReviewsPanelProps) {
  const [planID, setPlanID] = useState("all")
  const [model, setModel] = useState("")
  const [caseKey, setCaseKey] = useState("")
  const [runID, setRunID] = useState(initialRunID ?? 0)
  const [data, setData] = useState<ModelEvalPendingReviews | null>(null)
  const [expanded, setExpanded] = useState<number | null>(null)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(() => {
    const q = new URLSearchParams({ limit: "100" })
    if (planID !== "all") q.set("plan_id", planID)
    if (model.trim()) q.set("model", model.trim())
    if (caseKey.trim()) q.set("case_key", caseKey.trim())
    if (runID > 0) q.set("run_id", String(runID))
    apiFetch<ModelEvalPendingReviews>(`/model-evals/reviews/pending?${q}`)
      .then((d) => {
        setData(d)
        setError(null)
      })
      .catch((e) => setError(errorMessage(e)))
  }, [planID, model, caseKey, runID])
  useEffect(load, [load, refreshKey])

  const reviewed = (r: ModelEvalResult) => {
    if (r.status === "pending_review") return
    setData((d) => (d ? { items: d.items.filter((x) => x.id !== r.id), total: Math.max(0, d.total - 1) } : d))
    setExpanded(null)
    onChanged()
  }

  return (
    <div className="space-y-3" data-testid="model-eval-reviews">
      <div className="flex flex-wrap items-center gap-2 text-xs">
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
        <Input className="h-8 w-44" placeholder="模型" value={model} onChange={(e) => setModel(e.target.value)} />
        <Input className="h-8 w-44" placeholder="用例键" value={caseKey} onChange={(e) => setCaseKey(e.target.value)} />
        {runID > 0 ? (
          <Button size="sm" variant="outline" onClick={() => setRunID(0)}>
            {`运行 #${runID} ✕`}
          </Button>
        ) : null}
        <Button size="sm" variant="ghost" onClick={load} aria-label="刷新">
          <RefreshCw className="size-3.5" />
        </Button>
        {data ? <span className="text-muted-foreground">{`共 ${data.total} 项待复核`}</span> : null}
      </div>
      {error ? <p className="text-xs text-danger">{error}</p> : null}
      <div className="overflow-x-auto rounded-lg border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead className="w-6" />
              <TableHead>{"模型"}</TableHead>
              <TableHead>{"用例"}</TableHead>
              <TableHead>{"协议"}</TableHead>
              <TableHead>{"强度"}</TableHead>
              <TableHead>{"运行"}</TableHead>
              <TableHead>{"时间"}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {(data?.items ?? []).map((r) => (
              <Fragment key={r.id}>
                <TableRow className="cursor-pointer text-xs" onClick={() => setExpanded((cur) => (cur === r.id ? null : r.id))}>
                  <TableCell>{expanded === r.id ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5" />}</TableCell>
                  <TableCell className="font-mono">{r.model}</TableCell>
                  <TableCell className="font-mono">
                    {r.case_key}
                    {r.warning ? <span className="ml-1 text-warning" title={r.warning}>{"⚠"}</span> : null}
                  </TableCell>
                  <TableCell>{protocolLabels[r.protocol] ?? r.protocol}</TableCell>
                  <TableCell>{effortLabel(r.reasoning_effort)}</TableCell>
                  <TableCell>
                    <button
                      type="button"
                      className="text-brand hover:underline"
                      onClick={(e) => {
                        e.stopPropagation()
                        onOpenRun(r.run_id)
                      }}
                    >
                      {`#${r.run_id}`}
                    </button>
                  </TableCell>
                  <TableCell>{relativeTime(r.created_at)}</TableCell>
                </TableRow>
                {expanded === r.id ? (
                  <TableRow>
                    <TableCell colSpan={7} className="bg-muted/20 whitespace-normal">
                      <ResultDetail id={r.id} onReviewed={reviewed} />
                    </TableCell>
                  </TableRow>
                ) : null}
              </Fragment>
            ))}
            {data && data.items.length === 0 ? (
              <TableRow>
                <TableCell colSpan={7} className="text-center text-xs text-muted-foreground">
                  {"没有待复核的结果"}
                </TableCell>
              </TableRow>
            ) : null}
          </TableBody>
        </Table>
      </div>
    </div>
  )
}

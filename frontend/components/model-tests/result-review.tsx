"use client"

import { useEffect, useState } from "react"
import { toast } from "sonner"
import { apiFetch, getToken, notifyUnauthorized } from "@/lib/api"
import { dateTime } from "@/lib/format"
import type { ModelEvalFingerprintCandidate, ModelEvalResult, ModelEvalReviewInput } from "@/lib/api-types"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { errorMessage } from "./model-tests-utils"

/**
 * HtmlPreview 隔离预览：用带鉴权的 fetch 取服务端清洗后的包装页，只放进 sandbox="" 的 iframe srcdoc。
 * 不加 allow-scripts / allow-same-origin / allow-forms / allow-top-navigation，模型输出不会在后台同源页面里执行。
 */
export function HtmlPreview({ resultID }: { resultID: number }) {
  const [doc, setDoc] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  useEffect(() => {
    const ctrl = new AbortController()
    const token = getToken()
    setDoc(null)
    setError(null)
    fetch(`/api/model-evals/results/${resultID}/preview`, {
      headers: token ? { Authorization: `Bearer ${token}` } : {},
      signal: ctrl.signal,
    })
      .then(async (res) => {
        if (res.status === 401) {
          notifyUnauthorized()
          throw new Error("未登录或会话已过期")
        }
        if (!res.ok) throw new Error(`加载预览失败 (${res.status})`)
        setDoc(await res.text())
      })
      .catch((e) => {
        if (!ctrl.signal.aborted) setError(errorMessage(e))
      })
    return () => ctrl.abort()
  }, [resultID])
  return (
    <div className="space-y-1">
      <p className="text-muted-foreground">
        {"隔离预览：脚本、表单、导航和外部资源不会执行；内联 CSS / SVG 动画可正常播放。"}
      </p>
      {error ? <p className="text-danger">{error}</p> : null}
      {doc == null && !error ? <p className="text-muted-foreground">{"加载预览…"}</p> : null}
      {doc != null ? (
        <iframe
          data-testid="model-eval-html-preview"
          title="模型输出 HTML 预览"
          sandbox=""
          referrerPolicy="no-referrer"
          srcDoc={doc}
          className="h-96 w-full rounded border bg-white"
        />
      ) : null}
    </div>
  )
}

const scores = [1, 2, 3, 4, 5]

/** ReviewForm 人工复核：通过 / 不通过，可选 1–5 分与备注；已复核可撤销。 */
export function ReviewForm({ item, onChanged }: { item: ModelEvalResult; onChanged: (r: ModelEvalResult) => void }) {
  const [passed, setPassed] = useState<boolean | null>(null)
  const [score, setScore] = useState<number | null>(null)
  const [note, setNote] = useState("")
  const [busy, setBusy] = useState(false)

  if (!item.needs_review) return null

  const submit = async () => {
    if (passed == null) return
    setBusy(true)
    try {
      const body: ModelEvalReviewInput = { passed, score, note }
      const r = await apiFetch<ModelEvalResult>(`/model-evals/results/${item.id}/review`, {
        method: "POST",
        body: JSON.stringify(body),
      })
      toast.success("复核已保存")
      setPassed(null)
      setScore(null)
      setNote("")
      onChanged(r)
    } catch (e) {
      toast.error(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }

  const undo = async () => {
    setBusy(true)
    try {
      const r = await apiFetch<ModelEvalResult>(`/model-evals/results/${item.id}/review`, { method: "DELETE" })
      toast.success("已撤销复核")
      onChanged(r)
    } catch (e) {
      toast.error(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }

  if (item.reviewed_at) {
    return (
      <div className="space-y-1 rounded border p-2" data-testid="model-eval-review-done">
        <p>
          <span className={item.review_passed ? "text-success" : "text-danger"}>
            {item.review_passed ? "人工复核：通过" : "人工复核：不通过"}
          </span>
          {item.review_score ? <span className="ml-2">{`${item.review_score} 分`}</span> : null}
          <span className="ml-2 text-muted-foreground">{`${item.reviewed_by || "—"} · ${dateTime(item.reviewed_at)}`}</span>
        </p>
        {item.review_note ? <p className="whitespace-pre-wrap">{item.review_note}</p> : null}
        <Button size="sm" variant="outline" onClick={undo} disabled={busy}>
          {"撤销复核"}
        </Button>
      </div>
    )
  }

  return (
    <div className="space-y-2 rounded border p-2" data-testid="model-eval-review-form">
      <p className="font-medium">{"人工复核"}</p>
      <div className="flex flex-wrap items-center gap-2">
        <Button size="sm" variant={passed === true ? "default" : "outline"} onClick={() => setPassed(true)}>
          {"通过"}
        </Button>
        <Button size="sm" variant={passed === false ? "destructive" : "outline"} onClick={() => setPassed(false)}>
          {"不通过"}
        </Button>
        <span className="ml-2 text-muted-foreground">{"评分（可选）"}</span>
        {scores.map((s) => (
          <Button
            key={s}
            size="sm"
            variant={score === s ? "secondary" : "ghost"}
            className="h-7 w-7 px-0"
            onClick={() => setScore((cur) => (cur === s ? null : s))}
            aria-label={`${s} 分`}
          >
            {s}
          </Button>
        ))}
      </div>
      <Textarea
        value={note}
        onChange={(e) => setNote(e.target.value)}
        placeholder="备注（可选，例如：缺少日出 / 动画流畅）"
        maxLength={2000}
        className="min-h-16 text-xs"
      />
      <Button size="sm" onClick={submit} disabled={busy || passed == null}>
        {"提交复核"}
      </Button>
    </div>
  )
}

/** FingerprintCandidates dubias 候选排名。 */
export function FingerprintCandidates({ detail }: { detail: Record<string, unknown> }) {
  const cands = Array.isArray(detail.candidates) ? (detail.candidates as ModelEvalFingerprintCandidate[]) : []
  if (cands.length === 0) return null
  const expect = Array.isArray(detail.expect) ? (detail.expect as string[]) : []
  const confidence = typeof detail.confidence === "number" ? detail.confidence : null
  return (
    <div className="space-y-1 rounded border p-2" data-testid="model-eval-fingerprint">
      <p className="font-medium">
        {"指纹候选"}
        {confidence != null ? <span className="ml-2 font-normal">{`Top-1 置信度 ${(confidence * 100).toFixed(1)}%`}</span> : null}
        {expect.length > 0 ? (
          <span className="ml-2 font-normal text-muted-foreground">
            {`期望 ${expect.join(", ")}（前 ${String(detail.top_k ?? 1)} 名）`}
          </span>
        ) : (
          <span className="ml-2 font-normal text-muted-foreground">{"未设置期望模型族，只记录"}</span>
        )}
      </p>
      <table className="w-full text-left">
        <thead className="text-muted-foreground">
          <tr>
            <th className="pr-2 font-normal">{"名次"}</th>
            <th className="pr-2 font-normal">{"模型"}</th>
            <th className="pr-2 font-normal">{"模型族"}</th>
            <th className="pr-2 text-right font-normal">{"分数"}</th>
            <th className="text-right font-normal">{"置信度"}</th>
          </tr>
        </thead>
        <tbody>
          {cands.map((c) => (
            <tr key={c.rank} className={c.rank === detail.matched_rank ? "text-success" : ""}>
              <td className="pr-2 tabular-nums">{c.rank}</td>
              <td className="pr-2 font-mono">{c.display_name || c.model}</td>
              <td className="pr-2 font-mono">{c.family}</td>
              <td className="pr-2 text-right tabular-nums">{c.score.toFixed(3)}</td>
              <td className="text-right tabular-nums">{c.probability != null ? `${(c.probability * 100).toFixed(1)}%` : "—"}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <p className="text-warning">{String(detail.note ?? "仅能在参考库内排名，结果不能作为证据")}</p>
      {typeof detail.tokenizer === "string" ? <p className="text-muted-foreground">{detail.tokenizer}</p> : null}
      {typeof detail.bank_built_at === "string" ? (
        <p className="text-muted-foreground">{`参考库构建于 ${detail.bank_built_at}`}</p>
      ) : null}
    </div>
  )
}

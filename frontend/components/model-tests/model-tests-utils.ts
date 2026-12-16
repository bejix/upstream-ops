import { getToken, notifyUnauthorized } from "@/lib/api"
import type {
  ModelEvalNotifyPolicy,
  ModelEvalPlan,
  ModelEvalPlanInput,
  ModelEvalProtocol,
  ModelEvalResultStatus,
  ModelEvalRunStatus,
  ModelEvalStreamEvent,
} from "@/lib/api-types"

export const protocolLabels: Record<ModelEvalProtocol, string> = {
  chat: "OpenAI Chat",
  responses: "OpenAI Responses",
  anthropic: "Anthropic Messages",
}

export const notifyPolicyLabels: Record<ModelEvalNotifyPolicy, string> = {
  on_change: "状态变化时（首次失败 / 恢复）",
  on_fail: "每次失败都通知",
  always: "每次运行都通知",
  never: "不通知",
}

export const runStatusLabels: Record<ModelEvalRunStatus, string> = {
  queued: "排队中",
  running: "运行中",
  succeeded: "全部通过",
  partial: "部分通过",
  failed: "失败",
  canceled: "已取消",
  budget_exceeded: "预算触顶",
}

export const resultStatusLabels: Record<ModelEvalResultStatus, string> = {
  pass: "通过",
  fail: "未通过",
  error: "错误",
  pending_review: "待复核",
  skipped: "跳过",
  info: "仅记录",
}

/** 状态对应的文字颜色（沿用全局 text-success / text-danger / text-warning 语义色）。 */
export function statusTone(status: string): string {
  switch (status) {
    case "pass":
    case "succeeded":
      return "text-success"
    case "fail":
    case "error":
    case "failed":
      return "text-danger"
    case "partial":
    case "pending_review":
    case "budget_exceeded":
      return "text-warning"
    case "running":
    case "queued":
    case "info":
      return "text-brand"
  }
  return "text-muted-foreground"
}

export function isRunActive(status: string) {
  return status === "queued" || status === "running"
}

export function effortLabel(effort: string) {
  return effort === "" ? "默认" : effort
}

export function usd(v?: number | null) {
  if (v == null || !Number.isFinite(v)) return "—"
  if (v === 0) return "$0"
  if (Math.abs(v) < 0.01) return `$${v.toFixed(5)}`
  return `$${v.toFixed(4)}`
}

export function ms(v?: number | null) {
  if (v == null || !Number.isFinite(v)) return "—"
  if (v < 1000) return `${Math.round(v)}ms`
  return `${(v / 1000).toFixed(2)}s`
}

export function tps(v?: number | null) {
  if (v == null || !Number.isFinite(v)) return "—"
  return v.toFixed(1)
}

export function browserTimezone() {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || ""
  } catch {
    return ""
  }
}

export function emptyPlanInput(): ModelEvalPlanInput {
  return {
    name: "",
    enabled: true,
    gateway_key_id: 0,
    models: [],
    case_ids: [],
    protocols: ["chat"],
    efforts: [""],
    repeat: 1,
    concurrency: 2,
    timeout_sec: 300,
    max_items: 0,
    max_cost_usd: 0,
    cron_spec: "",
    timezone: browserTimezone(),
    notify_policy: "on_change",
    consecutive_fail_limit: 0,
    fingerprint_expect: [],
    fingerprint_top_k: 0,
  }
}

export function planToInput(p: ModelEvalPlan): ModelEvalPlanInput {
  return {
    name: p.name,
    enabled: p.enabled,
    gateway_key_id: p.gateway_key_id,
    models: p.models,
    case_ids: p.case_ids,
    protocols: p.protocols,
    efforts: p.efforts.length > 0 ? p.efforts : [""],
    repeat: p.repeat,
    concurrency: p.concurrency,
    timeout_sec: p.timeout_sec,
    max_items: p.max_items_per_run,
    max_cost_usd: p.max_cost_per_run_usd,
    cron_spec: p.cron_spec,
    timezone: p.timezone,
    notify_policy: p.notify_policy,
    consecutive_fail_limit: p.consecutive_fail_limit,
    fingerprint_expect: p.fingerprint_expect ?? [],
    fingerprint_top_k: p.fingerprint_top_k ?? 0,
  }
}

/**
 * streamRunEvents 订阅运行进度（GET SSE，fetch 读取以便附带 Authorization 头）。
 * 运行结束时服务端发送 type=done 并关闭连接。
 */
export async function streamRunEvents(
  runID: number,
  onEvent: (ev: ModelEvalStreamEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const token = getToken()
  const res = await fetch(`/api/model-evals/runs/${runID}/events`, {
    headers: {
      Accept: "text/event-stream",
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
    },
    signal,
  })
  if (res.status === 401) {
    notifyUnauthorized()
    throw new Error("未登录或会话已过期")
  }
  if (!res.ok || !res.body) {
    const body = await res.text().catch(() => "")
    throw new Error(`订阅运行进度失败 (${res.status}): ${body || res.statusText}`)
  }
  const reader = res.body.getReader()
  const decoder = new TextDecoder("utf-8")
  let buf = ""
  const flush = (block: string) => {
    const data = block
      .split("\n")
      .filter((line) => line.startsWith("data:"))
      .map((line) => line.slice(5).trimStart())
      .join("\n")
    if (!data) return
    try {
      onEvent(JSON.parse(data) as ModelEvalStreamEvent)
    } catch {
      /* 忽略无法解析的帧 */
    }
  }
  while (true) {
    const { value, done } = await reader.read()
    if (done) {
      if (buf.trim()) flush(buf)
      return
    }
    buf += decoder.decode(value, { stream: true })
    let idx
    while ((idx = buf.indexOf("\n\n")) >= 0) {
      flush(buf.slice(0, idx))
      buf = buf.slice(idx + 2)
    }
  }
}

/** 从 422 预算错误体里取预估信息。 */
export function errorMessage(e: unknown) {
  return e instanceof Error ? e.message : String(e)
}

"use client"

import { useEffect, useState } from "react"
import { toast } from "sonner"
import { Copy, Pencil, Plus, Trash2 } from "lucide-react"
import { apiFetch } from "@/lib/api"
import type { ModelEvalCase } from "@/lib/api-types"
import { Button } from "@/components/ui/button"
import { Badge } from "@/components/ui/badge"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { useConfirm } from "@/components/ui/confirm-dialog"
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { errorMessage } from "./model-tests-utils"

interface CaseForm {
  key: string
  name: string
  description: string
  prompt: string
  system_prompt: string
  judge_type: string
  pattern: string
  case_insensitive: boolean
  max_output_tokens: number
  stream: boolean
}

function formOf(c?: ModelEvalCase | null): CaseForm {
  let pattern = ""
  let caseInsensitive = false
  if (c?.judge_config) {
    try {
      const cfg = JSON.parse(c.judge_config) as { pattern?: string; case_insensitive?: boolean }
      pattern = cfg.pattern ?? ""
      caseInsensitive = !!cfg.case_insensitive
    } catch {
      /* ignore */
    }
  }
  return {
    key: c?.key ?? "",
    name: c?.name ?? "",
    description: c?.description ?? "",
    prompt: c?.prompt ?? "",
    system_prompt: c?.system_prompt ?? "",
    judge_type: c?.judge_type ?? "regex",
    pattern,
    case_insensitive: caseInsensitive,
    max_output_tokens: c?.max_output_tokens ?? 4096,
    stream: c?.stream ?? true,
  }
}

function CaseDialog({
  open,
  onOpenChange,
  editing,
  onSaved,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  editing: ModelEvalCase | null
  onSaved: () => void
}) {
  const [form, setForm] = useState<CaseForm>(formOf(null))
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    if (open) setForm(formOf(editing))
  }, [open, editing])
  const set = <K extends keyof CaseForm>(k: K, v: CaseForm[K]) => setForm((p) => ({ ...p, [k]: v }))

  const submit = async () => {
    setBusy(true)
    try {
      const body = {
        key: form.key,
        name: form.name,
        description: form.description,
        prompt: form.prompt,
        system_prompt: form.system_prompt,
        judge_type: form.judge_type,
        judge_config:
          form.judge_type === "regex"
            ? { pattern: form.pattern, ...(form.case_insensitive ? { case_insensitive: true } : {}) }
            : null,
        max_output_tokens: form.max_output_tokens,
        stream: form.stream,
      }
      await apiFetch(editing ? `/model-evals/cases/${editing.id}` : "/model-evals/cases", {
        method: editing ? "PUT" : "POST",
        body: JSON.stringify(body),
      })
      toast.success(editing ? "用例已保存" : "用例已创建")
      onSaved()
      onOpenChange(false)
    } catch (e) {
      toast.error(errorMessage(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle>{editing ? `编辑用例 ${editing.key}` : "新建自定义用例"}</DialogTitle>
          <DialogDescription>
            {"题目原文逐字节保存并计算 SHA-256，修改原文或判定配置会使版本号 +1。"}
          </DialogDescription>
        </DialogHeader>
        <div className="space-y-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <div className="space-y-1.5">
              <Label className="text-xs">{"用例键"}</Label>
              <Input value={form.key} disabled={!!editing} onChange={(e) => set("key", e.target.value)} placeholder="my.case.v1" className="font-mono" />
            </div>
            <div className="space-y-1.5">
              <Label className="text-xs">{"名称"}</Label>
              <Input value={form.name} onChange={(e) => set("name", e.target.value)} />
            </div>
          </div>
          <div className="space-y-1.5">
            <Label className="text-xs">{"说明"}</Label>
            <Input value={form.description} onChange={(e) => set("description", e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <Label className="text-xs">{"系统提示词（可选）"}</Label>
            <Textarea rows={2} value={form.system_prompt} onChange={(e) => set("system_prompt", e.target.value)} />
          </div>
          <div className="space-y-1.5">
            <Label className="text-xs">{"题目原文"}</Label>
            <Textarea rows={8} value={form.prompt} onChange={(e) => set("prompt", e.target.value)} className="font-mono text-xs" />
          </div>
          <div className="grid gap-3 sm:grid-cols-3">
            <div className="space-y-1.5">
              <Label className="text-xs">{"判定方式"}</Label>
              <Select value={form.judge_type} onValueChange={(v) => set("judge_type", v)}>
                <SelectTrigger className="w-full">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="regex">{"正则（只匹配最终回答）"}</SelectItem>
                  <SelectItem value="manual">{"人工复核"}</SelectItem>
                </SelectContent>
              </Select>
            </div>
            <div className="space-y-1.5">
              <Label className="text-xs">{"最大输出 token"}</Label>
              <Input type="number" min={0} value={form.max_output_tokens} onChange={(e) => set("max_output_tokens", Number(e.target.value) || 0)} />
            </div>
            <div className="space-y-1.5">
              <Label className="text-xs">{"流式请求"}</Label>
              <div className="flex h-9 items-center">
                <Switch checked={form.stream} onCheckedChange={(v) => set("stream", v)} />
              </div>
            </div>
          </div>
          {form.judge_type === "regex" ? (
            <div className="space-y-1.5">
              <Label className="text-xs">{"正则（RE2 语法，不支持环视）"}</Label>
              <Input value={form.pattern} onChange={(e) => set("pattern", e.target.value)} placeholder="(^|\D)21(\D|$)" className="font-mono" />
              <label className="flex items-center gap-2 text-xs">
                <Switch checked={form.case_insensitive} onCheckedChange={(v) => set("case_insensitive", v)} />
                {"忽略大小写"}
              </label>
            </div>
          ) : null}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {"取消"}
          </Button>
          <Button onClick={submit} disabled={busy}>
            {"保存"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function CasesPanel({ cases, onChanged }: { cases: ModelEvalCase[]; onChanged: () => void }) {
  const [dialogOpen, setDialogOpen] = useState(false)
  const [editing, setEditing] = useState<ModelEvalCase | null>(null)
  const { confirm, dialog } = useConfirm()

  const toggleEnabled = async (c: ModelEvalCase, enabled: boolean) => {
    try {
      await apiFetch(`/model-evals/cases/${c.id}/enabled`, { method: "PUT", body: JSON.stringify({ enabled }) })
      onChanged()
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }
  const clone = async (c: ModelEvalCase) => {
    try {
      const created = await apiFetch<ModelEvalCase>(`/model-evals/cases/${c.id}/clone`, { method: "POST", body: "{}" })
      toast.success(`已克隆为 ${created.key}`)
      onChanged()
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }
  const remove = async (c: ModelEvalCase) => {
    if (!(await confirm({ title: `删除用例 ${c.key}？`, description: "历史结果保留；被计划引用的用例不能删除。", destructive: true }))) return
    try {
      await apiFetch(`/model-evals/cases/${c.id}`, { method: "DELETE" })
      onChanged()
    } catch (e) {
      toast.error(errorMessage(e))
    }
  }

  return (
    <div className="space-y-3">
      <div className="flex justify-end">
        <Button
          size="sm"
          onClick={() => {
            setEditing(null)
            setDialogOpen(true)
          }}
        >
          <Plus className="size-3.5" />
          {"新建用例"}
        </Button>
      </div>
      <div className="grid gap-3 md:grid-cols-2">
        {cases.map((c) => (
          <div key={c.id} className="space-y-2 rounded-lg border bg-card p-3">
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="font-mono text-sm font-medium">{c.key}</span>
                  {c.builtin ? <Badge variant="secondary">{"内置 · 只读"}</Badge> : <Badge variant="outline">{"自定义"}</Badge>}
                  <Badge variant="outline">{`v${c.version}`}</Badge>
                  <Badge variant="outline">{c.judge_type === "regex" ? "正则判定" : "人工复核"}</Badge>
                </div>
                <p className="mt-0.5 text-xs text-foreground">{c.name}</p>
              </div>
              <Switch checked={c.enabled} onCheckedChange={(v) => toggleEnabled(c, v)} aria-label="启用" />
            </div>
            {c.description ? <p className="text-xs leading-relaxed text-muted-foreground">{c.description}</p> : null}
            <details>
              <summary className="cursor-pointer text-xs text-muted-foreground">{"查看原文"}</summary>
              <pre className="mt-1 max-h-60 overflow-auto whitespace-pre-wrap rounded bg-muted p-2 text-[11px]">{c.prompt}</pre>
            </details>
            <p className="break-all font-mono text-[10px] text-muted-foreground">{`sha256 ${c.prompt_sha256}`}</p>
            <div className="flex flex-wrap gap-1.5">
              <Button size="sm" variant="outline" onClick={() => clone(c)}>
                <Copy className="size-3.5" />
                {"克隆"}
              </Button>
              {!c.builtin ? (
                <>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => {
                      setEditing(c)
                      setDialogOpen(true)
                    }}
                  >
                    <Pencil className="size-3.5" />
                    {"编辑"}
                  </Button>
                  <Button size="sm" variant="outline" className="text-danger" onClick={() => remove(c)}>
                    <Trash2 className="size-3.5" />
                    {"删除"}
                  </Button>
                </>
              ) : null}
            </div>
          </div>
        ))}
      </div>
      <CaseDialog open={dialogOpen} onOpenChange={setDialogOpen} editing={editing} onSaved={onChanged} />
      {dialog}
    </div>
  )
}

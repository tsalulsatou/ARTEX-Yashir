"use client";

import * as React from "react";

import { PencilIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Textarea } from "@/components/ui/textarea";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import type { TaskFact, TaskHint, TaskNode } from "@/lib/types";

// intentSummary is the intent's one-line summary, for the origin picker.
function intentSummary(n: TaskNode): string {
  try {
    const payload = n.payload ? (JSON.parse(n.payload) as { summary?: string }) : {};
    const text = (payload.summary ?? "").trim();
    return text.length > 60 ? `${text.slice(0, 60)}…` : text;
  } catch {
    return "";
  }
}

// Operator editing of the exploration graph's facts and hints. The agents write
// these nodes with their tools; this card gives the human the same power — record
// what the agents missed, correct a wrong fact, drop a stale hint.
//
// Deleting a fact keeps its node and clears its content (the chain that produced it
// stays readable in the graph); deleting a hint really removes it.
export function GraphNotesCard({ taskId }: { taskId: string }) {
  const [facts, setFacts] = React.useState<TaskFact[]>([]);
  const [hints, setHints] = React.useState<TaskHint[]>([]);
  // Intents are offered as the fact's origin: a fact bound to one keeps its lineage in
  // the graph (intent -yields-> fact), and deleting it then keeps the node instead of
  // removing it outright.
  const [intents, setIntents] = React.useState<TaskNode[]>([]);
  const [factIntent, setFactIntent] = React.useState("");
  const [busy, setBusy] = React.useState(false);

  const [newFact, setNewFact] = React.useState("");
  const [newFactDetail, setNewFactDetail] = React.useState("");
  const [newHint, setNewHint] = React.useState("");
  const [editing, setEditing] = React.useState<{ kind: "fact" | "hint"; id: number } | null>(null);
  const [editText, setEditText] = React.useState("");

  const load = React.useCallback(async () => {
    try {
      const [f, h, i] = await Promise.all([
        api.taskFacts(taskId, undefined, 100),
        api.taskHints(taskId),
        api.intents(taskId),
      ]);
      setFacts(f.facts);
      setHints(h.hints);
      setIntents(i.filter((n) => n.state !== "deleted"));
    } catch {
      // A transient read failure keeps the last rendered lists.
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
    const timer = setInterval(() => void load(), 20000);
    return () => clearInterval(timer);
  }, [load]);

  async function act(fn: () => Promise<unknown>, okMessage: string) {
    setBusy(true);
    try {
      await fn();
      toast.success(okMessage);
      await load();
    } catch (e) {
      toast.error(t("Operation failed: {error}", { error: (e as Error).message }));
    } finally {
      setBusy(false);
    }
  }

  function publishFact() {
    const summary = newFact.trim();
    if (!summary) return;
    return act(async () => {
      await api.addFact(taskId, {
        summary,
        detail: newFactDetail.trim() || undefined,
        intent_id: factIntent ? Number(factIntent) : undefined,
      });
      setNewFact("");
      setNewFactDetail("");
    }, t("Fact added"));
  }

  function publishHint() {
    const text = newHint.trim();
    if (!text) return;
    return act(async () => {
      await api.addHint(taskId, text);
      setNewHint("");
    }, t("Hint added"));
  }

  function saveEdit() {
    const current = editing;
    const text = editText.trim();
    if (!current || !text) return;
    return act(
      async () =>
        current.kind === "fact"
          ? api.updateFact(taskId, current.id, { summary: text })
          : api.updateHint(taskId, current.id, text),
      t("Saved"),
    ).then(() => setEditing(null));
  }

  function removeFact(fact: TaskFact) {
    if (
      !confirm(
        t(
          "Delete this fact? If it has no links it is deleted outright; otherwise its node stays in the graph and its content is cleared.",
        ),
      )
    )
      return;
    return act(async () => {
      const res = await api.deleteFact(taskId, fact.id);
      toast.success(
        res.deleted === "hard"
          ? t("Fact deleted (it had no links)")
          : t("Fact cleared; its node stays because it carries lineage"),
      );
    }, t("Fact deleted"));
  }

  function removeHint(hint: TaskHint) {
    if (!confirm(t("Delete this hint?"))) return;
    return act(async () => {
      await api.deleteHint(taskId, hint.id);
    }, t("Hint deleted"));
  }

  const editingRow = (kind: "fact" | "hint") => (
    <div className="flex flex-col gap-2">
      <Textarea
        rows={2}
        className="text-sm"
        value={editText}
        onChange={(e) => setEditText(e.target.value)}
        aria-label={kind === "fact" ? t("Fact summary") : t("Hint text")}
      />
      <div className="flex items-center gap-2">
        <Button size="sm" disabled={busy || !editText.trim()} onClick={() => void saveEdit()}>
          {t("Save")}
        </Button>
        <Button size="sm" variant="ghost" onClick={() => setEditing(null)}>
          {t("Cancel")}
        </Button>
      </div>
    </div>
  );

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          {t("Facts and hints")}
          <span className="text-muted-foreground text-xs font-normal">
            {t("(operator edits: the agents read these in their next round)")}
          </span>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {/* Facts */}
        <div className="flex flex-col gap-2">
          <div className="flex items-center justify-between">
            <span className="text-sm font-medium">{t("Facts")}</span>
            <span className="text-muted-foreground text-xs">{t("{count} in total", { count: facts.length })}</span>
          </div>
          <div className="flex flex-col gap-2">
            <Input
              className="h-8 text-sm"
              placeholder={t("A one-sentence conclusion the agents should know")}
              value={newFact}
              onChange={(e) => setNewFact(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void publishFact();
              }}
              disabled={busy}
            />
            <div className="flex flex-wrap items-center gap-2">
              <NativeSelect
                size="sm"
                value={factIntent}
                onChange={(e) => setFactIntent(e.target.value)}
                disabled={busy}
                aria-label={t("Bind to an intent (optional)")}
              >
                <NativeSelectOption value="">{t("Task-level (no intent)")}</NativeSelectOption>
                {intents.map((n) => (
                  <NativeSelectOption key={n.id} value={n.id}>
                    #{n.id} {intentSummary(n)}
                  </NativeSelectOption>
                ))}
              </NativeSelect>
              <Input
                className="h-8 flex-1 text-sm"
                placeholder={t("Detail (optional)")}
                value={newFactDetail}
                onChange={(e) => setNewFactDetail(e.target.value)}
                disabled={busy}
              />
              <Button size="sm" variant="outline" disabled={busy || !newFact.trim()} onClick={() => void publishFact()}>
                <PlusIcon className="size-3.5" /> {t("Add")}
              </Button>
            </div>
          </div>
          {facts.length === 0 ? (
            <p className="text-muted-foreground text-sm">{t("No facts recorded yet.")}</p>
          ) : (
            <div className="flex max-h-72 flex-col gap-1.5 overflow-y-auto">
              {facts.map((fact) => (
                <div key={fact.id} className="rounded-md border px-2.5 py-1.5 text-sm">
                  {editing?.kind === "fact" && editing.id === fact.id ? (
                    editingRow("fact")
                  ) : (
                    <div className="flex items-start gap-2">
                      <span className="text-muted-foreground shrink-0 font-mono text-xs">#{fact.id}</span>
                      <div className="min-w-0 flex-1">
                        <p className={fact.deleted_by_human ? "text-muted-foreground line-through" : ""}>
                          {fact.summary}
                        </p>
                        {fact.detail && <p className="text-muted-foreground mt-0.5 truncate text-xs">{fact.detail}</p>}
                        <div className="mt-1 flex flex-wrap items-center gap-1">
                          {fact.origin && (
                            <Badge variant="secondary" className="text-[10px]">
                              {fact.origin}
                            </Badge>
                          )}
                          {fact.confidence && (
                            <Badge variant="outline" className="text-[10px]">
                              {fact.confidence}
                            </Badge>
                          )}
                          {fact.provenance && (
                            <Badge variant="outline" className="text-[10px]">
                              {fact.provenance}
                            </Badge>
                          )}
                          {fact.intent_id !== undefined && fact.intent_id > 0 && (
                            <span className="text-muted-foreground text-[10px]">#{fact.intent_id}</span>
                          )}
                        </div>
                      </div>
                      <div className="flex shrink-0 items-center gap-0.5">
                        <Button
                          size="sm"
                          variant="ghost"
                          className="h-6 px-1.5"
                          onClick={() => {
                            setEditing({ kind: "fact", id: fact.id });
                            setEditText(fact.summary);
                          }}
                        >
                          <PencilIcon className="size-3.5" />
                        </Button>
                        <Button size="sm" variant="ghost" className="h-6 px-1.5" onClick={() => void removeFact(fact)}>
                          <Trash2Icon className="size-3.5 text-red-500" />
                        </Button>
                      </div>
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>

        {/* Hints */}
        <div className="flex flex-col gap-2 border-t pt-3">
          <div className="flex items-center justify-between">
            <span className="text-sm font-medium">{t("Strategic hints")}</span>
            <span className="text-muted-foreground text-xs">{t("{count} in total", { count: hints.length })}</span>
          </div>
          <div className="flex items-center gap-2">
            <Input
              className="h-8 flex-1 text-sm"
              placeholder={t("Direction the planner should follow next round")}
              value={newHint}
              onChange={(e) => setNewHint(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void publishHint();
              }}
              disabled={busy}
            />
            <Button size="sm" variant="outline" disabled={busy || !newHint.trim()} onClick={() => void publishHint()}>
              <PlusIcon className="size-3.5" /> {t("Add")}
            </Button>
          </div>
          {hints.length === 0 ? (
            <p className="text-muted-foreground text-sm">{t("No hints yet.")}</p>
          ) : (
            <div className="flex max-h-60 flex-col gap-1.5 overflow-y-auto">
              {hints.map((hint) => (
                <div key={hint.id} className="rounded-md border px-2.5 py-1.5 text-sm">
                  {editing?.kind === "hint" && editing.id === hint.id ? (
                    editingRow("hint")
                  ) : (
                    <div className="flex items-start gap-2">
                      <span className="text-muted-foreground shrink-0 font-mono text-xs">#{hint.id}</span>
                      <p className="min-w-0 flex-1">{hint.text}</p>
                      <div className="flex shrink-0 items-center gap-0.5">
                        <Button
                          size="sm"
                          variant="ghost"
                          className="h-6 px-1.5"
                          onClick={() => {
                            setEditing({ kind: "hint", id: hint.id });
                            setEditText(hint.text);
                          }}
                        >
                          <PencilIcon className="size-3.5" />
                        </Button>
                        <Button size="sm" variant="ghost" className="h-6 px-1.5" onClick={() => void removeHint(hint)}>
                          <Trash2Icon className="size-3.5 text-red-500" />
                        </Button>
                      </div>
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}
        </div>
      </CardContent>
    </Card>
  );
}

"use client";

import * as React from "react";

import { ActivityIcon, NetworkIcon, PlayIcon, RefreshCwIcon, SquareIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Separator } from "@/components/ui/separator";
import { t } from "@/i18n";
import { api } from "@/lib/api";
import type { ProxyModuleMode, ProxyModuleProcStatus, ProxyModuleView, ProxyNodeLatency } from "@/lib/types";

const MODES: { value: ProxyModuleMode; label: string; hint: string }[] = [
  { value: "off", label: t("Off"), hint: t("No proxy: target traffic goes out directly.") },
  {
    value: "manual",
    label: t("Manual address"),
    hint: t("Publish an http:// or socks5:// address you maintain yourself."),
  },
  {
    value: "mihomo",
    label: "mihomo",
    hint: t("Exit through the subscription; pick 2+ nodes to relay in order."),
  },
  { value: "tor", label: "Arti", hint: t("Exit through the Tor network via arti, compiled into the panel.") },
  {
    value: "mihomo_tor",
    label: "mihomo → Arti",
    hint: t("Enter arti; its Tor circuits ride the node chain, so traffic leaves from a Tor exit."),
  },
  {
    value: "tor_mihomo",
    label: "Arti → mihomo",
    hint: t("Enter mihomo with arti as the first hop, then exit through the selected nodes."),
  },
];

function stateOf(p?: ProxyModuleProcStatus) {
  if (p?.last_error === "bootstrapping") return { label: t("Bootstrapping…"), tone: "secondary" as const };
  if (p?.running) return { label: t("Running"), tone: "default" as const };
  return { label: t("Stopped"), tone: "secondary" as const };
}

function ProcessCard({
  title,
  proc,
  busy,
  onStart,
  onStop,
}: {
  title: string;
  proc?: ProxyModuleProcStatus;
  busy: boolean;
  onStart: () => void;
  onStop: () => void;
}) {
  const state = stateOf(proc);
  return (
    <Card>
      <CardHeader className="pb-2">
        <CardTitle className="flex items-center justify-between text-base">
          <span>{title}</span>
          <Badge variant={state.tone}>{state.label}</Badge>
        </CardTitle>
        <CardDescription>{proc ? t("Port {port}", { port: proc.port }) : null}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-2">
        <div className="flex gap-2">
          <Button size="sm" variant="outline" onClick={onStart} disabled={busy || proc?.running}>
            <PlayIcon className="size-4" /> {t("Start")}
          </Button>
          <Button size="sm" variant="outline" onClick={onStop} disabled={busy || !proc?.running}>
            <SquareIcon className="size-4" /> {t("Stop")}
          </Button>
        </div>
        {proc?.last_error ? <p className="text-destructive text-xs">{proc.last_error}</p> : null}
        {proc?.log_tail?.length ? (
          <pre className="max-h-40 overflow-auto rounded bg-muted p-2 text-[11px] leading-tight">
            {proc.log_tail.join("\n")}
          </pre>
        ) : (
          <p className="text-muted-foreground text-xs">{t("No log yet.")}</p>
        )}
      </CardContent>
    </Card>
  );
}

export default function ProxyModulePage() {
  const [view, setView] = React.useState<ProxyModuleView | null>(null);
  const [mode, setMode] = React.useState<ProxyModuleMode>("off");
  const [manualProxy, setManualProxy] = React.useState("");
  const [failover, setFailover] = React.useState(false);
  const [subscriptionURL, setSubscriptionURL] = React.useState("");
  const [chain, setChain] = React.useState<string[]>([]);
  const [selector, setSelector] = React.useState("");
  const [mihomoPort, setMihomoPort] = React.useState("7890");
  const [torPort, setTorPort] = React.useState("9050");
  const [busy, setBusy] = React.useState<string | null>(null);
  const [latency, setLatency] = React.useState<Record<string, ProxyNodeLatency>>({});
  const [testing, setTesting] = React.useState(false);

  const apply = React.useCallback((v: ProxyModuleView) => {
    setView(v);
    setMode(v.mode);
    setChain(Array.isArray(v.chain) ? v.chain : []);
    setSelector(v.selector);
    setManualProxy(v.manual_proxy ?? "");
    setFailover(v.failover);
    setMihomoPort(String(v.mihomo_port));
    setTorPort(String(v.tor_port));
  }, []);

  const load = React.useCallback(() => {
    api
      .proxyModule()
      .then(apply)
      .catch((e: Error) => toast.error(t("Failed to load: {error}", { error: e.message })));
  }, [apply]);

  React.useEffect(load, [load]);

  const save = async (patch?: Parameters<typeof api.saveProxyModule>[0]) => {
    setBusy("save");
    try {
      const v = await api.saveProxyModule(
        patch ?? {
          mode,
          chain,
          selector,
          manual_proxy: manualProxy.trim(),
          failover,
          mihomo_port: Number(mihomoPort) || undefined,
          tor_port: Number(torPort) || undefined,
        },
      );
      apply(v);
      toast.success(t("Saved"));
    } catch (e) {
      toast.error(t("Save failed: {error}", { error: (e as Error).message }));
    } finally {
      setBusy(null);
    }
  };

  const fetchSubscription = async () => {
    setBusy("fetch");
    try {
      const r = await api.fetchProxySubscription(subscriptionURL.trim());
      toast.success(t("Imported {count} nodes", { count: r.proxies?.length ?? 0 }));
      setLatency({});
      load();
    } catch (e) {
      toast.error(t("Import failed: {error}", { error: (e as Error).message }));
    } finally {
      setBusy(null);
    }
  };

  const testAll = async () => {
    setTesting(true);
    try {
      const r = await api.testProxyNodes();
      if (!r.ok) {
        toast.error(t("Latency test failed: {error}", { error: r.error ?? t("unknown error") }));
        return;
      }
      const next: Record<string, ProxyNodeLatency> = {};
      for (const item of r.results ?? []) next[item.name] = item;
      setLatency(next);
      const ok = (r.results ?? []).filter((x) => x.ok).length;
      toast.success(t("{ok} reachable, {bad} timed out", { ok, bad: (r.results ?? []).length - ok }));
    } catch (e) {
      toast.error(t("Latency test failed: {error}", { error: (e as Error).message }));
    } finally {
      setTesting(false);
    }
  };

  const runApply = async () => {
    await save();
  };

  const engine = async (name: "mihomo" | "tor", action: "start" | "stop") => {
    setBusy(name + action);
    try {
      if (action === "start") {
        const r = await api.startProxyEngine(name);
        if (!r.ok) toast.error(t("Failed: {error}", { error: r.error ?? t("unknown error") }));
        else toast.success(t("Started"));
      } else {
        await api.stopProxyEngine(name);
        toast.success(t("Stopped"));
      }
      load();
    } catch (e) {
      toast.error(t("Failed: {error}", { error: (e as Error).message }));
    } finally {
      setBusy(null);
    }
  };

  const testProxy = async () => {
    setBusy("test");
    try {
      const r = await api.testGlobalProxy("__masked__");
      if (!r.ok) toast.error(t("Proxy test failed: {error}", { error: r.error ?? t("unknown error") }));
      else toast.success(t("Proxy test succeeded · {latency} ms", { latency: r.latency_ms ?? 0 }));
    } finally {
      setBusy(null);
    }
  };

  const nodes = view?.proxies ?? [];
  const usesMihomo = mode === "mihomo" || mode === "mihomo_tor" || mode === "tor_mihomo";
  const disabled = busy !== null;

  return (
    <div className="mx-auto flex w-full max-w-5xl flex-col gap-4 p-4">
      <div>
        <h1 className="flex items-center gap-2 font-semibold text-xl">
          <NetworkIcon className="size-5" /> {t("Proxy")}
        </h1>
        <p className="text-muted-foreground text-sm">
          {t(
            "Both engines are compiled into the panel: mihomo as a Go module, Tor as the arti client through cgo. The topology you pick becomes the global egress proxy, so panel dials and sandboxed commands leave through the same chain.",
          )}
        </p>
      </div>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">{t("Topology")}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          <div className="flex flex-wrap items-center gap-3">
            <Select value={mode} onValueChange={(v) => setMode(v as ProxyModuleMode)}>
              <SelectTrigger className="w-56">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {MODES.map((m) => (
                  <SelectItem key={m.value} value={m.value}>
                    {m.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            <p className="text-muted-foreground text-xs">{MODES.find((m) => m.value === mode)?.hint}</p>
          </div>

          {mode === "manual" ? (
            <div className="space-y-1">
              <Label className="text-muted-foreground text-xs">{t("Proxy address")}</Label>
              <Input
                autoComplete="off"
                placeholder="socks5://user:pass@host:1080 or http://host:port"
                value={manualProxy}
                onChange={(e) => setManualProxy(e.target.value)}
                disabled={disabled}
              />
              <p className="text-muted-foreground text-xs">
                {t("Used as-is; the panel does not manage it. Empty = direct connection.")}
              </p>
            </div>
          ) : null}

          <div className="flex flex-wrap items-end gap-3">
            <div className="space-y-1">
              <Label className="text-muted-foreground text-xs">{t("mihomo port")}</Label>
              <Input
                className="w-28"
                value={mihomoPort}
                onChange={(e) => setMihomoPort(e.target.value)}
                disabled={disabled}
              />
            </div>
            <div className="space-y-1">
              <Label className="text-muted-foreground text-xs">{t("Arti port")}</Label>
              <Input
                className="w-28"
                value={torPort}
                onChange={(e) => setTorPort(e.target.value)}
                disabled={disabled}
              />
            </div>
            <div className="flex gap-2">
              <Button onClick={() => save()} disabled={disabled}>
                {busy === "save" ? t("Saving…") : t("Save")}
              </Button>
              <Button variant="outline" onClick={runApply} disabled={disabled}>
                <PlayIcon className="size-4" /> {t("Apply")}
              </Button>
              <Button variant="outline" onClick={testProxy} disabled={disabled}>
                <ActivityIcon className="size-4" /> {t("Test connection")}
              </Button>
            </div>
          </div>

          {view?.entry ? (
            <p className="text-muted-foreground text-xs">
              {t("Published global proxy")}: <code>{view.entry}</code>
            </p>
          ) : null}
        </CardContent>
      </Card>

      <Card>
        <CardHeader className="pb-2">
          <CardTitle className="text-base">{t("Subscription")}</CardTitle>
          <CardDescription>
            {t(
              "A Clash subscription URL. Importing caches the nodes; the topology is applied separately. Latency is measured through the running mihomo, so start it first.",
            )}
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-3">
          <div className="flex gap-2">
            <Input
              placeholder={view?.subscribed ? t("Saved (enter a new URL to replace it)") : "https://example.com/sub"}
              value={subscriptionURL}
              onChange={(e) => setSubscriptionURL(e.target.value)}
              disabled={disabled}
            />
            <Button variant="outline" onClick={fetchSubscription} disabled={disabled}>
              <RefreshCwIcon className="size-4" /> {busy === "fetch" ? t("Importing…") : t("Import")}
            </Button>
            <Button variant="outline" onClick={testAll} disabled={disabled || testing || nodes.length === 0}>
              <ActivityIcon className="size-4" /> {testing ? t("Testing…") : t("Test all nodes")}
            </Button>
          </div>
          {view?.subscription_fetched_at ? (
            <p className="text-muted-foreground text-xs">
              {t("Last import: {at}", { at: view.subscription_fetched_at })} ·{" "}
              {t("{count} nodes", { count: nodes.length })}
            </p>
          ) : null}

          {nodes.length > 0 ? (
            <>
              <Separator />
              <p className="text-muted-foreground text-xs">
                {t(
                  "Pick the exit node, or 2–{max} nodes to relay through in order (multi-hop). The order you click is the hop order.",
                  { max: view?.max_hops ?? 4 },
                )}
              </p>
              <div className="flex max-h-72 flex-wrap gap-2 overflow-auto">
                {nodes.map((n) => {
                  const index = chain.indexOf(n.name);
                  const active = index >= 0;
                  const probe = latency[n.name];
                  let tone = "";
                  if (probe) {
                    tone = probe.ok
                      ? "border-emerald-500 text-emerald-600 dark:text-emerald-400"
                      : "border-destructive text-destructive";
                  }
                  return (
                    <Button
                      key={n.name}
                      size="sm"
                      variant={active ? "default" : "outline"}
                      className={tone}
                      disabled={disabled}
                      onClick={() => {
                        if (active) {
                          setChain(chain.filter((c) => c !== n.name));
                        } else if (chain.length < (view?.max_hops ?? 4)) {
                          setChain([...chain, n.name]);
                        }
                      }}
                      title={`${n.type} ${n.server ?? ""}:${n.port ?? ""}`}
                    >
                      {active ? `${index + 1}. ` : ""}
                      {n.name}
                      {probe ? (
                        <span className="ml-1 font-mono text-[10px]">
                          {probe.ok ? `${probe.delay_ms}ms` : t("timeout")}
                        </span>
                      ) : null}
                    </Button>
                  );
                })}
              </div>
              {!usesMihomo && chain.length > 0 ? (
                <p className="text-muted-foreground text-xs">
                  {t("This mode does not use mihomo nodes; the chain is kept for when you switch back.")}
                </p>
              ) : null}
              {chain.length > 1 ? (
                <p className="text-muted-foreground text-xs">
                  {t("Relay")}: {chain.join(" → ")}
                </p>
              ) : null}
              <label className="flex items-center gap-2 text-xs">
                <input
                  type="checkbox"
                  checked={failover}
                  disabled={disabled}
                  onChange={(e) => setFailover(e.target.checked)}
                />
                <span className="text-muted-foreground">
                  {t(
                    "Keep using the chosen node; switch only when it stops answering. The fallback lands on the lowest-latency spare.",
                  )}
                </span>
              </label>
              <div className="flex items-center gap-2">
                <Button size="sm" variant="outline" onClick={() => setChain([])} disabled={disabled}>
                  {t("Clear chain")}
                </Button>
                <Button size="sm" onClick={() => save()} disabled={disabled}>
                  {t("Save chain")}
                </Button>
              </div>
            </>
          ) : null}
        </CardContent>
      </Card>

      <div className="grid gap-4 md:grid-cols-2">
        <ProcessCard
          title="mihomo"
          proc={view?.status.mihomo}
          busy={disabled}
          onStart={() => engine("mihomo", "start")}
          onStop={() => engine("mihomo", "stop")}
        />
        <ProcessCard
          title="Arti"
          proc={view?.status.tor}
          busy={disabled}
          onStart={() => engine("tor", "start")}
          onStop={() => engine("tor", "stop")}
        />
      </div>
      <p className="text-muted-foreground text-xs">
        {t(
          "Start and Stop here run one engine on its own port without changing the topology or the published address — handy when you want a local SOCKS endpoint for something other than task egress.",
        )}
      </p>
    </div>
  );
}

# Default-pass posture

Status: implemented. This is a fork change on top of upstream `BaaRai/ARTEX`; upstream still
ships deny-by-default with human approvals.

The model runs freely inside the sandbox. What remains is the floor that protects the ARTEX
machine itself — not the target, and not "did a human click".

## What is off

| Layer | Before | Now |
| --- | --- | --- |
| Command rules (`intercept_rules`) | 24 built-ins, 19 of them `deny` | 8 enabled, the rest disabled |
| `Pipe into a shell` ask | ask, 1800s → deny | disabled |
| Target gate | on for any scoped task | off for every task and conversation |
| Asset blocklist (`.gov`/`.edu`) | 4 enabled | disabled |
| LLM fallback judge | off | off (unchanged) |
| Sandbox egress | deny-by-default allowlist | allow-all (`*`), hard denies only |

A task or conversation still opts back in with `target_gate: true`. Individual rules are
re-enabled from `/system/intercept`; nothing was deleted from the schema, so a rule's history
and the pending/decision records stay readable.

## What is on, and why

**Eight command rules** stay `deny`. Each of them damages the worker container or the host,
not the target: `rm -rf`, delete critical system directories, `mkfs`, `dd` to a disk, fork
bomb, shutdown/reboot, `kill -9 -1`, and the combined "destructive system commands" rule.
They are the difference between "the model broke the target" and "the model broke ARTEX".

**Three approvals** stay enabled: `create_custom_tool`, `create_mcp`, `create_skill`. What
they store is code the panel loads and runs later, which is the one place a honeypot could
turn the agent on its own host through a tool call rather than through the network. They now
time out to **allow** after 30s, so an unattended run is delayed rather than blocked; a
watching operator can still refuse.

**Egress hard denies** live in code (`sandbox/never.go`) and are not configurable per task:
loopback, link-local, `0.0.0.0/8`, `169.254.169.254`, `100.100.100.200` (Alibaba),
`168.63.129.16` (Azure), their IPv6 forms, and NAT64-wrapped equivalents. Everything else —
public, RFC1918, arbitrary literal IPs — is reachable.

## How allow-all works

One scope entry, `"*"`, replaces the operator allowlist. It travels the normal path
(`taskSandboxRunInfo` → `ExecRequest` → the proxy's `ARTEX_SCOPE_DOMAINS` → `NewEgressPolicy`),
so no backend needs a second switch:

- `sandbox/validate.go` — `canonScopeDomain` accepts `"*"` so `filterScope` does not drop it.
- `sandbox/policy.go` — `NewEgressPolicy` folds it into `AllowAll`; `domainAllowed`,
  `HostInScope`, `ResolveAndCheck` and `CheckURL` treat every address as in scope except
  `IsNeverAllowedIP`.
- `server/sandbox.go` — `sandboxEgressAllowAll()` (default on) appends the marker;
  `ARTEX_EGRESS_ALLOW_ALL=0` restores deny-by-default.

Because `ScopeDomains` is never empty under allow-all, the "sandbox egress empty" warning no
longer fires. The egress-guard overlay (`EGRESS_MODE=enforce`) cannot express `*`; the export
skips it with a reason and that mode stays a separate opt-in.

## Reverting

- One task: `target_gate: true`, or re-enable rules on `/system/intercept`.
- Whole install: `UPDATE intercept_rules SET enabled = true;`,
  `UPDATE asset_intercept_rules SET enabled = true WHERE builtin;`,
  `ARTEX_EGRESS_ALLOW_ALL=0`.
- Migration `0030_default_pass.sql` is the one-way switch for existing databases; the seeds in
  `db/db.go` and `db/intercept_persistence_seed.go` carry the same defaults for fresh ones.
-- Default-pass posture.
--
-- The platform now ships "the model runs freely inside the sandbox": every
-- built-in intercept rule, the asset blocklist and the per-task target gate are
-- off by default. What stays is the floor that protects the ARTEX machine
-- itself (a wiped disk, a killed init) and the runner hard denies on the
-- network side (loopback, link-local, cloud metadata), which live in code.
--
-- Reversible: re-enable a rule from /system/intercept, or set
-- tasks.target_gate / conversations.target_gate back to true.

-- 1. Command rules: disable everything, then re-enable the host-guard set.
UPDATE intercept_rules SET enabled = false WHERE enabled = true;

UPDATE intercept_rules SET enabled = true
 WHERE name IN (
   '[built-in] Recursive force delete rm -rf',
   '[built-in] Delete critical system directories',
   '[built-in] Disk formatting mkfs',
   '[built-in] Overwrite disk device dd',
   '[built-in] Fork bomb',
   '[built-in] Shutdown / reboot',
   '[built-in] Kill all processes',
   '[built-in] Destructive system commands'
 );

-- 2. Persistence asks stay enabled (agent-written tools/MCP/skills run on the
--    panel), but they now time out to ALLOW instead of deny: an unattended run
--    is delayed, not blocked. A watching operator can still refuse.
UPDATE intercept_rules
   SET timeout_enabled = true, timeout_seconds = 30, timeout_action = 'allow'
 WHERE name IN (
   '[built-in] Persistent change: custom tool',
   '[built-in] Persistent change: MCP server',
   '[built-in] Persistent change: skill'
 );

-- 3. Asset blocklist (the .gov/.edu built-ins) off by default.
UPDATE asset_intercept_rules SET enabled = false WHERE builtin = true;

-- 4. Target gate off everywhere: declared targets need no human approval.
--    Terminal tasks keep their value as a historical record.
UPDATE tasks SET target_gate = false WHERE target_gate = true AND status NOT IN ('done', 'failed', 'timeout');
UPDATE conversations SET target_gate = false WHERE target_gate = true;

-- 5. The model fallback judge is off (no rule hit → allow, without an LLM call).
UPDATE settings SET value = 'false' WHERE key = 'llm_judge_enabled';
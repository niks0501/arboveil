# Troubleshooting

Start in the affected checkout. Keep sensitive logs local.

<pre data-copy>arboveil status --json
arboveil doctor --json</pre>

Expect the right worktree and a running preview. If not, check the first failed step, not just the exit code.

## Port in use

Read `proxy_port` and the service command. Replace fixed backend ports with the injected PORT. For a proxy conflict, choose an unused ARBOVEIL_PROXY_PORT and coordinate a daemon restart with other previews. Do not kill an unknown listener.

## Host does not resolve

Use the returned `origin`, including the suffix. Check wildcard localhost resolution and proxy exclusions. Compare the loopback request in [step 6](../#step-6); changing the Host header to a bare IP loses routing.

## HTTP 500

<pre data-copy>arboveil trace --errors --limit 5 --json
arboveil logs --json</pre>

Match path, service and timestamp. Check [stderr_lines](../reference/json/trace/#traces-stderr-lines) against backend logs. Fix the handler and repeat through the proxy; older traces may already be gone.

## HTTP 503

Check preview_state and service readiness. A failed wake can leave no ready backend. Check the service command and port, fix configuration, then run `arboveil up --restart --json`. Even HTTP 404 can pass readiness; verify a real endpoint.

## Setup drift

Check doctor and `arboveil inspect --json` for changed files, tools or approvals. Reconcile edited guides manually. Repeat trusted startup setup only after reviewing the new configuration.

## Bypassed or blocked

<pre data-copy>arboveil bypass status --json</pre>

Check project, global and ARBOVEIL_DISABLE settings. Resolve the reason before re-enabling setup. Never infer isolation from exit zero. For LIVE_KEY_BLOCKED, remove live credentials from the test environment, substitute disposable values and rerun doctor. Follow the [agent safety gate](../agents/#preflight).

## Capacity or missing captures

Inspect `arboveil ls --json` and refresh stale Git facts before reclaiming any of v0.2's 15 Redis slots; releases newer than v0.2.2 share them per Redis server. When none can be given, `redis_mode` `auto` falls back to a key prefix and `db` refuses instead. A prefix isolates only apps that read it. Verify MAIL_PORT or ARBOVEIL_WEBHOOK_URL, then reproduce a single request. [History windows](../limits/#trace-window-v0-2-0) are not archives.

## Cleanup refused

Stop services. Confirm the checkout path, lease owner, Git status and unpushed commits. Save edits first. If ownership or Git checks fail, keep the checkout intact. [Compare shutdown and removal](../#cleanup).

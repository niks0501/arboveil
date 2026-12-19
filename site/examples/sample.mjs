export const release = {
  tag: 'v0.2.0',
  commit: '9c894b46eb8d187d9d26d568944e844ed80d5bf1',
  fixture: 'testdata/fixtures/node-sqlite',
};

export const sample = {
  prerequisites: 'Use a fresh Bash session (Git Bash on Windows), Git with a commit identity, Node.js 24, curl and the verified Arboveil 0.2.0 binary on PATH. Start in a trusted Arboveil source checkout with the release tag and port 1355 free. No npm install, account, mail provider or agent hooks are needed.',
  safety: 'Run one block at a time in the same shell. Stop on any error or bypassed result. Review the fixture and commands first. Use a disposable environment without credentials: local routing does not sandbox project code.',
  steps: [
    {
      title: 'Check the release and copy only the fixture',
      command: `arboveil --version
git rev-parse 'refs/tags/${release.tag}^{commit}'
lab=$(mktemp -d) && mkdir "$lab/shop"
git show ${release.commit}:${release.fixture}/server.js > "$lab/shop/server.js"
git show ${release.commit}:${release.fixture}/package.json > "$lab/shop/package.json"`,
      expected: `Check for 0.2.0 and ${release.commit}. Review server.js and package.json in the new shop directory.`,
    },
    {
      title: 'Create an isolated project and SQLite seed',
      command: `cd "$lab/shop"
export ARBOVEIL_HOME="$(node -p 'require("node:path").resolve("../state")')"
git init -b main
printf '%s\\n' .env .arboveil/ golden.sqlite node_modules/ > .gitignore
printf '%s\\n' DB_CONNECTION=sqlite DB_DATABASE=golden.sqlite > .env
node -e 'const db = new (require("node:sqlite").DatabaseSync)("golden.sqlite"); db.exec("CREATE TABLE notes (body TEXT)"); db.close()'
git add server.js package.json .gitignore
git commit -m "Add fixture"
arboveil inspect --json
arboveil init --defaults --json`,
      expected: 'Inspect reports the project facts. Init writes arboveil.toml. Do not start the generated defaults: the next block replaces them for this fixture only.',
    },
    {
      title: 'Review the service, database copy and local sinks',
      command: `cat > arboveil.toml <<'TOML'
version = 2
project = "shop"

[proxy]
port = 1355

[env]
files = [".env"]
default_policy = "copy-safe"

[services.api]
cmd = "node server.js"
ready = "http://127.0.0.1:\${PORT}/health"
route = "/"

[deps]
strategy = "none"

[database]
mode = "sqlite-backup"
env_key = "DB_DATABASE"
golden_path = "golden.sqlite"

[guard]
mail_sink = true
webhook_sink = true
block_live_keys = true
TOML
git add arboveil.toml .gitignore
git commit -m "Configure preview"
arboveil doctor --json`,
      expected: 'Check ok and resolve any failed checks before continuing. The two linked worktrees will each get a copy of the seed; the main checkout keeps its original.',
    },
    {
      title: 'Create both linked worktrees',
      command: `arboveil wt new auth --json
arboveil wt new billing --json`,
      expected: 'Both results should report created and hydrated. Check worktree_path points to shop-auth and shop-billing beside shop. Confirm distinct database.db_path values before writing anything.',
    },
    {
      title: 'Start both previews and read their actual addresses',
      command: `cd "$lab/shop-auth"
arboveil up --json > ../auth.json && cat ../auth.json
cd "$lab/shop-billing"
arboveil up --json > ../billing.json && cat ../billing.json`,
      expected: 'Check ok, then bypassed before using origin. Expect two running api services and two different hostnames on the same proxy. Suffixes depend on checkout paths. Never use a captured address as your own.',
    },
    {
      title: 'Prepare loopback requests',
      command: `cd "$lab"
origin() { node -e 'const r = require("./" + process.argv[1] + ".json"); if (!r.ok || r.bypassed || !r.origin) process.exit(1); console.log(r.origin)' "$1"; }
auth=$(origin auth) && billing=$(origin billing)
request() { curl --noproxy '*' --connect-to '::127.0.0.1:' -sS -w '\\nHTTP %{http_code}\\n' "$1$2"; }
printf '%s\\n' "$auth" "$billing"`,
      expected: 'Check both origins match the up results. For an independent replay, run only the chosen request below and check the other branch with /health. Swap auth and billing for the other three replays. Start fresh for each.',
    },
    {
      title: 'Compare the two health responses',
      command: `request "$auth" /health
request "$billing" /health
(cd shop-auth && arboveil status --json)
(cd shop-billing && arboveil status --json)`,
      expected: 'Both return HTTP 200. Compare worktree, port and db in the responses with origin, services, database.path and preview_state in status. Curl connects to loopback while preserving the routing hostname.',
    },
    {
      title: 'Trace a failing request',
      command: `request "$auth" /boom
(cd shop-auth && arboveil trace --errors --json)
request "$billing" /health`,
      expected: 'Auth returns HTTP 500. Look for checkoutToken in traces[0].stderr_lines. Billing still returns 200. If the trace is missing, confirm you used the proxy and the matching checkout.',
    },
    {
      title: 'Check local mail delivery',
      command: `request "$auth" /send-mail
(cd shop-auth && arboveil inbox --json)
(cd shop-billing && arboveil inbox --json)`,
      expected: 'Auth returns 200. Its messages[0].subject starts with “Welcome from auth-”; billing has count 0. Confirm the injected MAIL_PORT if the local message is missing.',
    },
    {
      title: 'Stop both previews and the disposable daemon',
      command: `cd "$lab/shop"
(cd ../shop-auth && arboveil down --json)
(cd ../shop-billing && arboveil down --json)
arboveil daemon stop --json
arboveil daemon status --json`,
      expected: 'Each down reports stopped. The dedicated daemon reports running: false. Both checkouts remain on disk. Close this shell after reviewing cleanup to discard the temporary environment override.',
    },
  ],
  cleanup: 'Optional and destructive, after shutdown only: check git status in each linked checkout and verify every target belongs to this disposable project. From shop, use arboveil wt rm auth and arboveil wt rm billing only if no work needs saving. Do not force a refusal. Check the dedicated daemon again and stop it if needed. After leaving the project, discard only the temporary directory you created. In contrast, clean releases managed resources without removing a checkout; db reset replaces the isolated database, losing its edits. Neither is needed to stop a preview.',
};

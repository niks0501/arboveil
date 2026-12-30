import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { parse } from 'yaml';

const workflow = parse(readFileSync(new URL('../.github/workflows/ci.yml', import.meta.url), 'utf8'));
const runners = {
  test: 'windows-latest', 'test-linux': 'ubuntu-latest', 'full-windows': 'windows-latest',
  'full-linux': 'ubuntu-latest', 'full-macos': 'macos-latest', 'cross-build': 'ubuntu-latest',
};
const checkout = { uses: 'actions/checkout@v5', with: { 'fetch-depth': 0 } };
const node = { uses: 'actions/setup-node@v6', with: { 'node-version': 24 } };
const go = { uses: 'actions/setup-go@v6', with: { 'go-version-file': 'go.mod' } };
const tools = 'go version\ngit --version\nnode --version\n';
const cgo = { CGO_ENABLED: '0' };
const build = { run: 'go build ./cmd/arboveil', env: cgo };
const suite = 'go test -p=1 -count=1 -v ./...';
const setup = [checkout, node, go, { run: tools }];
const verify = [...setup, { run: 'npm ci --ignore-scripts' }, {
  run: 'node scripts/check.mjs',
  env: {
    ARBOVEIL_CHECK_BASE: "${{ github.event_name == 'pull_request' && 'HEAD^1' || github.event.before }}",
    ALLOW_TEST_EDITS: '1', GOFLAGS: '-v',
  },
}];

function service(image, port, env, probe) {
  return { image, ports: [port], env, options: `--health-cmd="${probe}" --health-interval=5s --health-timeout=5s --health-retries=20` };
}
const postgres = (version, port) => service(`postgres:${version}`, `${port}:5432`,
  { POSTGRES_HOST_AUTH_METHOD: 'trust' }, 'pg_isready -h 127.0.0.1 -U postgres');
const databases = {
  mariadb: service('mariadb:11', '3306:3306', { MARIADB_ALLOW_EMPTY_ROOT_PASSWORD: '1' }, 'healthcheck.sh --connect --innodb_initialized'),
  postgres: postgres(16, 5432), postgres18: postgres(18, 5433),
};
const linux = [checkout, node, { run: 'sudo apt-get update && sudo apt-get install -y mariadb-client postgresql-client' },
  go, { run: tools + 'mariadb --version\npsql --version\n' }, build, {
    env: { ...cgo, ARBOVEIL_TEST_MYSQL: '127.0.0.1:3306', ARBOVEIL_TEST_POSTGRES: '127.0.0.1:5432', ARBOVEIL_TEST_POSTGRES_18: '127.0.0.1:5433' },
    run: `set -o pipefail
${suite} | tee test.log
if grep -q -- '--- SKIP: Test[A-Za-z0-9]*\\(MySQL\\|Postgres\\)' test.log; then
  echo "database-backed tests were skipped"
  exit 1
fi
`,
  }];
const cross = [{ uses: checkout.uses }, go, { env: cgo, run: `set -euo pipefail
for target in windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 linux/amd64 linux/arm64; do
  goos="\${target%/*}"
  goarch="\${target#*/}"
  executable=arboveil
  if [[ "$goos" == windows ]]; then executable=arboveil.exe; fi
  echo "::group::\${goos}/\${goarch}"
  GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="-s -w" -o "$RUNNER_TEMP/$goos-$goarch-$executable" ./cmd/arboveil
  echo "::endgroup::"
done
` }];

// The parallel CI trial requires independent runners, not matrix-level results.
// Compare complete executable steps so a new condition or fallback cannot silently opt out.
function contract({ name: _name, on, jobs, ...options }) {
  assert.deepEqual(options, {});
  assert.deepEqual(on, { push: { branches: ['main'] }, pull_request: null });
  const ids = Object.keys(runners);
  assert.deepEqual(Object.keys(jobs).sort(), [...ids, 'ci-result'].sort());
  const full = { run: suite, env: cgo };
  const steps = {
    test: verify, 'test-linux': verify, 'full-linux': linux, 'cross-build': cross,
    'full-windows': [...setup, build, full],
    'full-macos': [...setup, { run: 'go vet ./...', env: cgo }, build, full],
  };
  for (const id of ids) {
    const { name: _label, steps: actual, ...job } = jobs[id];
    const expected = { 'runs-on': runners[id] };
    if (id === 'full-linux') expected.services = databases;
    assert.deepEqual(job, expected);
    assert.deepEqual(actual.map(({ name: _title, ...step }) => {
      if (step.run) step.run = step.run.replace(/^ *#.*\n/gm, '');
      return step;
    }), steps[id]);
  }
  const { steps: final, ...gate } = jobs['ci-result'];
  assert.deepEqual(gate, { if: 'always()', needs: ids, 'runs-on': 'ubuntu-latest' });
  const keys = ['WINDOWS_VERIFY', 'LINUX_VERIFY', 'WINDOWS_TEST', 'LINUX_TEST', 'MACOS_TEST', 'CROSS_BUILD'];
  const env = Object.fromEntries(keys.map((key, i) => [key, '${{ needs.' + ids[i] + '.result }}']));
  assert.equal(final.length, 1);
  const { name: _title, ...decision } = final[0];
  assert.deepEqual(decision, { env, run: `for result in ${keys.map(k => `"$${k}"`).join(' ')}; do
  if [[ "$result" != success ]]; then exit 1; fi
done
` });
}

test('parallel CI keeps verification, serial suites, database guards and all six builds mandatory', () => {
  contract(workflow);
  for (const mutate of [
    jobs => delete jobs['full-macos'],
    jobs => { jobs.test.if = 'false'; },
    jobs => { jobs['test-linux'].steps.at(-1)['continue-on-error'] = true; },
    jobs => { jobs['full-windows'].steps.at(-1).run += ' -short'; },
    jobs => delete jobs['full-linux'].services.postgres18,
    jobs => delete jobs['full-linux'].steps.at(-1).env.ARBOVEIL_TEST_MYSQL,
    jobs => { jobs['full-linux'].steps.at(-1).run = `${suite} | tee test.log\n`; },
    jobs => { jobs['full-linux'].steps.at(-1).run = `set -o pipefail\n${suite} | tee test.log\n`; },
    jobs => jobs['ci-result'].needs.pop(),
    jobs => { jobs['ci-result'].steps[0].run = 'exit 0'; },
  ]) {
    const broken = structuredClone(workflow);
    mutate(broken.jobs);
    assert.throws(() => contract(broken), assert.AssertionError, String(mutate));
  }
});

test('the Linux CI decision rejects each absent or unsuccessful result', { skip: process.platform === 'win32' }, () => {
  const { run, env } = workflow.jobs['ci-result'].steps[0];
  const success = Object.fromEntries(Object.keys(env).map(key => [key, 'success']));
  const status = values => spawnSync('bash', ['-e', '-c', run], { env: values }).status;
  assert.equal(status(success), 0);
  for (const key of Object.keys(success)) {
    for (const result of ['failure', 'cancelled', 'skipped', undefined]) {
      assert.equal(status({ ...success, [key]: result }), 1, `${key}: ${result}`);
    }
  }
});

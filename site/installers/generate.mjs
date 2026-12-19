import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';

const digest = (text) => createHash('sha256').update(text).digest('hex');
const locks = JSON.parse(readFileSync(new URL('../automation/review.json', import.meta.url))).releases;

function command(kind, url, hash, remove) {
  const arg = remove ? ' uninstall' : '';
  if (kind === 'powershell')
    return `& { $ErrorActionPreference='Stop'; $d=New-Item -ItemType Directory -Path (Join-Path $env:LOCALAPPDATA ([guid]::NewGuid())); try { $f=Join-Path $d.FullName 'install.ps1'; Invoke-WebRequest -UseBasicParsing '${url}' -OutFile $f; if ((Get-FileHash -LiteralPath $f -Algorithm SHA256).Hash -ne '${hash}') { throw 'Installer checksum mismatch' }; & $f${arg} } finally { Remove-Item -LiteralPath $d.FullName -Force -Recurse } }`;
  return `(set -eu; umask 077; d=$(mktemp -d); trap 'rm -rf "$d"' 0; trap 'exit 1' HUP INT TERM; f="$d/install.sh"; curl -qfsSL --proto '=https' '${url}' -o "$f"; if command -v sha256sum >/dev/null; then h=$(sha256sum <"$f"); else h=$(shasum -a 256 <"$f"); fi; [ "\${h%% *}" = '${hash}' ] || { echo 'Installer checksum mismatch' >&2; exit 1; }; sh "$f"${arg})`;
}

export function installers(output, version, archives) {
  // Candidate versions have no stable downgrade ordering or update command.
  if (version.includes('-')) return {};
  assert.match(version, /^v\d+\.\d+\.\d+$/);
  const number = version.slice(1);
  const targets = [];
  for (const os of ['darwin', 'linux', 'windows']) {
    for (const cpu of ['amd64', 'arm64']) {
      const name = `arboveil_${number}_${os}_${cpu}.${os === 'windows' ? 'zip' : 'tar.gz'}`;
      const hash = archives.get(name);
      assert.match(hash, /^[a-f0-9]{64}$/);
      targets.push({ os, cpu, name, hash });
    }
  }
  assert.equal(archives.size, targets.length);
  const sums = targets.map(({ hash, name }) => `${hash}  ${name}\n`).join('');
  assert.equal(digest(sums), locks[version]?.sums, `${version}: review archive checksums`);
  const result = {};
  for (const [kind, ext] of [['shell', 'sh'], ['powershell', 'ps1']]) {
    const windows = kind === 'powershell';
    const cases = targets.filter(({ os }) => (os === 'windows') === windows)
      .map(({ os, cpu, name, hash }) => windows
        ? `    '${cpu}' { $name = '${name}'; $expected = '${hash}' }`
        : `    ${os}/${cpu}) name=${name}; expected=${hash} ;;`).join('\n');
    const file = `install.${ext}`;
    const source = readFileSync(new URL(file, import.meta.url), 'utf8').replaceAll('\r\n', '\n')
      .replaceAll('@VERSION@', number).replace('@TARGETS@', cases);
    const dir = `install/${version}`;
    mkdirSync(`${output}/${dir}`, { recursive: true });
    writeFileSync(`${output}/${dir}/${file}`, source);
    const url = `https://niks0501.github.io/arboveil/${dir}/${file}`;
    const hash = digest(source);
    const install = command(kind, url, hash, false);
    result[kind] = { url, hash, install, update: install, uninstall: command(kind, url, hash, true) };
  }
  return result;
}

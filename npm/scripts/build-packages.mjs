// Builds the npm packages for one release from the release archives.
//
// Usage: node npm/scripts/build-packages.mjs --version 0.1.0 --archives dist --out npm-out
//
// Output: one package per platform (@niks0501/arboveil-<os>-<cpu>, in an unscoped folder) holding that platform's binary, and the
// @niks0501/arboveil launcher package whose optionalDependencies pin every platform package to the same version.

import { execFileSync } from "node:child_process";
import { chmodSync, copyFileSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(here, "..", "..");

const SCOPE = "@niks0501";
const LAUNCHER_NAME = `${SCOPE}/arboveil`;

const TARGETS = [
  { goos: "windows", goarch: "amd64", npmOs: "win32", npmCpu: "x64", archive: "zip" },
  { goos: "windows", goarch: "arm64", npmOs: "win32", npmCpu: "arm64", archive: "zip" },
  { goos: "darwin", goarch: "amd64", npmOs: "darwin", npmCpu: "x64", archive: "tar.gz" },
  { goos: "darwin", goarch: "arm64", npmOs: "darwin", npmCpu: "arm64", archive: "tar.gz" },
  { goos: "linux", goarch: "amd64", npmOs: "linux", npmCpu: "x64", archive: "tar.gz" },
  { goos: "linux", goarch: "arm64", npmOs: "linux", npmCpu: "arm64", archive: "tar.gz" },
];

function parseArgs(argv) {
  const args = {};
  for (let i = 0; i < argv.length; i += 2) {
    const name = argv[i];
    if (!name.startsWith("--") || argv[i + 1] === undefined) {
      throw new Error(`expected --name value pairs, got ${name}`);
    }
    args[name.slice(2)] = argv[i + 1];
  }
  for (const required of ["version", "archives", "out"]) {
    if (!args[required]) throw new Error(`missing --${required}`);
  }
  if (!/^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/.test(args.version)) {
    throw new Error(`--version must be a semver without a leading v, got ${args.version}`);
  }
  return args;
}

function platformPackageName(target) {
  return `${SCOPE}/arboveil-${target.npmOs}-${target.npmCpu}`;
}

// Paths are passed relative to the archive folder: Windows tar reads a drive letter as a host name.
function extract(archivePath, intoDir, target) {
  const cwd = dirname(archivePath);
  const archive = basename(archivePath);
  const dest = relative(cwd, intoDir).split(sep).join("/");
  if (target.archive === "zip") {
    execFileSync("unzip", ["-q", "-o", archive, "-d", dest], { cwd, stdio: "inherit" });
  } else {
    execFileSync("tar", ["-xzf", archive, "-C", dest], { cwd, stdio: "inherit" });
  }
}

function main() {
  const args = parseArgs(process.argv.slice(2));
  const archivesDir = resolve(args.archives);
  const outDir = resolve(args.out);
  const version = args.version;
  const executableFor = (target) => (target.npmOs === "win32" ? "arboveil.exe" : "arboveil");

  rmSync(outDir, { recursive: true, force: true });
  mkdirSync(outDir, { recursive: true });

  const optionalDependencies = {};
  for (const target of TARGETS) {
    const name = `arboveil_${version}_${target.goos}_${target.goarch}.${target.archive}`;
    const archivePath = join(archivesDir, name);
    if (!existsSync(archivePath)) throw new Error(`missing release archive ${archivePath}`);

    const staging = join(outDir, `.extract-${target.goos}-${target.goarch}`);
    mkdirSync(staging, { recursive: true });
    extract(archivePath, staging, target);

    const pkgName = platformPackageName(target);
    // Folders stay unscoped so the workflow and local runs address them as npm-out/arboveil-<os>-<cpu>.
    const pkgDir = join(outDir, `arboveil-${target.npmOs}-${target.npmCpu}`);
    const binDir = join(pkgDir, "bin");
    mkdirSync(binDir, { recursive: true });
    const exe = executableFor(target);
    const binary = join(staging, exe);
    if (!existsSync(binary)) throw new Error(`${name} does not contain ${exe}`);
    copyFileSync(binary, join(binDir, exe));
    chmodSync(join(binDir, exe), 0o755);
    rmSync(staging, { recursive: true, force: true });

    writeFileSync(
      join(pkgDir, "package.json"),
      `${JSON.stringify(
        {
          name: pkgName,
          version,
          description: `arboveil binary for ${target.npmOs}-${target.npmCpu}`,
          license: "MIT",
          homepage: "https://github.com/niks0501/arboveil",
          repository: { type: "git", url: "git+https://github.com/niks0501/arboveil.git" },
          os: [target.npmOs],
          cpu: [target.npmCpu],
          files: ["bin/"],
        },
        null,
        2,
      )}\n`,
    );
    copyFileSync(join(repoRoot, "LICENSE"), join(pkgDir, "LICENSE"));
    writeFileSync(
      join(pkgDir, "README.md"),
      `# ${pkgName}\n\nPrebuilt Arboveil ${version} binary for ${target.npmOs}-${target.npmCpu}.\n\nnpm installs this package automatically with [${LAUNCHER_NAME}](https://www.npmjs.com/package/${LAUNCHER_NAME}). Install that package instead:\n\n\`\`\`sh\nnpm install -g ${LAUNCHER_NAME}\n\`\`\`\n\nSource and releases: https://github.com/niks0501/arboveil\n`,
    );
    optionalDependencies[pkgName] = version;
  }

  const mainTemplate = JSON.parse(readFileSync(join(repoRoot, "npm", "arboveil", "package.json"), "utf8"));
  const mainDir = join(outDir, "arboveil");
  mkdirSync(join(mainDir, "bin"), { recursive: true });
  copyFileSync(join(repoRoot, "npm", "arboveil", "bin", "arboveil.js"), join(mainDir, "bin", "arboveil.js"));
  chmodSync(join(mainDir, "bin", "arboveil.js"), 0o755);
  copyFileSync(join(repoRoot, "LICENSE"), join(mainDir, "LICENSE"));
  copyFileSync(join(repoRoot, "npm", "arboveil", "README.md"), join(mainDir, "README.md"));
  writeFileSync(
    join(mainDir, "package.json"),
    `${JSON.stringify({ ...mainTemplate, version, optionalDependencies }, null, 2)}\n`,
  );

  process.stdout.write(`built ${TARGETS.length} platform packages and ${LAUNCHER_NAME}@${version} in ${outDir}\n`);
}

main();

# Release package templates

Scoop (`scoop/arboveil.json.template`) and Homebrew (`homebrew/arboveil.rb.template`) manifests are not auto-published: validate each generated manifest against the release assets before submitting it to the bucket or tap you maintain.

The npm packages are `@niks0501/arboveil`, the launcher that installs the `arboveil` command, and one binary package per platform, `@niks0501/arboveil-<os>-<cpu>` for win32, darwin and linux on x64 and arm64. Install with `npm install -g @niks0501/arboveil`. The folders `npm/scripts/build-packages.mjs` writes stay unscoped (`npm-out/arboveil`, `npm-out/arboveil-<os>-<cpu>`).

See [`.github/workflows/release.yml`](../../.github/workflows/release.yml) and [`npm/scripts/build-packages.mjs`](../../npm/scripts/build-packages.mjs) for release builds, checksums and npm packaging.

## Installation evidence

Fresh installs, upgrades from v0.2.0 to v0.2.2 and repeat updates passed with Scoop on Windows x64 and Homebrew on Ubuntu x64 and macOS ARM64. Pending: that run used the reviewed branch before merge; the main-branch run will replace it. Other manager CPUs, permanent PATH, GUI launches and Gatekeeper remain unverified. See the [native checks](../../.github/native-packages/README.md) and [run](https://github.com/niks0501/arboveil/actions/runs/50976200733). Earlier checks at v0.2.0 are in [run 50520236567](https://github.com/niks0501/arboveil/actions/runs/50520236567). Refresh feed metadata before testing. Use the [same method for upgrades](https://niks0501.github.io/arboveil/docs/install/); never replace manager files directly. [Direct checks](https://github.com/niks0501/arboveil/actions/runs/50521024019) used real release archives and staged installer responses on all six targets, not the live site.

## Optional agent guide

The Go executable embeds `internal/onboarding/SKILL.md`. Archives, Scoop, Homebrew and the npm launcher use this executable; Go installs compile the same source. Preview `arboveil skill install --global --dry-run`, then explicitly enable it with `arboveil skill install --global`. See [agent skill setup](../../README.md#optional-agent-skill) for target selection and removal.

Compare `bundled_sha256` from `arboveil skill status --global --json` across builds of the same source in disposable homes before distribution.

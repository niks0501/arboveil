# Release package templates

The release workflow publishes version-tagged archives and `SHA256SUMS`. The manifest templates are intentionally not auto-published: replace every `VERSION` and `SHA256_*` placeholder using that release's assets, validate the generated manifest, then submit it to the Scoop bucket or Homebrew tap you maintain. Never publish a template with placeholder hashes.

- `scoop/arboveil.json.template`: Windows amd64 and arm64; replace `VERSION` and both architecture hash placeholders.
- `homebrew/arboveil.rb.template`: macOS and Linux amd64 and arm64; replace `VERSION` and all four hash placeholders.

Each archive's adjacent `.sha256` file contains its SHA-256 digest. `SHA256SUMS` in the GitHub release lists all six archives. To create a release, push a `v*` tag. A maintainer can also dispatch the workflow with an existing tag; the workflow verifies that tag before publishing. The build uses Go's module version, `CGO_ENABLED=0`, `-trimpath`, and stripped symbols.

The npm packages are built by `npm/scripts/build-packages.mjs` from the same release archives. The release workflow publishes them after the GitHub release when the `NPM_TOKEN` secret is set, and skips that job otherwise: `arboveil` is the launcher, and `arboveil-<os>-<cpu>` packages carry each binary.

## Installation evidence

Fresh installs, upgrades from v0.1.0 to v0.2.0 and repeat updates passed with Scoop on Windows x64 and Homebrew on Ubuntu x64 and macOS ARM64. Other manager CPUs, permanent PATH, GUI launches and Gatekeeper remain unverified. See the [native checks](../../.github/native-packages/README.md) and [run](https://github.com/niks0501/arboveil/actions/runs/50520236567). Refresh feed metadata before testing. Use the [same method for upgrades](https://niks0501.github.io/arboveil/docs/install/); never replace manager files directly. [Direct checks](https://github.com/niks0501/arboveil/actions/runs/50521024019) used real release archives and staged installer responses on all six targets, not the live site.

## Optional agent guide

The Go executable embeds `internal/onboarding/SKILL.md`. Archives, Scoop, Homebrew and the npm launcher use this executable; Go installs compile the same source. Do not add package scripts to install it. Preview `arboveil skill install --global --dry-run`, then explicitly enable it with `arboveil skill install --global`. See [agent skill setup](../../README.md#optional-agent-skill) for target selection and removal.

When revising the guide, bump the managed version and retain the preceding version and its exact LF SHA-256 in the known-copy list. Compare `bundled_sha256` from `arboveil skill status --global --json` across builds of the same source in disposable homes before distribution.

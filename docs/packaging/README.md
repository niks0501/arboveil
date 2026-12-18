# Release package templates

The release workflow publishes version-tagged archives and `SHA256SUMS`. The manifest templates are intentionally not auto-published: replace every `VERSION` and `SHA256_*` placeholder using that release's assets, validate the generated manifest, then submit it to the Scoop bucket or Homebrew tap you maintain. Never publish a template with placeholder hashes.

- `scoop/arboveil.json.template`: Windows amd64 and arm64; replace `VERSION` and both architecture hash placeholders.
- `homebrew/arboveil.rb.template`: macOS and Linux amd64 and arm64; replace `VERSION` and all four hash placeholders.

Each archive's adjacent `.sha256` file contains its SHA-256 digest. `SHA256SUMS` in the GitHub release lists all six archives. To create a release, push a `v*` tag. A maintainer can also dispatch the workflow with an existing tag; the workflow verifies that tag before publishing. The build uses Go's module version, `CGO_ENABLED=0`, `-trimpath`, and stripped symbols.

The npm packages are built by `npm/scripts/build-packages.mjs` from the same release archives. The release workflow publishes them after the GitHub release when the `NPM_TOKEN` secret is set, and skips that job otherwise: `arboveil` is the launcher, and `arboveil-<os>-<cpu>` packages carry each binary.

# Project Design Skills

These skills are installed in the repository only, for frontend design and documentation work on `site/`. They are separate from the embedded CLI onboarding skill in [`internal/onboarding/SKILL.md`](../../internal/onboarding/SKILL.md) and are not installed globally, wired into hooks, or packaged into the Arboveil binary or npm launcher.

| Skill | Version | Source | Pin / integrity | License |
| --- | --- | --- | --- | --- |
| `impeccable` | `4.13.16` | `https://github.com/pbakaus/impeccable.git` (`.agents/skills/impeccable`) | Commit `ba1ff6f68a9f5ac8b0ef3275214765a0ec41a83f`; engine `0.1.51` checksums in `impeccable/scripts/engine-checksums.txt` | Apache-2.0 (`impeccable/LICENSE`) and third-party notices (`impeccable/NOTICE.md`) |
| `design-taste-frontend` | `2.6.0` | `https://github.com/Leonxlnx/taste-skill/releases/download/v2.6.0/design-taste-frontend-2.6.0.zip` | SHA-256 `9b7262eb51a2d6c08e924ccf037743f3dc72870dd9405ddf4d73c56a29e67c02` | MIT (`design-taste-frontend/LICENSE`) and SIL OFL 1.1 files beside bundled fonts |

## Notes on behavior

- **Impeccable launcher and on-demand engine:** No engine binary is committed. When invoked, `impeccable/scripts/impeccable` (mode `100755`) or `impeccable/scripts/impeccable.cmd` checks `$IMPECCABLE_BIN`, a sibling binary, `~/.impeccable/bin/impeccable`, the version-pinned cache, and `PATH` before downloading the pinned `0.1.51` engine on demand. Downloaded and cached binaries are verified against `impeccable/scripts/engine-checksums.txt`. The launcher does not install hooks automatically.
- **Taste compact package:** This is the compact `design-taste-frontend-2.6.0.zip` release asset, not the full repository kit. It contains no hooks, plugins, or global configuration changes.
- **Discovery:** Both top-level `SKILL.md` files (`impeccable/SKILL.md` with `name: impeccable` and `design-taste-frontend/SKILL.md` with `name: design-taste-frontend`) live under `.agents/skills/` for project-scoped agent discovery.

## Updating

1. Fetch the new pinned upstream revision or release asset into a temporary directory outside this repository.
   - For **Impeccable**: clone `https://github.com/pbakaus/impeccable.git` at the target commit, inspect `.agents/skills/impeccable`, verify `scripts/VERSION` matches `scripts/engine-checksums.txt`, and copy `LICENSE` and `NOTICE.md` alongside the skill.
   - For **Taste**: download the target compact `design-taste-frontend-<version>.zip` release asset, verify its published SHA-256 checksum, and inspect `SKILL.md`, `references/`, `scripts/`, `subskills/`, and font `OFL.txt` licenses.
2. Confirm there are no symlinks, scratch paths, hooks, plugin manifests, or unexpected global writes.
3. Replace only the target skill directory under `.agents/skills/`.
4. Preserve the executable bit (`100755`) on `.agents/skills/impeccable/scripts/impeccable` in Git (`git update-index --chmod=+x .agents/skills/impeccable/scripts/impeccable`).
5. Update this table, add a pending note in `site/pending/`, and re-run the repository gates and notes check.

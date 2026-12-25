package deps

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
	"github.com/niks0501/arboveil/internal/fileinput"
	"github.com/niks0501/arboveil/internal/gitwt"
	"github.com/niks0501/arboveil/internal/shell"
)

// DefaultMutableCaches are framework cache directories that must stay isolated per worktree.
var DefaultMutableCaches = []string{
	".next/cache",
	"bootstrap/cache",
	"storage/framework/cache",
	"storage/framework/sessions",
	"storage/framework/views",
	"storage/logs",
	".nuxt",
	".svelte-kit",
	".astro",
	".turbo",
}

// Tier1Diagnostic records a failure when probing a Tier-1 offline package-manager store.
type Tier1Diagnostic struct {
	Tool      string `json:"tool"`
	Command   string `json:"command"`
	FlagDrift bool   `json:"flag_drift,omitempty"`
	Error     string `json:"error"`
	Hint      string `json:"hint,omitempty"`
}

// PathResult records how a single dependency path was provisioned for a worktree.
type PathResult struct {
	Path         string            `json:"path"`
	Tier         string            `json:"tier"`             // "store" | "cow" | "hash-pool" | "install" | "skipped" | "existing"
	Layout       string            `json:"layout,omitempty"` // "entry-links" (per-worktree dir with linked entries) | "junction"
	Lockfile     string            `json:"lockfile,omitempty"`
	LockfileHash string            `json:"lockfile_hash,omitempty"`
	PoolPath     string            `json:"pool_path,omitempty"`
	Drifted      bool              `json:"drifted,omitempty"`
	Note         string            `json:"note,omitempty"`
	Diagnostics  []Tier1Diagnostic `json:"diagnostics,omitempty"`
}

// ProvisionResult summarizes dependency and mutable cache isolation for a worktree.
type ProvisionResult struct {
	Filesystem    string            `json:"filesystem"`
	Paths         []PathResult      `json:"paths"`
	MutableCaches []string          `json:"mutable_caches"`
	Diagnostics   []Tier1Diagnostic `json:"diagnostics,omitempty"`
}

type depsManifest struct {
	Entries map[string]PathResult `json:"entries"`
}

// Provision executes the three-tier safe dependency engine for a worktree.
// It NEVER links directly into mainRepoRoot's dependency directories.
func Provision(homeDir, mainRepoRoot, worktreeRoot string, cfg *config.Config, freshDeps bool) (*ProvisionResult, error) {
	return ProvisionWithEnv(homeDir, mainRepoRoot, worktreeRoot, cfg, freshDeps, os.Environ(), nil)
}

func ProvisionWithEnv(homeDir, mainRepoRoot, worktreeRoot string, cfg *config.Config, freshDeps bool, caller []string, beforeChange func(string) error) (*ProvisionResult, error) {
	return ProvisionTracked(homeDir, mainRepoRoot, worktreeRoot, cfg, freshDeps, caller, beforeChange, &fileinput.Snapshot{})
}

func ProvisionTracked(homeDir, mainRepoRoot, worktreeRoot string, cfg *config.Config, freshDeps bool, caller []string, beforeChange func(string) error, inputs *fileinput.Snapshot) (*ProvisionResult, error) {
	res := &ProvisionResult{
		Filesystem: DetectFilesystem(worktreeRoot),
	}

	// Always isolate mutable framework caches per worktree.
	caches := isolateMutableCaches(worktreeRoot, cfg.Deps.MutableCaches)
	res.MutableCaches = caches

	if cfg.Deps.Strategy == "none" || len(cfg.Deps.Paths) == 0 {
		return res, nil
	}

	// Never replace or unlink dependencies when running inside the main repository itself.
	if gitwt.PathEqual(mainRepoRoot, worktreeRoot) {
		for _, depPath := range cfg.Deps.Paths {
			res.Paths = append(res.Paths, PathResult{
				Path: depPath,
				Tier: "skipped",
				Note: "main repository uses its own dependency directory",
			})
		}
		return res, nil
	}

	manifest := &depsManifest{}
	data, err := inputs.ReadFile(manifestPath(worktreeRoot))
	if err != nil {
		return nil, fmt.Errorf("read dependency manifest: %w", err)
	}
	if data != nil && (json.Unmarshal(data, manifest) != nil || manifest.Entries == nil) {
		return nil, fmt.Errorf("invalid dependency manifest at %s; check entries before retrying", manifestPath(worktreeRoot))
	}
	if manifest.Entries == nil {
		manifest.Entries = make(map[string]PathResult)
	}

	for _, depRel := range cfg.Deps.Paths {
		pr, err := provisionOne(homeDir, mainRepoRoot, worktreeRoot, depRel, cfg, freshDeps, manifest, caller, beforeChange, inputs)
		if err != nil {
			return res, err
		}
		res.Paths = append(res.Paths, pr)
		if len(pr.Diagnostics) > 0 {
			res.Diagnostics = append(res.Diagnostics, pr.Diagnostics...)
		}
		manifest.Entries[depRel] = pr
	}

	if err := saveManifest(worktreeRoot, manifest, inputs); err != nil {
		return nil, err
	}
	return res, nil
}

func provisionOne(
	homeDir, mainRepoRoot, worktreeRoot, depRel string,
	cfg *config.Config,
	freshDeps bool,
	manifest *depsManifest, caller []string, beforeChange func(string) error, inputs *fileinput.Snapshot,
) (PathResult, error) {
	if !filepath.IsLocal(depRel) || filepath.Clean(depRel) == "." {
		return PathResult{}, fmt.Errorf("unsafe dependency path %q", depRel)
	}
	wtDepPath := filepath.Join(worktreeRoot, filepath.FromSlash(depRel))
	mainDepPath := filepath.Join(mainRepoRoot, filepath.FromSlash(depRel))

	lockRel, wtHash, err := matchLockfile(worktreeRoot, mainRepoRoot, depRel, cfg, inputs)
	if err != nil {
		return PathResult{}, err
	}
	_, mainHash, err := matchLockfile(mainRepoRoot, worktreeRoot, depRel, cfg, inputs)
	if err != nil {
		return PathResult{}, err
	}
	drifted := wtHash != "" && mainHash != "" && wtHash != mainHash

	// A virtual environment records absolute paths, so a clone or a link of one
	// would still run against the checkout it was made in.
	venv := isVenv(depRel)

	prev := manifest.Entries[depRel]
	if !freshDeps && wtHash != "" && prev.LockfileHash == wtHash && prev.Lockfile == lockRel && (prev.Tier == "store" || prev.Tier == "cow" && !drifted && !venv || prev.Tier == "install" && venv) && (cfg.Deps.Strategy == "auto" || cfg.Deps.Strategy == prev.Tier) {
		if fi, e := os.Lstat(wtDepPath); e == nil && fi.IsDir() {
			if linked, e := IsJunction(wtDepPath); e == nil && !linked {
				return prev, nil
			}
		}
	}
	if !venv && !freshDeps && !drifted && wtHash != "" && (cfg.Deps.Strategy == "auto" || cfg.Deps.Strategy == "hash-pool") {
		if prev, ok := manifest.Entries[depRel]; ok && prev.LockfileHash == wtHash && prev.Tier == "hash-pool" {
			if _, serr := os.Stat(prev.PoolPath); serr == nil {
				if prev.Layout == "entry-links" {
					if fi, lerr := os.Lstat(wtDepPath); lerr == nil && fi.IsDir() {
						if isJ, _ := IsJunction(wtDepPath); !isJ {
							return prev, nil
						}
					}
				} else if isJ, _ := IsJunction(wtDepPath); isJ {
					if target, err := ReadJunctionTarget(wtDepPath); err == nil && gitwt.PathEqual(target, prev.PoolPath) {
						return prev, nil
					}
				}
			}
		}
	}

	// A migration can still hold the previous dependency tree open. Cache
	// hits above leave the tree intact and need not interrupt that work.
	if beforeChange != nil {
		if err := beforeChange(worktreeRoot); err != nil {
			return PathResult{}, err
		}
	}

	// If an existing arboveil-managed link/layout is present and we need to re-provision (freshDeps or lockfile drift),
	// safely unlink all junctions via RemoveDirectoryW first.
	if freshDeps || drifted || prev.Tier == "hash-pool" {
		prevLayout := manifest.Entries[depRel].Layout
		if err := cleanManagedDepPath(wtDepPath, prevLayout); err != nil {
			return PathResult{}, aperr.Wrap(err, "DEP_UNLINK_FAILED",
				fmt.Sprintf("failed to safely unlink existing dependency path %s: %v", depRel, err),
				"arboveil clean --json")
		}
	}

	strategy := cfg.Deps.Strategy

	// Tier 1: Native content-addressed stores (pnpm / bun / uv) when lockfile matches.
	var tier1Diags []Tier1Diagnostic
	if !freshDeps && (strategy == "auto" || strategy == "store") {
		ok, pr, diag, err := tryTier1Store(worktreeRoot, depRel, lockRel, wtHash, caller)
		if ok {
			return pr, err
		}
		if diag != nil {
			tier1Diags = append(tier1Diags, *diag)
		}
	}
	attachDiags := func(pr PathResult) PathResult {
		if len(tier1Diags) > 0 {
			pr.Diagnostics = append(pr.Diagnostics, tier1Diags...)
		}
		return pr
	}

	// Tier 2: OS Copy-on-Write reflinks (APFS / Btrfs / XFS / Windows ReFS Dev Drive).
	if !venv && !freshDeps && !drifted && (strategy == "auto" || strategy == "cow") {
		if _, statErr := os.Stat(mainDepPath); statErr == nil {
			if _, wtExists := os.Lstat(wtDepPath); os.IsNotExist(wtExists) {
				cloned, err := TryCoWClone(mainDepPath, wtDepPath)
				if err == nil && cloned {
					return attachDiags(PathResult{
						Path:         depRel,
						Tier:         "cow",
						Lockfile:     lockRel,
						LockfileHash: wtHash,
						Note:         "cloned via OS copy-on-write extents",
					}), nil
				}
			}
		}
	}

	// Tier 3: Immutable lockfile-hashed pool in ~/.arboveil/deps/<dep>-<sha256>/<depBase>/ (NEVER pointing at main repo).
	// Nesting under a directory literally named <depBase> (e.g. .../node_modules/<pkg>) guarantees Node's
	// realpath module resolution still finds hoisted sibling dependencies inside the pool.
	if !venv && !freshDeps && !drifted && (strategy == "auto" || strategy == "hash-pool") && wtHash != "" {
		depBase := filepath.Base(filepath.FromSlash(depRel))
		poolContainer := filepath.Join(homeDir, "deps", sanitizeDepKey(depRel)+"-"+wtHash)
		poolDir := filepath.Join(poolContainer, depBase)
		// Sanity invariant: poolDir MUST live under homeDir/deps and never equal mainDepPath.
		if gitwt.PathEqual(poolDir, mainDepPath) || gitwt.PathEqual(poolContainer, mainDepPath) {
			return PathResult{}, aperr.New("DEP_UNSAFE_TARGET", "refusing to link dependency directory to main repository", "check ARBOVEIL_HOME")
		}

		// Populate pool from main repo if pool doesn't exist yet AND lockfiles match (no drift).
		if _, err := os.Stat(poolDir); os.IsNotExist(err) {
			if !drifted {
				if fi, merr := os.Stat(mainDepPath); merr == nil && fi.IsDir() {
					if cerr := populateImmutablePool(homeDir, mainDepPath, poolContainer, depBase); cerr != nil {
						return PathResult{}, aperr.Wrap(cerr, "DEP_POOL_POPULATE_FAILED",
							fmt.Sprintf("failed to populate immutable dependency pool for %s: %v", depRel, cerr),
							"arboveil hydrate --fresh-deps --json")
					}
				}
			}
		}

		if fi, err := os.Stat(poolDir); err == nil && fi.IsDir() {
			if isJ, _ := IsJunction(wtDepPath); isJ {
				_ = UnlinkJunctionSafe(wtDepPath)
			} else if _, lerr := os.Lstat(wtDepPath); lerr == nil {
				// Existing real directory in worktree: do not silently destroy user's local install.
				return attachDiags(PathResult{
					Path:         depRel,
					Tier:         "existing",
					Lockfile:     lockRel,
					LockfileHash: wtHash,
					Drifted:      drifted,
					Note:         "preserved existing worktree dependency directory",
				}), nil
			}

			// For node_modules, create a real per-worktree directory whose package entries link into
			// the read-only pool (<poolContainer>/node_modules/<pkg>) so mutable caches (.vite, .cache)
			// remain writable per worktree and Node resolves hoisted siblings via the pool's literal node_modules parent.
			if strings.EqualFold(depBase, "node_modules") {
				if err := linkNodeModulesEntries(wtDepPath, poolDir, cfg.Deps.MutableEntries); err != nil {
					return PathResult{}, aperr.Wrap(err, "DEP_JUNCTION_FAILED",
						fmt.Sprintf("failed to link %s entries from pool %s: %v", depRel, poolDir, err),
						"arboveil doctor --json")
				}
				return attachDiags(PathResult{
					Path:         depRel,
					Tier:         "hash-pool",
					Layout:       "entry-links",
					Lockfile:     lockRel,
					LockfileHash: wtHash,
					PoolPath:     poolDir,
					Drifted:      drifted,
					Note:         "per-worktree node_modules with entry links to read-only hash pool (local .vite/.cache)",
				}), nil
			}

			// For Composer vendor, keep vendor/autoload.php, vendor/composer, and vendor/bin as real
			// per-worktree copies so Composer's __DIR__ . '/../..' resolves App\ classes to this worktree,
			// while linking all third-party vendor package directories into the read-only hash pool.
			if strings.EqualFold(depBase, "vendor") {
				if err := linkVendorEntries(wtDepPath, poolDir); err != nil {
					return PathResult{}, aperr.Wrap(err, "DEP_JUNCTION_FAILED",
						fmt.Sprintf("failed to link %s entries from pool %s: %v", depRel, poolDir, err),
						"arboveil doctor --json")
				}
				return attachDiags(PathResult{
					Path:         depRel,
					Tier:         "hash-pool",
					Layout:       "entry-links",
					Lockfile:     lockRel,
					LockfileHash: wtHash,
					PoolPath:     poolDir,
					Drifted:      drifted,
					Note:         "per-worktree vendor with local autoload/composer/bin and pooled package links",
				}), nil
			}

			if err := CreateJunction(wtDepPath, poolDir); err != nil {
				return PathResult{}, aperr.Wrap(err, "DEP_JUNCTION_FAILED",
					fmt.Sprintf("failed to create safe junction for %s -> %s: %v", depRel, poolDir, err),
					"arboveil doctor --json")
			}
			return attachDiags(PathResult{
				Path:         depRel,
				Tier:         "hash-pool",
				Layout:       "junction",
				Lockfile:     lockRel,
				LockfileHash: wtHash,
				PoolPath:     poolDir,
				Drifted:      drifted,
				Note:         "linked to immutable read-only lockfile hash pool",
			}), nil
		}
	}

	// Fallback: Lockfile drifted (not in pool yet), --fresh-deps, or strategy == "install".
	if freshDeps || drifted || venv || strategy == "install" {
		cmdStr := resolveInstallCmd(depRel, lockRel, cfg.Deps.InstallCmd)
		dir := worktreeRoot
		if venv && cmdStr != cfg.Deps.InstallCmd[depRel] {
			dir = filepath.Dir(wtDepPath)
		}
		if cmdStr != "" {
			if isJ, _ := IsJunction(wtDepPath); isJ {
				if err := UnlinkJunctionSafe(wtDepPath); err != nil {
					return PathResult{}, err
				}
			}
			if err := shell.RunWithEnv(dir, cmdStr, nil, caller); err != nil {
				return PathResult{}, aperr.Wrap(err, "DEP_INSTALL_FAILED",
					fmt.Sprintf("isolated dependency install failed for %s (%s): %v", depRel, cmdStr, err),
					cmdStr)
			}
			note := "installed isolated dependencies in worktree"
			if drifted {
				note = "lockfile drift detected; installed isolated dependencies in worktree"
			}
			return attachDiags(PathResult{
				Path:         depRel,
				Tier:         "install",
				Lockfile:     lockRel,
				LockfileHash: wtHash,
				Drifted:      drifted,
				Note:         note,
			}), nil
		}
	}

	return attachDiags(PathResult{
		Path:         depRel,
		Tier:         "skipped",
		Lockfile:     lockRel,
		LockfileHash: wtHash,
		Drifted:      drifted,
		Note:         "no cached pool or install command available",
	}), nil
}

func isFlagDriftError(msg string) bool {
	lower := strings.ToLower(msg)
	for _, pat := range []string{
		"unknown flag",
		"unrecognized option",
		"unknown option",
		"unexpected argument",
		"invalid flag",
		"no such flag",
		"invalid option",
	} {
		if strings.Contains(lower, pat) {
			return true
		}
	}
	return false
}

func tryTier1Store(worktreeRoot, depRel, lockRel, wtHash string, caller []string) (bool, PathResult, *Tier1Diagnostic, error) {
	base := strings.ToLower(filepath.Base(lockRel))
	var tool string
	var args []string
	switch base {
	case "pnpm-lock.yaml":
		tool = "pnpm"
		args = []string{"install", "--offline", "--prefer-offline", "--frozen-lockfile"}
	case "bun.lock", "bun.lockb":
		tool = "bun"
		args = []string{"install", "--offline", "--frozen-lockfile"}
	case "uv.lock":
		tool = "uv"
		args = []string{"sync", "--offline", "--frozen"}
	default:
		return false, PathResult{}, nil, nil
	}

	cmdStr := tool + " " + strings.Join(args, " ")
	dir := worktreeRoot
	if isVenv(depRel) {
		dir = filepath.Join(worktreeRoot, filepath.Dir(filepath.FromSlash(depRel)))
	}
	if err := shell.RunWithEnv(dir, cmdStr, nil, caller); err != nil {
		msg := strings.TrimSpace(err.Error())
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		diag := &Tier1Diagnostic{
			Tool:      tool,
			Command:   cmdStr,
			FlagDrift: isFlagDriftError(msg),
			Error:     msg,
		}
		if !diag.FlagDrift {
			fill := tool + " install"
			if tool == "uv" {
				fill = "uv sync"
			}
			diag.Hint = fmt.Sprintf("the offline %s cache may be cold; run `%s` once in the main checkout to fill it", tool, fill)
		}
		// Fall through to Tier 2/3 if offline store is cold or flags drifted.
		return false, PathResult{}, diag, nil
	}
	return true, PathResult{
		Path:         depRel,
		Tier:         "store",
		Lockfile:     lockRel,
		LockfileHash: wtHash,
		Note:         fmt.Sprintf("linked from native %s content-addressed store", tool),
	}, nil, nil
}

func populateImmutablePool(homeDir, srcDir, poolContainer, depBase string) error {
	poolParent := filepath.Dir(poolContainer)
	if err := os.MkdirAll(poolParent, 0o755); err != nil {
		return err
	}
	var rb [6]byte
	_, _ = rand.Read(rb[:])
	stageContainer := filepath.Join(poolParent, ".stage-"+hex.EncodeToString(rb[:]))
	defer func() {
		if _, err := os.Stat(stageContainer); err == nil {
			_ = ClearReadOnlyTree(stageContainer)
			_ = os.RemoveAll(stageContainer)
		}
	}()

	stageDepDir := filepath.Join(stageContainer, depBase)
	if err := copyDirSkippingCaches(srcDir, stageDepDir); err != nil {
		return err
	}
	// Consumers may link the winner immediately after rename; never publish a writable tree.
	if err := SetReadOnlyTree(stageContainer); err != nil {
		return err
	}
	if err := os.Rename(stageContainer, poolContainer); err != nil {
		// Another concurrent worktree may have won the atomic rename race; verify target exists.
		if fi, serr := os.Stat(filepath.Join(poolContainer, depBase)); serr == nil && fi.IsDir() {
			return nil
		}
		return err
	}
	return nil
}

func linkVendorEntries(wtVendor, poolDir string) error {
	if err := os.MkdirAll(wtVendor, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		return err
	}
	if err := parallelEntries(entries, true, func(entry os.DirEntry) error {
		name := entry.Name()
		lower := strings.ToLower(name)
		srcEntry := filepath.Join(poolDir, name)
		dstEntry := filepath.Join(wtVendor, name)

		// Keep autoload.php, composer/, and bin/ as real per-worktree copies so Composer's
		// __DIR__ . '/../..' resolves App\ classes and binaries relative to this worktree.
		// Pass poolDir (the vendor root) as srcRoot so relative vendor/bin/* symlinks (../pkg/bin/tool)
		// remain links resolving through the worktree's package junctions.
		if lower == "composer" || lower == "bin" {
			if entry.IsDir() {
				if err := copyDirRecursive(gitwt.NormalizePath(poolDir), srcEntry, dstEntry, map[string]bool{}); err != nil {

					return err
				}
				return nil
			}
		}
		if entry.IsDir() {
			if err := CreateJunction(dstEntry, srcEntry); err != nil {

				return err
			}
		} else {
			info, ierr := entry.Info()
			if ierr != nil {

				return ierr
			}
			if err := copyFile(srcEntry, dstEntry, info.Mode()); err != nil {

				return err
			}
		}
		return nil
	}); err != nil {
		_ = cleanManagedDepPath(wtVendor, "entry-links")
		return err
	}
	return nil
}

func isVenv(depRel string) bool {
	base := strings.ToLower(filepath.Base(filepath.FromSlash(depRel)))
	return base == ".venv" || base == "venv"
}

// mutableEntries names the node_modules folders that get a writable copy.
// prisma generate writes .prisma, and @prisma/client must be copied with it:
// linked, Node would resolve its .prisma from the read-only pool.
func mutableEntries(poolDir string, configured []string) map[string]bool {
	entries := map[string]bool{".prisma": true}
	if fi, err := os.Stat(filepath.Join(poolDir, ".prisma")); err == nil && fi.IsDir() {
		entries["@prisma/client"] = true
	}
	for _, e := range configured {
		entries[e] = true
	}
	return entries
}

// linkScope makes a real scope folder so that some of its packages can be
// copies while the rest stay linked into the pool.
func linkScope(wtScope, poolDir, scope string, mutable map[string]bool) error {
	if err := os.MkdirAll(wtScope, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(poolDir, scope))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		src := filepath.Join(poolDir, scope, entry.Name())
		dst := filepath.Join(wtScope, entry.Name())
		switch {
		case mutable[scope+"/"+entry.Name()]:
			err = copyDirRecursive(gitwt.NormalizePath(poolDir), src, dst, map[string]bool{})
		case entry.IsDir():
			err = CreateJunction(dst, src)
		default:
			var info os.FileInfo
			if info, err = entry.Info(); err == nil {
				err = copyFile(src, dst, info.Mode())
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func linkNodeModulesEntries(wtNodeModules, poolDir string, configured []string) error {
	if err := os.MkdirAll(wtNodeModules, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		return err
	}
	mutable := mutableEntries(poolDir, configured)
	if err := parallelEntries(entries, true, func(entry os.DirEntry) error {
		name := entry.Name()
		if name == ".vite" || name == ".cache" {
			return nil
		}
		srcEntry := filepath.Join(poolDir, name)
		dstEntry := filepath.Join(wtNodeModules, name)
		if entry.IsDir() {
			if mutable[name] {
				return copyDirRecursive(gitwt.NormalizePath(poolDir), srcEntry, dstEntry, map[string]bool{})
			}
			for wanted := range mutable {
				if strings.HasPrefix(wanted, name+"/") {
					return linkScope(dstEntry, poolDir, name, mutable)
				}
			}
			if err := CreateJunction(dstEntry, srcEntry); err != nil {

				return err
			}
		} else {
			info, ierr := entry.Info()
			if ierr != nil {

				return ierr
			}
			if err := copyFile(srcEntry, dstEntry, info.Mode()); err != nil {

				return err
			}
		}
		return nil
	}); err != nil {
		_ = cleanManagedDepPath(wtNodeModules, "entry-links")
		return err
	}
	// Pre-create writable per-worktree mutable cache directories inside the real node_modules directory.
	_ = os.MkdirAll(filepath.Join(wtNodeModules, ".vite"), 0o755)
	_ = os.MkdirAll(filepath.Join(wtNodeModules, ".cache"), 0o755)
	return nil
}

// cleanManagedDepPath safely unlinks either a root-level junction or a per-worktree entry-links directory
// (unlinking every child junction via RemoveDirectoryW before removing local cache dirs).
func cleanManagedDepPath(wtDepPath, layout string) error {
	isJ, err := IsJunction(wtDepPath)
	if err != nil {
		return err
	}
	if isJ {
		return UnlinkJunctionSafe(wtDepPath)
	}
	if _, err := os.Lstat(wtDepPath); os.IsNotExist(err) {
		return nil
	}
	if layout != "entry-links" {
		// Check whether this directory contains arboveil junctions (defensive for missing manifest).
		entries, rerr := os.ReadDir(wtDepPath)
		if rerr != nil {
			return nil
		}
		hasChildJunction := false
		for _, e := range entries {
			if cj, _ := IsJunction(filepath.Join(wtDepPath, e.Name())); cj {
				hasChildJunction = true
				break
			}
		}
		if !hasChildJunction {
			return nil
		}
	}

	entries, err := os.ReadDir(wtDepPath)
	if err != nil {
		return err
	}
	for _, e := range entries {
		child := filepath.Join(wtDepPath, e.Name())
		if cj, _ := IsJunction(child); cj {
			if err := UnlinkJunctionSafe(child); err != nil {
				return err
			}
			continue
		}
		// A scope folder made for a copied package holds links of its own, which
		// must be unlinked before the folder is removed.
		if strings.HasPrefix(e.Name(), "@") {
			if err := cleanManagedDepPath(child, "entry-links"); err != nil {
				return err
			}
			continue
		}
		// Only remove non-junction local files/caches (.vite, .cache, copied metadata) after verifying no junction.
		if err := os.RemoveAll(child); err != nil {
			return err
		}
	}
	return os.Remove(wtDepPath)
}

func copyDirSkippingCaches(src, dst string) error {
	return copyDirRecursive(gitwt.NormalizePath(src), src, dst, map[string]bool{})
}

func isWithinDir(target, root string) bool {
	nt := gitwt.NormalizePath(target)
	nr := gitwt.NormalizePath(root)
	if gitwt.PathEqual(nt, nr) {
		return true
	}
	rel, err := filepath.Rel(nr, nt)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func pointsIntoSkippedCache(resolved, srcRoot string) bool {
	rel, err := filepath.Rel(gitwt.NormalizePath(srcRoot), gitwt.NormalizePath(resolved))
	if err != nil {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == ".vite" || seg == ".cache" {
			return true
		}
	}
	return false
}

// copyDirRecursive copies src into dst while preserving in-tree relative symlinks (such as POSIX
// node_modules/.bin/* -> ../pkg/bin/cli.js) and materializing links that escape outside srcRoot
// (such as npm workspace links pointing back into the main repository).
func copyDirRecursive(srcRoot, src, dst string, ancestors map[string]bool) error {
	realSrc := gitwt.NormalizePath(src)
	if ancestors[realSrc] {
		return nil // guard against symlink/junction cycles
	}
	nextAncestors := make(map[string]bool, len(ancestors)+1)
	for k, v := range ancestors {
		nextAncestors[k] = v
	}
	nextAncestors[realSrc] = true

	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := parallelEntries(entries, len(ancestors) == 0, func(d os.DirEntry) error {
		name := d.Name()
		srcPath := filepath.Join(src, name)
		dstPath := filepath.Join(dst, name)

		// Never copy mutable framework caches (.vite, .cache) into the immutable pool.
		if d.IsDir() && (name == ".vite" || name == ".cache") {
			return nil
		}

		// Detect both POSIX symlinks and Windows NTFS junctions (which ReadDir reports as ModeIrregular).
		isSymlink := d.Type()&os.ModeSymlink != 0
		isJunc, _ := IsJunction(srcPath)
		if isSymlink || isJunc {
			var rawTarget string
			var resolved string
			if isSymlink {
				if lt, lerr := os.Readlink(srcPath); lerr == nil {
					rawTarget = lt
					if filepath.IsAbs(lt) {
						resolved = lt
					} else {
						resolved = filepath.Join(filepath.Dir(srcPath), lt)
					}
				}
			}
			if resolved == "" && isJunc {
				if jt, jerr := ReadJunctionTarget(srcPath); jerr == nil {
					resolved = jt
				}
			}
			if resolved == "" {
				return nil
			}

			fi, serr := os.Stat(resolved)
			if serr != nil {
				return nil // skip dangling links cleanly before recreating or copying
			}

			// Preserve in-tree relative symlinks (e.g. .bin/vite -> ../vite/bin/vite.js) only when
			// BOTH the link's own path and its resolved target sit inside srcRoot (so relative links
			// inside a materialized out-of-tree workspace directory do not dangle at their new depth)
			// and the target does not point into a skipped mutable cache directory (.vite, .cache).
			if isSymlink && rawTarget != "" && !filepath.IsAbs(rawTarget) &&
				isWithinDir(src, srcRoot) && isWithinDir(resolved, srcRoot) && !pointsIntoSkippedCache(resolved, srcRoot) {
				if lerr := os.Symlink(rawTarget, dstPath); lerr == nil {
					return nil
				}
				// Fall through to copy if OS forbids unprivileged file symlinks on Windows.
			}

			if fi.IsDir() {
				if err := copyDirRecursive(srcRoot, resolved, dstPath, nextAncestors); err != nil {
					return err
				}
			} else {
				if err := copyFile(resolved, dstPath, fi.Mode()); err != nil {
					return err
				}
			}
			return nil
		}

		if d.IsDir() {
			if err := copyDirRecursive(srcRoot, srcPath, dstPath, nextAncestors); err != nil {
				return err
			}
			return nil
		}

		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if err := copyFile(srcPath, dstPath, info.Mode()); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	return nil
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	// Keep copied files owner-writable (preserving execute bits) so per-worktree local copies
	// (such as vendor/autoload.php or vendor/composer/) remain cleanable even when copied from a read-only pool.
	perm := (mode.Perm() & 0o755) | 0o600
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	closeErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return closeErr
}

// CleanWorktree safely unlinks all dependency junctions in worktreeRoot using RemoveDirectoryW (Windows)
// or os.Remove (POSIX), guaranteeing neither the hash pool nor the main repository is ever modified.
func CleanWorktree(worktreeRoot, mainRepoRoot string, cfg *config.Config) ([]string, error) {
	if gitwt.PathEqual(worktreeRoot, mainRepoRoot) {
		return nil, nil
	}
	paths := make(map[string]struct{})
	for _, p := range cfg.Deps.Paths {
		paths[p] = struct{}{}
	}
	manifest := loadManifest(worktreeRoot)
	for p := range manifest.Entries {
		paths[p] = struct{}{}
	}

	var unlinked []string
	for rel := range paths {
		if !filepath.IsLocal(rel) || filepath.Clean(rel) == "." {
			return nil, fmt.Errorf("unsafe managed dependency path %q", rel)
		}
		full := filepath.Join(worktreeRoot, filepath.FromSlash(rel))
		prevLayout := manifest.Entries[rel].Layout
		isJ, err := IsJunction(full)
		if err != nil {
			return unlinked, err
		}
		if isJ || prevLayout == "entry-links" {
			if _, statErr := os.Lstat(full); statErr == nil {
				if err := cleanManagedDepPath(full, prevLayout); err != nil {
					return unlinked, err
				}
				unlinked = append(unlinked, rel)
			}
		}
	}

	// Remove per-worktree public/hot if generated, and .arboveil runtime metadata dir.
	_ = os.Remove(filepath.Join(worktreeRoot, "public", "hot"))
	_ = os.RemoveAll(filepath.Join(worktreeRoot, ".arboveil"))
	return unlinked, nil
}

func isolateMutableCaches(worktreeRoot string, extra []string) []string {
	candidates := append([]string(nil), DefaultMutableCaches...)
	candidates = append(candidates, extra...)

	// Only create framework-specific dirs when that framework structure exists, always creating .arboveil/cache/vite.
	var created []string
	seen := make(map[string]bool)
	for _, rel := range candidates {
		if seen[rel] {
			continue
		}
		seen[rel] = true
		full := filepath.Join(worktreeRoot, filepath.FromSlash(rel))
		shouldCreate := strings.HasPrefix(rel, ".arboveil/")
		if !shouldCreate {
			top := strings.Split(filepath.ToSlash(rel), "/")[0]
			if _, err := os.Stat(filepath.Join(worktreeRoot, top)); err == nil {
				shouldCreate = true
			}
			// Always create Laravel bootstrap/cache and storage/* when artisan exists.
			if _, err := os.Stat(filepath.Join(worktreeRoot, "artisan")); err == nil &&
				(top == "bootstrap" || top == "storage") {
				shouldCreate = true
			}
		}
		if shouldCreate {
			if err := os.MkdirAll(full, 0o755); err == nil {
				created = append(created, rel)
			}
		}
	}
	return created
}

func matchLockfile(root, otherRoot, depRel string, cfg *config.Config, inputs *fileinput.Snapshot) (string, string, error) {
	depLower := strings.ToLower(filepath.Base(depRel))
	depDir := filepath.Dir(filepath.FromSlash(depRel))

	// Prefer lockfile corresponding to dep type (e.g. node_modules -> package-lock.json/pnpm-lock.yaml/bun.lock, vendor -> composer.lock).
	var preferred []string
	var fallback []string
	for _, lf := range cfg.Deps.Lockfiles {
		lfBase := strings.ToLower(filepath.Base(lf))
		if depLower == "node_modules" && (strings.Contains(lfBase, "package-lock") || strings.Contains(lfBase, "pnpm-lock") || strings.Contains(lfBase, "bun.lock") || strings.Contains(lfBase, "yarn.lock")) {
			preferred = append(preferred, lf)
		} else if depLower == "vendor" && strings.Contains(lfBase, "composer.lock") {
			preferred = append(preferred, lf)
		} else if (depLower == ".venv" || depLower == "venv") && strings.Contains(lfBase, "uv.lock") {
			preferred = append(preferred, lf)
		} else {
			fallback = append(fallback, lf)
		}
	}

	// Also auto-check standard lockfile names in depDir if none were listed explicitly.
	if len(preferred) == 0 {
		switch depLower {
		case "node_modules":
			for _, name := range []string{"pnpm-lock.yaml", "bun.lock", "package-lock.json", "yarn.lock"} {
				preferred = append(preferred, filepath.ToSlash(filepath.Join(depDir, name)))
			}
		case "vendor":
			preferred = append(preferred, filepath.ToSlash(filepath.Join(depDir, "composer.lock")))
		case ".venv", "venv":
			preferred = append(preferred, filepath.ToSlash(filepath.Join(depDir, "uv.lock")))
		}
	}

	// A nested project's own lockfile beats another directory's.
	slices.SortStableFunc(preferred, func(a, b string) int {
		far := func(lf string) int {
			if filepath.Dir(filepath.FromSlash(lf)) == depDir {
				return 0
			}
			return 1
		}
		return far(a) - far(b)
	})

	candidates := append(preferred, fallback...)
	for _, lf := range candidates {
		full := filepath.Join(root, filepath.FromSlash(lf))
		h, err := inputs.Hash(full)
		if err != nil {
			return "", "", fmt.Errorf("check dependency lockfile %s: %w", lf, err)
		}
		if h != "" {
			if err := checkLockPrivacy(full, cfg.Env.Files, root, otherRoot); err != nil {
				return "", "", err
			}
			return lf, h, nil
		}
	}
	return "", "", nil
}

// Manifest and pool keys are public, even when an environment file is
// selected through a symlink, hard link or overlapping configuration.
func checkLockPrivacy(path string, files []string, roots ...string) error {
	lock, err := os.Stat(path)
	if err != nil {
		return err
	}
	for _, root := range roots {
		for _, rel := range files {
			env := filepath.Join(root, rel)
			for _, private := range []string{env, env + ".example", env + ".template"} {
				if info, e := os.Stat(private); e == nil && os.SameFile(lock, info) {
					return fmt.Errorf("environment file %s cannot also serve as a lockfile", path)
				}
			}
		}
	}
	return nil
}

func sanitizeDepKey(depRel string) string {
	s := strings.ToLower(filepath.ToSlash(depRel))
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, ".", "_")
	s = strings.Trim(s, "_")
	if s == "" {
		return "deps"
	}
	return s
}

func resolveInstallCmd(depRel, lockRel string, overrides map[string]string) string {
	if overrides != nil {
		if c, ok := overrides[depRel]; ok && strings.TrimSpace(c) != "" {
			return c
		}
	}
	base := strings.ToLower(filepath.Base(lockRel))
	switch base {
	case "pnpm-lock.yaml":
		return "pnpm install --prefer-offline"
	case "bun.lock", "bun.lockb":
		return "bun install"
	case "package-lock.json":
		return "npm ci --prefer-offline --no-audit --no-fund"
	case "yarn.lock":
		return "yarn install --frozen-lockfile --prefer-offline"
	case "composer.lock":
		return "composer install --no-interaction --prefer-dist"
	case "uv.lock":
		return "uv sync"
	}
	return ""
}

func manifestPath(worktreeRoot string) string {
	return filepath.Join(worktreeRoot, ".arboveil", "deps-manifest.json")
}

func loadManifest(worktreeRoot string) *depsManifest {
	m := &depsManifest{Entries: make(map[string]PathResult)}
	b, err := os.ReadFile(manifestPath(worktreeRoot))
	if err != nil {
		return m
	}
	_ = json.Unmarshal(b, m)
	return m
}

func saveManifest(worktreeRoot string, m *depsManifest, inputs *fileinput.Snapshot) error {
	p := manifestPath(worktreeRoot)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return inputs.Write(p, b, 0644, true)
}

// Fan out only the first level so deep trees cannot exhaust file handles or deadlock nested workers.
func parallelEntries(entries []os.DirEntry, parallel bool, do func(os.DirEntry) error) error {
	if !parallel || len(entries) < 2 {
		for _, e := range entries {
			if err := do(e); err != nil {
				return err
			}
		}
		return nil
	}
	n := min(8, len(entries))
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			for j := i; j < len(entries); j += n {
				if err := do(entries[j]); err != nil {
					errs[i] = err
					return
				}
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// Evict only recognized pools with no live manifest reference. Callers exclude concurrent provisioning.
func Evict(home string, roots []string, keep int, access map[string]int64, pins map[string]bool) ([]string, error) {
	return evict(home, roots, keep, access, pins, time.Time{}, nil, 0)
}

func Prune(home string, roots []string, access map[string]int64, pins map[string]bool, sizes PoolSizes) ([]string, error) {
	return evict(home, roots, 0, access, pins, time.Now(), sizes, 5_000_000_000)
}

func evict(home string, roots []string, keep int, access map[string]int64, pins map[string]bool, now time.Time, sizes PoolSizes, maxBytes int64) ([]string, error) {
	automatic := !now.IsZero()
	used := pins
	for _, root := range roots {
		b, e := os.ReadFile(manifestPath(root))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		var m depsManifest
		if e = json.Unmarshal(b, &m); e != nil {
			return nil, e
		}
		for _, entry := range m.Entries {
			if entry.PoolPath != "" {
				used[filepath.Base(filepath.Dir(entry.PoolPath))] = true
			}
		}
	}
	dir := filepath.Join(home, "deps")
	pools, e := poolDirs(dir)
	if e != nil {
		return nil, e
	}
	var idle []os.FileInfo
	var total int64
	for _, fi := range pools {
		n := fi.Name()
		if sample, ok := sizes[n]; ok && os.SameFile(sample.dir, fi) {
			total += sample.bytes
		} else {
			delete(sizes, n)
		}
		if !used[n] {
			idle = append(idle, fi)
		}
	}
	slices.SortFunc(idle, func(a, b os.FileInfo) int {
		return cmp.Compare(max(access[a.Name()], a.ModTime().UnixNano()), max(access[b.Name()], b.ModTime().UnixNano()))
	})
	cutoff := now.Add(-30 * 24 * time.Hour).UnixNano()
	removed := []string{}
	for _, d := range idle[:max(0, len(idle)-keep)] {
		if automatic && max(access[d.Name()], d.ModTime().UnixNano()) >= cutoff {
			if total <= maxBytes {
				break
			}
			if _, measured := sizes[d.Name()]; !measured {
				continue
			}
		}
		total -= sizes[d.Name()].bytes
		p := filepath.Join(dir, d.Name())
		if e := ClearReadOnlyTree(p); e != nil {
			return removed, e
		}
		if e := os.RemoveAll(p); e != nil {
			return removed, e
		}
		removed = append(removed, d.Name())
	}
	return removed, nil
}

// PoolSizes identifies immutable pool generations measured without holding the eviction lock.
type PoolSizes map[string]poolSize
type poolSize struct {
	dir   os.FileInfo
	bytes int64
}

func MeasurePools(home string) (PoolSizes, error) {
	dir := filepath.Join(home, "deps")
	pools, e := poolDirs(dir)
	if e != nil {
		return nil, e
	}
	sizes := make(PoolSizes, len(pools))
	for _, fi := range pools {
		// Windows may resolve directory IDs lazily; bind the snapshot to this generation before walking.
		if !os.SameFile(fi, fi) {
			continue
		}
		root := filepath.Join(dir, fi.Name())
		var size int64
		e = filepath.WalkDir(root, func(p string, entry fs.DirEntry, e error) error {
			if e != nil {
				return e
			}
			if entry.IsDir() {
				if junction, e := IsJunction(p); e != nil {
					return e
				} else if junction {
					return filepath.SkipDir
				}
				return nil
			}
			if !entry.Type().IsRegular() {
				return nil
			}
			info, e := entry.Info()
			if e != nil {
				return e
			}
			size += info.Size()
			return nil
		})
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		sizes[fi.Name()] = poolSize{fi, size}
	}
	return sizes, nil
}

func poolDirs(dir string) ([]os.FileInfo, error) {
	entries, e := os.ReadDir(dir)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	var pools []os.FileInfo
	for _, entry := range entries {
		n := entry.Name()
		if !entry.IsDir() || len(n) < 66 || n[len(n)-65] != '-' {
			continue
		}
		if _, e := hex.DecodeString(n[len(n)-64:]); e != nil {
			continue
		}
		if link, e := IsJunction(filepath.Join(dir, n)); os.IsNotExist(e) || link {
			continue
		} else if e != nil {
			return nil, e
		}
		fi, e := entry.Info()
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		pools = append(pools, fi)
	}
	return pools, nil
}

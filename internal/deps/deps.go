package deps

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/niks0501/arboveil/internal/aperr"
	"github.com/niks0501/arboveil/internal/config"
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
}

// PathResult records how a single dependency path was provisioned for a worktree.
type PathResult struct {
	Path         string `json:"path"`
	Tier         string `json:"tier"` // "store" | "cow" | "hash-pool" | "install" | "skipped" | "existing"
	Layout       string `json:"layout,omitempty"` // "entry-links" (per-worktree dir with linked entries) | "junction"
	Lockfile     string `json:"lockfile,omitempty"`
	LockfileHash string `json:"lockfile_hash,omitempty"`
	PoolPath     string `json:"pool_path,omitempty"`
	Drifted      bool   `json:"drifted,omitempty"`
	Note         string `json:"note,omitempty"`
}

// ProvisionResult summarizes dependency and mutable cache isolation for a worktree.
type ProvisionResult struct {
	Filesystem    string       `json:"filesystem"`
	Paths         []PathResult `json:"paths"`
	MutableCaches []string     `json:"mutable_caches"`
}

type depsManifest struct {
	Entries map[string]PathResult `json:"entries"`
}

// Provision executes the three-tier safe dependency engine for a worktree.
// It NEVER links directly into mainRepoRoot's dependency directories.
func Provision(homeDir, mainRepoRoot, worktreeRoot string, cfg *config.Config, freshDeps bool) (*ProvisionResult, error) {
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

	manifest := loadManifest(worktreeRoot)
	if manifest.Entries == nil {
		manifest.Entries = make(map[string]PathResult)
	}

	for _, depRel := range cfg.Deps.Paths {
		pr, err := provisionOne(homeDir, mainRepoRoot, worktreeRoot, depRel, cfg, freshDeps, manifest)
		if err != nil {
			return res, err
		}
		res.Paths = append(res.Paths, pr)
		manifest.Entries[depRel] = pr
	}

	_ = saveManifest(worktreeRoot, manifest)
	return res, nil
}

func provisionOne(
	homeDir, mainRepoRoot, worktreeRoot, depRel string,
	cfg *config.Config,
	freshDeps bool,
	manifest *depsManifest,
) (PathResult, error) {
	wtDepPath := filepath.Join(worktreeRoot, filepath.FromSlash(depRel))
	mainDepPath := filepath.Join(mainRepoRoot, filepath.FromSlash(depRel))

	lockRel, wtHash := matchLockfile(worktreeRoot, depRel, cfg.Deps.Lockfiles)
	_, mainHash := matchLockfile(mainRepoRoot, depRel, cfg.Deps.Lockfiles)
	drifted := wtHash != "" && mainHash != "" && wtHash != mainHash

	// Fast-path idempotency: if already linked to the matching hash pool and not requesting fresh deps, return immediately (<1ms).
	if !freshDeps && wtHash != "" {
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

	// If an existing arboveil-managed link/layout is present and we need to re-provision (freshDeps or lockfile drift),
	// safely unlink all junctions via RemoveDirectoryW first.
	if freshDeps || drifted {
		prevLayout := manifest.Entries[depRel].Layout
		if err := cleanManagedDepPath(wtDepPath, prevLayout); err != nil {
			return PathResult{}, aperr.Wrap(err, "DEP_UNLINK_FAILED",
				fmt.Sprintf("failed to safely unlink existing dependency path %s: %v", depRel, err),
				"arboveil clean --json")
		}
	}

	strategy := cfg.Deps.Strategy

	// Tier 1: Native content-addressed stores (pnpm / bun / uv) when lockfile matches.
	if !freshDeps && (strategy == "auto" || strategy == "store") {
		if ok, pr, err := tryTier1Store(worktreeRoot, depRel, lockRel, wtHash); ok {
			return pr, err
		}
	}

	// Tier 2: OS Copy-on-Write reflinks (APFS / Btrfs / XFS / Windows ReFS Dev Drive).
	if !freshDeps && !drifted && (strategy == "auto" || strategy == "cow") {
		if _, statErr := os.Stat(mainDepPath); statErr == nil {
			if _, wtExists := os.Lstat(wtDepPath); os.IsNotExist(wtExists) {
				cloned, err := TryCoWClone(mainDepPath, wtDepPath)
				if err == nil && cloned {
					return PathResult{
						Path:         depRel,
						Tier:         "cow",
						Lockfile:     lockRel,
						LockfileHash: wtHash,
						Note:         "cloned via OS copy-on-write extents",
					}, nil
				}
			}
		}
	}

	// Tier 3: Immutable lockfile-hashed pool in ~/.arboveil/deps/<dep>-<sha256>/ (NEVER pointing at main repo).
	if !freshDeps && (strategy == "auto" || strategy == "hash-pool") && wtHash != "" {
		poolDir := filepath.Join(homeDir, "deps", sanitizeDepKey(depRel)+"-"+wtHash)
		// Sanity invariant: poolDir MUST live under homeDir/deps and never equal mainDepPath.
		if gitwt.PathEqual(poolDir, mainDepPath) {
			return PathResult{}, aperr.New("DEP_UNSAFE_TARGET", "refusing to link dependency directory to main repository", "check ARBOVEIL_HOME")
		}

		// Populate pool from main repo if pool doesn't exist yet AND lockfiles match (no drift).
		if _, err := os.Stat(poolDir); os.IsNotExist(err) {
			if !drifted {
				if fi, merr := os.Stat(mainDepPath); merr == nil && fi.IsDir() {
					if cerr := populateImmutablePool(homeDir, mainDepPath, poolDir); cerr != nil {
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
				return PathResult{
					Path:         depRel,
					Tier:         "existing",
					Lockfile:     lockRel,
					LockfileHash: wtHash,
					Drifted:      drifted,
					Note:         "preserved existing worktree dependency directory",
				}, nil
			}

			// For node_modules, create a real per-worktree directory whose package entries link into
			// the read-only pool so mutable caches (node_modules/.vite, node_modules/.cache) remain
			// writable and isolated per worktree on both Windows (deny-write ACL) and POSIX (0555).
			if strings.EqualFold(filepath.Base(depRel), "node_modules") {
				if err := linkNodeModulesEntries(wtDepPath, poolDir); err != nil {
					return PathResult{}, aperr.Wrap(err, "DEP_JUNCTION_FAILED",
						fmt.Sprintf("failed to link %s entries from pool %s: %v", depRel, poolDir, err),
						"arboveil doctor --json")
				}
				return PathResult{
					Path:         depRel,
					Tier:         "hash-pool",
					Layout:       "entry-links",
					Lockfile:     lockRel,
					LockfileHash: wtHash,
					PoolPath:     poolDir,
					Drifted:      drifted,
					Note:         "per-worktree node_modules with entry links to read-only hash pool (local .vite/.cache)",
				}, nil
			}

			if err := CreateJunction(wtDepPath, poolDir); err != nil {
				return PathResult{}, aperr.Wrap(err, "DEP_JUNCTION_FAILED",
					fmt.Sprintf("failed to create safe junction for %s -> %s: %v", depRel, poolDir, err),
					"arboveil doctor --json")
			}
			return PathResult{
				Path:         depRel,
				Tier:         "hash-pool",
				Layout:       "junction",
				Lockfile:     lockRel,
				LockfileHash: wtHash,
				PoolPath:     poolDir,
				Drifted:      drifted,
				Note:         "linked to immutable read-only lockfile hash pool",
			}, nil
		}
	}

	// Fallback: Lockfile drifted (not in pool yet), --fresh-deps, or strategy == "install".
	if freshDeps || drifted || strategy == "install" {
		cmdStr := resolveInstallCmd(depRel, lockRel, cfg.Deps.InstallCmd)
		if cmdStr != "" {
			if isJ, _ := IsJunction(wtDepPath); isJ {
				if err := UnlinkJunctionSafe(wtDepPath); err != nil {
					return PathResult{}, err
				}
			}
			if err := runShellCommand(worktreeRoot, cmdStr); err != nil {
				return PathResult{}, aperr.Wrap(err, "DEP_INSTALL_FAILED",
					fmt.Sprintf("isolated dependency install failed for %s (%s): %v", depRel, cmdStr, err),
					cmdStr)
			}
			note := "installed isolated dependencies in worktree"
			if drifted {
				note = "lockfile drift detected; installed isolated dependencies in worktree"
			}
			return PathResult{
				Path:         depRel,
				Tier:         "install",
				Lockfile:     lockRel,
				LockfileHash: wtHash,
				Drifted:      drifted,
				Note:         note,
			}, nil
		}
	}

	return PathResult{
		Path:         depRel,
		Tier:         "skipped",
		Lockfile:     lockRel,
		LockfileHash: wtHash,
		Drifted:      drifted,
		Note:         "no cached pool or install command available",
	}, nil
}

func tryTier1Store(worktreeRoot, depRel, lockRel, wtHash string) (bool, PathResult, error) {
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
		return false, PathResult{}, nil
	}

	if _, err := exec.LookPath(tool); err != nil {
		return false, PathResult{}, nil
	}
	cmd := exec.Command(tool, args...)
	cmd.Dir = worktreeRoot
	if out, err := cmd.CombinedOutput(); err != nil {
		// Fall through to Tier 2/3 if offline store is cold.
		_ = out
		return false, PathResult{}, nil
	}
	return true, PathResult{
		Path:         depRel,
		Tier:         "store",
		Lockfile:     lockRel,
		LockfileHash: wtHash,
		Note:         fmt.Sprintf("linked from native %s content-addressed store", tool),
	}, nil
}

func populateImmutablePool(homeDir, srcDir, poolDir string) error {
	poolParent := filepath.Dir(poolDir)
	if err := os.MkdirAll(poolParent, 0o755); err != nil {
		return err
	}
	var rb [6]byte
	_, _ = rand.Read(rb[:])
	stageDir := filepath.Join(poolParent, ".stage-"+hex.EncodeToString(rb[:]))
	defer func() {
		// Clean up staging directory if rename did not consume it.
		if _, err := os.Stat(stageDir); err == nil {
			_ = ClearReadOnlyTree(stageDir)
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := copyDirSkippingCaches(srcDir, stageDir); err != nil {
		return err
	}
	if err := os.Rename(stageDir, poolDir); err != nil {
		// Another concurrent worktree may have won the atomic rename race; verify poolDir now exists.
		if fi, serr := os.Stat(poolDir); serr == nil && fi.IsDir() {
			return nil
		}
		return err
	}
	// Apply read-only ACLs / permissions after atomic rename into poolDir so the final pool rejects
	// both file overwrites and new file/directory creation inside any pool directory.
	if err := SetReadOnlyTree(poolDir); err != nil {
		return err
	}
	return nil
}

func linkNodeModulesEntries(wtNodeModules, poolDir string) error {
	if err := os.MkdirAll(wtNodeModules, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == ".vite" || name == ".cache" {
			continue
		}
		srcEntry := filepath.Join(poolDir, name)
		dstEntry := filepath.Join(wtNodeModules, name)
		if entry.IsDir() {
			if err := CreateJunction(dstEntry, srcEntry); err != nil {
				_ = cleanManagedDepPath(wtNodeModules, "entry-links")
				return err
			}
		} else {
			info, ierr := entry.Info()
			if ierr != nil {
				_ = cleanManagedDepPath(wtNodeModules, "entry-links")
				return ierr
			}
			if err := copyFile(srcEntry, dstEntry, info.Mode()); err != nil {
				_ = cleanManagedDepPath(wtNodeModules, "entry-links")
				return err
			}
		}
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
		// Only remove non-junction local files/caches (.vite, .cache, copied metadata) after verifying no junction.
		if err := os.RemoveAll(child); err != nil {
			return err
		}
	}
	return os.Remove(wtDepPath)
}

func copyDirSkippingCaches(src, dst string) error {
	return copyDirRecursive(src, dst, map[string]bool{})
}

// copyDirRecursive copies src into dst while materializing nested Windows junctions and symlinks
// (such as npm workspace links) inside the pool instead of creating links that escape back into mainRepo.
func copyDirRecursive(src, dst string, ancestors map[string]bool) error {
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
	for _, d := range entries {
		name := d.Name()
		srcPath := filepath.Join(src, name)
		dstPath := filepath.Join(dst, name)

		// Never copy mutable framework caches (.vite, .cache) into the immutable pool.
		if d.IsDir() && (name == ".vite" || name == ".cache") {
			continue
		}

		// Detect both POSIX symlinks and Windows NTFS junctions (which ReadDir reports as ModeIrregular).
		isSymlink := d.Type()&os.ModeSymlink != 0
		isJunc, _ := IsJunction(srcPath)
		if isSymlink || isJunc {
			var resolved string
			if isJunc {
				if jt, jerr := ReadJunctionTarget(srcPath); jerr == nil {
					resolved = jt
				}
			}
			if resolved == "" {
				if lt, lerr := os.Readlink(srcPath); lerr == nil {
					if filepath.IsAbs(lt) {
						resolved = lt
					} else {
						resolved = filepath.Join(filepath.Dir(srcPath), lt)
					}
				}
			}
			if resolved == "" {
				continue
			}
			fi, serr := os.Stat(resolved)
			if serr != nil {
				continue // skip dangling links cleanly
			}
			if fi.IsDir() {
				if err := copyDirRecursive(resolved, dstPath, nextAncestors); err != nil {
					return err
				}
			} else {
				if err := copyFile(resolved, dstPath, fi.Mode()); err != nil {
					return err
				}
			}
			continue
		}

		if d.IsDir() {
			if err := copyDirRecursive(srcPath, dstPath, nextAncestors); err != nil {
				return err
			}
			continue
		}

		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if err := copyFile(srcPath, dstPath, info.Mode()); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode.Perm())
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

func matchLockfile(root, depRel string, lockfiles []string) (string, string) {
	depLower := strings.ToLower(filepath.Base(depRel))
	depDir := filepath.Dir(filepath.FromSlash(depRel))

	// Prefer lockfile corresponding to dep type (e.g. node_modules -> package-lock.json/pnpm-lock.yaml/bun.lock, vendor -> composer.lock).
	var preferred []string
	var fallback []string
	for _, lf := range lockfiles {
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

	candidates := append(preferred, fallback...)
	for _, lf := range candidates {
		full := filepath.Join(root, filepath.FromSlash(lf))
		if h, err := hashFile(full); err == nil {
			return lf, h
		}
	}
	return "", ""
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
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
	case "composer.lock":
		return "composer install --no-interaction --prefer-dist"
	case "uv.lock":
		return "uv sync"
	}
	return ""
}

func runShellCommand(dir, cmdStr string) error {
	cmd := shell.Command(cmdStr)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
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

func saveManifest(worktreeRoot string, m *depsManifest) error {
	p := manifestPath(worktreeRoot)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o644)
}

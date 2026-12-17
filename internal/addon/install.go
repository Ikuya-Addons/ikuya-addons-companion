package addon

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Ikuya-Addons/ikuya-addons-companion/internal/brand"
)

// ErrDevInstall is returned when the addon folder is a junction or symlink (a
// developer's checkout). Such a folder is never written to.
var ErrDevInstall = errors.New("this is a development install; " + brand.Name + " will not change it")

// ErrNotOurs is returned when a folder given to Install is not named like the
// addon it is for. Nothing is read or written then.
var ErrNotOurs = errors.New("this folder is not an install of this addon")

// ErrBadArchive is returned when the release archive is not shaped like a
// WoWify release, or tries to write outside its own folder.
var ErrBadArchive = errors.New("the addon archive is not in the expected layout")

// ErrStagingInTheWay is returned when a folder next to the addon has the name
// of a staging folder but was not made by WoWify. It is never touched.
var ErrStagingInTheWay = errors.New("a folder next to the addon is in the way")

const (
	maxEntries    = 5000
	stagingMarker = ".wowify-staging"
	// doneSentinel is written into the old-files folder once every new entry is
	// in place: from then on its contents are a complete previous version that
	// must not be restored.
	doneSentinel = ".wowify-done"
)

// maxTotalBytes caps the decompressed size of an archive. A variable so tests
// can lower it.
var maxTotalBytes uint64 = 64 << 20

// InstallResult describes a finished install.
type InstallResult struct {
	// Version is the "## Version:" value of the installed WoWify.toc.
	Version string
	// NewFiles is true when at least one file did not exist before, so the game
	// needs a restart rather than /reload to index it. A fresh install is always
	// true.
	NewFiles bool
	// FullPlayerSkipped is true when the Full Player's folder is a development
	// copy: it was left alone and only WoWify was installed.
	FullPlayerSkipped bool
}

// moveEntry renames one entry. It is a variable so tests can inject failures.
var moveEntry = os.Rename

// removeEntry deletes one entry inside a staging folder. It is a variable so
// tests can inject failures.
var removeEntry = os.RemoveAll

type archiveFile struct {
	zf  *zip.File
	rel string // slash separated, relative to the WoWify folder
}

// runtimeDirs are the folders inside the addon's folder that the running
// companion writes: the link files and the cover files. The installer never
// reads, moves or deletes them, and skips entries of those names in an archive.
var runtimeDirs = []string{"linkdata", "art"}

func isRuntimeDir(name string) bool {
	for _, d := range runtimeDirs {
		if strings.EqualFold(name, d) {
			return true
		}
	}
	return false
}

// Install unpacks an archive holding only this package's folder into addonDir;
// InstallAddons installs the WoWify addon and the Full Player together. The runtime
// folders inside addonDir (see runtimeDirs) are never read, moved or deleted,
// and the archive's own entries for them are skipped. If anything fails after
// the first move, the previous files are put back. addonDir must be named
// p.Root, else ErrNotOurs and nothing is read or written.
func (p Package) Install(zipPath, addonDir string) (InstallResult, error) {
	return installTargets(p, []*target{{p: p, dir: addonDir}}, []string{zipPath})
}

// InstallAddons installs the WoWify addon into mainDir and the Full Player into
// fullDir as one part, from one archive holding both folders or from two, each
// holding one. The archives hold WoWify, and optionally the Full Player; a
// Full Player in them replaces the one in fullDir, and without one the folder in
// fullDir is left as it is. Every archive is checked completely before either
// folder is touched. The Full Player is swapped in first and WoWify second; if
// the second swap fails the first is put back, so the Full Player is never newer
// than the WoWify it needs. A Full Player folder that is a development copy is
// never written: WoWify is installed alone and InstallResult.FullPlayerSkipped
// says so. A development copy of WoWify installs nothing.
func InstallAddons(mainDir, fullDir string, zipPaths ...string) (InstallResult, error) {
	return installTargets(Main, []*target{
		{p: FullPlayer, dir: fullDir},
		{p: Main, dir: mainDir},
	}, zipPaths)
}

// target is one addon folder an install writes, with what the install knows
// about it. Targets are swapped in the order they are given.
type target struct {
	p    Package
	dir  string
	plan *archivePlan // nil when the archives hold none for this folder
	// newDir and oldDir are the staging folders next to dir.
	newDir, oldDir string
	existing       bool
	// keepOld is set when oldDir holds files the player must get back by hand.
	keepOld bool
}

// installTargets installs the archives into the targets, which are in swap
// order. The package required must be in every archive set and in targets; the
// other targets are optional. Every other protection is described on Install.
func installTargets(required Package, targets []*target, zipPaths []string) (InstallResult, error) {
	var packages []Package
	for _, t := range targets {
		if !t.p.hasRootName(t.dir) {
			return InstallResult{}, fmt.Errorf("%w: %q is not a %s folder", ErrNotOurs, t.dir, t.p.Root)
		}
		packages = append(packages, t.p)
	}
	plans := map[string]*archivePlan{}
	readers, err := planZips(zipPaths, packages, plans)
	defer func() {
		for _, zr := range readers {
			_ = zr.Close()
		}
	}()
	if err != nil {
		return InstallResult{}, err
	}
	if plans[required.Root] == nil {
		return InstallResult{}, fmt.Errorf("%w: no %s folder", ErrBadArchive, required.Root)
	}
	var versions []string
	for _, t := range targets {
		t.plan = plans[t.p.Root]
		if t.plan != nil {
			versions = append(versions, t.plan.version)
		}
	}
	// The folders of one release carry one version, so a mixed pair is refused.
	if len(versions) == 2 && (versions[0] == "" || versions[0] != versions[1]) {
		return InstallResult{}, fmt.Errorf("%w: the folders are not of one version", ErrBadArchive)
	}

	// Nothing below changes anything until every folder has been looked at.
	var active []*target
	var res InstallResult
	for _, t := range targets {
		if t.plan == nil {
			continue
		}
		parent := filepath.Dir(t.dir)
		if fi, err := os.Stat(parent); err != nil || !fi.IsDir() {
			return InstallResult{}, fmt.Errorf("the AddOns folder %q does not exist", parent)
		}
		if t.p.Inspect(t.dir).Dev {
			if t.p == required {
				return InstallResult{}, ErrDevInstall
			}
			res.FullPlayerSkipped = true
			continue
		}
		t.newDir, t.oldDir = t.dir+".new", t.dir+".old"
		if err := checkLeftovers(t); err != nil {
			return InstallResult{}, err
		}
		active = append(active, t)
	}
	for _, t := range active {
		if err := clearLeftovers(t.dir, t.newDir, t.oldDir); err != nil {
			return InstallResult{}, err
		}
	}
	defer func() {
		for _, t := range active {
			_ = removeStaging(t.newDir)
			if !t.keepOld {
				_ = removeStaging(t.oldDir)
			}
		}
	}()

	for _, t := range active {
		// Read after the leftovers were dealt with: an interrupted update's files may
		// just have been put back.
		_, statErr := os.Lstat(t.dir)
		t.existing = statErr == nil
		if err := unpack(t.newDir, t.plan.files, t.plan.dirs); err != nil {
			return InstallResult{}, err
		}
		res.NewFiles = res.NewFiles || !t.existing || hasNewFiles(t.dir, t.plan.files)
	}

	var done []*swap
	for _, t := range active {
		s, err := swapIn(t)
		if err != nil {
			return InstallResult{}, putBack(done, t, err)
		}
		done = append(done, s)
	}
	for _, s := range done {
		if err := s.finish(); err != nil {
			return InstallResult{}, putBack(done, nil, err)
		}
	}
	res.Version = required.Inspect(targetFor(targets, required).dir).Version
	return res, nil
}

// planZips opens every archive and adds what it holds to plans. The readers are
// returned even on error, and stay open: the plans read from them.
func planZips(zipPaths []string, packages []Package, plans map[string]*archivePlan) ([]*zip.ReadCloser, error) {
	var readers []*zip.ReadCloser
	for _, zp := range zipPaths {
		zr, err := zip.OpenReader(zp)
		if err != nil {
			return readers, fmt.Errorf("%w: %w", ErrBadArchive, err)
		}
		readers = append(readers, zr)
		if err := planArchive(zr.File, packages, plans); err != nil {
			return readers, err
		}
	}
	return readers, nil
}

func targetFor(targets []*target, p Package) *target {
	for _, t := range targets {
		if t.p == p {
			return t
		}
	}
	return nil
}

// checkLeftovers reads what is next to a target without changing anything: a
// staging folder that is not ours, or one holding a runtime folder, or a target
// that is not a folder, refuses the install.
func checkLeftovers(t *target) error {
	for _, d := range []string{t.newDir, t.oldDir} {
		ours, err := isOurs(d)
		if err != nil {
			return err
		}
		if ours {
			if err := refuseLinkdata(d); err != nil {
				return err
			}
		}
	}
	if fi, err := os.Lstat(t.dir); err == nil && !fi.IsDir() {
		return fmt.Errorf("%q is not a folder", t.dir)
	}
	return nil
}

// isOurs reports whether dir exists and is a staging folder this program made:
// it carries the marker, or it is completely empty (a crash between creating
// the folder and writing the marker). Any other path that exists yields
// ErrStagingInTheWay.
func isOurs(dir string) (present bool, err error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fi.IsDir() {
		if mi, merr := os.Lstat(filepath.Join(dir, stagingMarker)); merr == nil && mi.Mode().IsRegular() {
			return true, nil
		}
		if ents, rerr := os.ReadDir(dir); rerr == nil && len(ents) == 0 {
			return true, nil
		}
	}
	return false, fmt.Errorf("%w: %s", ErrStagingInTheWay, dir)
}

// refuseLinkdata returns an error wrapping ErrStagingInTheWay when dir holds an
// entry named like a runtime folder, which is never handled.
func refuseLinkdata(dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	for _, e := range ents {
		if isRuntimeDir(e.Name()) {
			return fmt.Errorf("%w: %s holds a %s folder", ErrStagingInTheWay, dir, e.Name())
		}
	}
	return nil
}

// removeStaging deletes a staging folder in an order that survives being
// interrupted: everything except the bookkeeping files, then the sentinel, then
// the marker, then the folder. The marker therefore outlives every entry, so a
// half-removed folder is still recognised as ours. It returns the first error.
func removeStaging(dir string) error {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if n == stagingMarker || n == doneSentinel {
			continue
		}
		if isRuntimeDir(n) {
			return fmt.Errorf("%w: %s holds a %s folder", ErrStagingInTheWay, dir, n)
		}
		if err := removeEntry(filepath.Join(dir, n)); err != nil {
			return err
		}
	}
	for _, n := range []string{doneSentinel, stagingMarker} {
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return os.Remove(dir)
}

// clearLeftovers removes staging folders that an earlier run made. Nothing is
// changed unless both are ours and neither holds a runtime folder. Files an
// earlier interrupted update left in oldDir are put back into addonDir first;
// an oldDir marked as finished is a complete previous version and is just removed.
func clearLeftovers(addonDir, newDir, oldDir string) error {
	newOurs, err := isOurs(newDir)
	if err != nil {
		return err
	}
	oldOurs, err := isOurs(oldDir)
	if err != nil {
		return err
	}
	for dir, ours := range map[string]bool{newDir: newOurs, oldDir: oldOurs} {
		if ours {
			if err := refuseLinkdata(dir); err != nil {
				return err
			}
		}
	}
	if oldOurs && !pathExists(filepath.Join(oldDir, doneSentinel)) {
		if err := restoreLeftover(addonDir, oldDir); err != nil {
			return err
		}
	}
	if newOurs {
		if err := removeStaging(newDir); err != nil {
			return fmt.Errorf("clearing %s: %w", newDir, err)
		}
	}
	if oldOurs {
		if err := removeStaging(oldDir); err != nil {
			return fmt.Errorf("clearing %s: %w", oldDir, err)
		}
	}
	return nil
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// restoreLeftover moves what an interrupted update left in oldDir back into
// addonDir, except names addonDir already has. oldDir is left in place.
func restoreLeftover(addonDir, oldDir string) error {
	names, err := topLevel(oldDir, true)
	if err != nil {
		return fmt.Errorf("reading %s: %w", oldDir, err)
	}
	if len(names) == 0 {
		return nil
	}
	if fi, err := os.Lstat(addonDir); errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(addonDir, 0o755); err != nil {
			return fmt.Errorf("restoring from %s: %w", oldDir, err)
		}
	} else if err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("%q is not a folder", addonDir)
	}
	for _, n := range names {
		dst := filepath.Join(addonDir, n)
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if err := moveEntry(filepath.Join(oldDir, n), dst); err != nil {
			return fmt.Errorf("an earlier update left your previous files in %s and they could not be put back: %w", oldDir, err)
		}
	}
	return nil
}

// markStaging makes dir recognisable as a staging folder this program created.
func markStaging(dir string) error { return writeEmpty(dir, stagingMarker) }

// writeEmpty creates an empty file called name in dir; it must not exist yet.
func writeEmpty(dir, name string) error {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// planArchive validates every entry of one archive and adds, per addon folder it
// holds, the files and directories to unpack (relative to that folder) to plans.
// Only the top-level folders of packages are allowed, each needs its manifest,
// and a folder already in plans (from another archive) is refused.
func planArchive(entries []*zip.File, packages []Package, plans map[string]*archivePlan) error {
	if len(entries) > maxEntries {
		return fmt.Errorf("%w: too many entries", ErrBadArchive)
	}
	here := map[string]*archivePlan{}
	for _, f := range entries {
		name := f.Name
		if name == "" || strings.ContainsAny(name, "\\:") || strings.HasPrefix(name, "/") {
			return fmt.Errorf("%w: bad entry name %q", ErrBadArchive, name)
		}
		isDir := strings.HasSuffix(name, "/")
		parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
		for _, part := range parts {
			if part == "" || part == "." || part == ".." || badWindowsName(part) {
				return fmt.Errorf("%w: bad entry name %q", ErrBadArchive, name)
			}
		}
		i := slices.IndexFunc(packages, func(p Package) bool { return p.Root == parts[0] })
		if i < 0 {
			return fmt.Errorf("%w: unexpected top-level entry %q", ErrBadArchive, parts[0])
		}
		p := packages[i]
		if f.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: link entry %q", ErrBadArchive, name)
		}
		if len(parts) == 2 && (strings.EqualFold(parts[1], stagingMarker) || strings.EqualFold(parts[1], doneSentinel)) {
			return fmt.Errorf("%w: bad entry name %q", ErrBadArchive, name)
		}
		if len(parts) == 1 && !isDir {
			return fmt.Errorf("%w: %q is not a folder", ErrBadArchive, name)
		}
		plan := here[p.Root]
		if plan == nil {
			plan = &archivePlan{}
			here[p.Root] = plan
		}
		if len(parts) == 1 || isRuntimeDir(parts[1]) {
			continue
		}
		rel := strings.Join(parts[1:], "/")
		if isDir {
			plan.dirs = append(plan.dirs, rel)
			continue
		}
		plan.total += f.UncompressedSize64
		if plan.total > maxTotalBytes {
			return fmt.Errorf("%w: too large", ErrBadArchive)
		}
		if rel == p.TOC {
			plan.hasTOC = true
			plan.version = tocVersionOf(f)
		}
		plan.files = append(plan.files, archiveFile{zf: f, rel: rel})
	}
	for _, p := range packages {
		plan := here[p.Root]
		if plan == nil {
			continue
		}
		if !plan.hasTOC {
			return fmt.Errorf("%w: no %s", ErrBadArchive, p.TOC)
		}
		if plans[p.Root] != nil {
			return fmt.Errorf("%w: %s is in more than one archive", ErrBadArchive, p.Root)
		}
		plans[p.Root] = plan
	}
	return nil
}

// archivePlan is what one folder of the archives holds, checked: the files and
// folders to unpack, relative to the folder, and the manifest's version.
type archivePlan struct {
	files   []archiveFile
	dirs    []string
	total   uint64
	hasTOC  bool
	version string
}

// maxTOCBytes is how much of a manifest is read to find its version.
const maxTOCBytes = 64 << 10

// tocVersionOf reads the "## Version:" value of an archived manifest; "" when
// it has none or cannot be read.
func tocVersionOf(f *zip.File) string {
	rc, err := f.Open()
	if err != nil {
		return ""
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxTOCBytes))
	if err != nil {
		return ""
	}
	return tocVersion(data)
}

// badWindowsName reports names Windows cannot store as written: reserved
// device names (with or without an extension) and names ending in a dot or space.
func badWindowsName(p string) bool {
	if strings.HasSuffix(p, ".") || strings.HasSuffix(p, " ") {
		return true
	}
	stem := strings.ToUpper(strings.TrimRight(strings.SplitN(p, ".", 2)[0], " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9'
}

// unpack writes the planned entries under dir, which must not exist yet. The
// real decompressed size is enforced, not just the declared one.
func unpack(dir string, files []archiveFile, dirs []string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	if err := markStaging(dir); err != nil {
		return err
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(dir, filepath.FromSlash(d)), 0o755); err != nil {
			return err
		}
	}
	budget := int64(maxTotalBytes)
	for _, f := range files {
		dst := filepath.Join(dir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		n, err := extract(f.zf, dst, budget)
		if err != nil {
			return err
		}
		budget -= n
	}
	return nil
}

func extract(zf *zip.File, dst string, budget int64) (int64, error) {
	rc, err := zf.Open()
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrBadArchive, err)
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, io.LimitReader(rc, budget+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, err
	}
	if n > budget {
		return 0, fmt.Errorf("%w: too large", ErrBadArchive)
	}
	return n, nil
}

// hasNewFiles reports whether any planned file is absent from the installed
// folder (compared case-insensitively, runtime folders excluded).
func hasNewFiles(addonDir string, files []archiveFile) bool {
	old := map[string]bool{}
	_ = filepath.WalkDir(addonDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(addonDir, p)
		if rerr != nil || rel == "." {
			return nil
		}
		if isRuntimeDir(strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			old[strings.ToLower(filepath.ToSlash(rel))] = true
		}
		return nil
	})
	for _, f := range files {
		if !old[strings.ToLower(f.rel)] {
			return true
		}
	}
	return false
}

// topLevel lists the names directly inside dir, excluding runtime folders and, when
// skipMarker is set, the staging marker and the finished sentinel.
func topLevel(dir string, skipMarker bool) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if isRuntimeDir(e.Name()) || (skipMarker && (e.Name() == stagingMarker || e.Name() == doneSentinel)) {
			continue
		}
		names = append(names, e.Name())
	}
	return names, nil
}

// swap is one folder's finished swap, which can still be taken back until every
// folder of the install is in place.
type swap struct {
	t                  *target
	fresh              bool // the folder did not exist before
	movedOld, movedNew []string
	finished           bool // the done sentinel is written
}

// swapIn puts the target's unpacked files in place. On failure it has put the
// folder back as it was (t.keepOld says when that failed too) and returns nil.
func swapIn(t *target) (*swap, error) {
	if t.existing {
		return swapExisting(t)
	}
	return installFresh(t)
}

// undo takes the swap back: what was added is removed and the previous entries
// are moved back. It returns every error met, and keeps going after one.
func (s *swap) undo() error {
	var errs []error
	if s.finished {
		// Without the sentinel the files in oldDir count as an interrupted swap's.
		if err := os.Remove(filepath.Join(s.t.oldDir, doneSentinel)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if s.fresh {
		if err := os.RemoveAll(s.t.dir); err != nil {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	}
	for _, name := range slices.Backward(s.movedNew) {
		if err := os.RemoveAll(filepath.Join(s.t.dir, name)); err != nil {
			errs = append(errs, err)
		}
	}
	for _, name := range slices.Backward(s.movedOld) {
		if err := moveEntry(filepath.Join(s.t.oldDir, name), filepath.Join(s.t.dir, name)); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// failed undoes a swap that stopped half way and returns the error to report.
func (s *swap) failed(cause error) error {
	if err := s.undo(); err != nil {
		s.t.keepOld = !s.fresh
		if s.fresh {
			return fmt.Errorf("%w (removing what was added to %s also failed: %w)", cause, s.t.dir, err)
		}
		return fmt.Errorf("%w (restoring the previous files also failed, they are kept in %s: %w)",
			cause, s.t.oldDir, err)
	}
	return cause
}

// finish says that everything is in place: what is in oldDir is now a complete
// previous version. It is said before oldDir is removed, so an interrupted
// removal cannot be mistaken for an interrupted swap.
func (s *swap) finish() error {
	if s.fresh {
		return nil
	}
	if err := writeEmpty(s.t.oldDir, doneSentinel); err != nil {
		return err
	}
	s.finished = true
	return nil
}

// putBack takes the finished swaps back, newest first, after a later swap (the
// folder failed) or a sign-off failed. When something cannot be put back the
// error says which folder is in which state. failed may be nil.
func putBack(done []*swap, failed *target, cause error) error {
	var states []string
	for _, s := range slices.Backward(done) {
		err := s.undo()
		switch {
		case err == nil:
		case s.fresh:
			states = append(states, fmt.Sprintf("%s was added and could not be removed: %v", s.t.p.Root, err))
		default:
			s.t.keepOld = true
			states = append(states, fmt.Sprintf("%s is the new version and its previous files are kept in %s: %v", s.t.p.Root, s.t.oldDir, err))
		}
	}
	if len(states) == 0 {
		return cause
	}
	if failed != nil && !failed.keepOld {
		states = append(states, failed.p.Root+" was left as it was")
	}
	return fmt.Errorf("%w (%s)", cause, strings.Join(states, "; "))
}

// swapExisting moves the current entries (except runtime folders) into oldDir and the
// new ones into the folder. On failure it restores the old entries.
func swapExisting(t *target) (*swap, error) {
	oldNames, err := topLevel(t.dir, false)
	if err != nil {
		return nil, err
	}
	newNames, err := topLevel(t.newDir, true)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(t.oldDir, 0o755); err != nil {
		return nil, err
	}
	if err := markStaging(t.oldDir); err != nil {
		_ = removeStaging(t.oldDir)
		return nil, err
	}
	s := &swap{t: t}
	for _, n := range oldNames {
		if err := moveEntry(filepath.Join(t.dir, n), filepath.Join(t.oldDir, n)); err != nil {
			return nil, s.failed(err)
		}
		s.movedOld = append(s.movedOld, n)
	}
	for _, n := range newNames {
		if err := moveEntry(filepath.Join(t.newDir, n), filepath.Join(t.dir, n)); err != nil {
			return nil, s.failed(err)
		}
		s.movedNew = append(s.movedNew, n)
	}
	return s, nil
}

// installFresh creates the folder and moves the unpacked entries in. On failure
// everything added, including the folder, is removed.
func installFresh(t *target) (*swap, error) {
	names, err := topLevel(t.newDir, true)
	if err != nil {
		return nil, err
	}
	if err := os.Mkdir(t.dir, 0o755); err != nil {
		return nil, err
	}
	s := &swap{t: t, fresh: true}
	for _, n := range names {
		if err := moveEntry(filepath.Join(t.newDir, n), filepath.Join(t.dir, n)); err != nil {
			return nil, s.failed(err)
		}
	}
	return s, nil
}

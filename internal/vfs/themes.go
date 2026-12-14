package vfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	dbstate "github.com/Ari-03-inc/shokolo/internal/state"
	"github.com/Ari-03-inc/shokolo/internal/topology"
)

// Theme sync is opt-in. Copies have independent inodes so editing a VFS
// theme can never modify the original. Write-back only adds new files.
func (r *Reconciler) ThemeSyncEnabled() bool { return r.config.ThemeSync }

const (
	themeStateVersion = 1
	themeStateKey     = "themes"

	vfsThemeFolder = "theme-music"
	maxThemeBytes  = 256 << 20
)

// themeAudioExtensions are the audio types Silo accepts as themes.
var themeAudioExtensions = map[string]struct{}{
	".mp3": {}, ".m4a": {}, ".m4b": {}, ".flac": {}, ".ogg": {}, ".opus": {}, ".wav": {}, ".aac": {},
}

// sourceThemeFolders are the folder names theme songs are commonly kept in,
// most preferred first. New themes written back go into the first one that
// exists, or theme-music.
var sourceThemeFolders = []string{"theme-music", "theme-songs", "themesongs", "theme songs", "theme music", "themes"}

// numberedTheme matches theme1.mp3, theme-2.mp3 and theme (3).mp3, which Silo
// only reads from a theme-music folder.
var numberedTheme = regexp.MustCompile(`(?i)^theme[ ._-]*\(?\d{1,3}\)?$`)

type themeRecord struct {
	VFSDir         string `json:"vfs_dir"`
	SourcePath     string `json:"source_path"`
	Origin         string `json:"origin"` // "source" or "vfs"
	SourceSize     int64  `json:"source_size"`
	SourceModified int64  `json:"source_modified"`
	VFSSize        int64  `json:"vfs_size"`
	VFSModified    int64  `json:"vfs_modified"`
}

type themeState struct {
	Version int                    `json:"version"`
	Pairs   []topology.ThemePair   `json:"pairs"`
	Files   map[string]themeRecord `json:"files"`
	// Seen is each pair's VFS folder signature when it was last synced, so
	// SyncChangedThemes can skip folders nothing was written into since.
	Seen map[string]string `json:"seen,omitempty"`
}

// vfsFolderSignature changes when a file is added to, removed from or renamed
// in a VFS show or season folder or its theme-music folder, which is how a
// theme written into the VFS shows. It is "" for a folder that does not exist.
func vfsFolderSignature(dir string) string {
	info, err := os.Stat(dir)
	if err != nil {
		return ""
	}
	signature := strconv.FormatInt(info.ModTime().UnixNano(), 10)
	if themes, err := os.Stat(filepath.Join(dir, vfsThemeFolder)); err == nil {
		signature += "/" + strconv.FormatInt(themes.ModTime().UnixNano(), 10)
	}
	return signature
}

// ThemeResult summarises one theme sync.
type ThemeResult struct {
	Linked      int       `json:"linked"`
	WrittenBack int       `json:"written_back"`
	Removed     int       `json:"removed"`
	Failures    []Failure `json:"failures,omitempty"`
}

// SyncThemes syncs the theme songs of the pairs saved by the last reconcile.
func (r *Reconciler) SyncThemes(ctx context.Context) (ThemeResult, error) {
	var result ThemeResult
	if _, err := os.Lstat(r.config.Root); os.IsNotExist(err) {
		return result, nil
	}
	err := r.WithExclusive(ctx, func(locked *Reconciler) error {
		var err error
		result, err = locked.SyncThemesLocked(ctx, nil)
		return err
	})
	return result, err
}

// SyncThemesLocked syncs theme songs while the caller holds WithExclusive.
// With sync enabled, non-nil pairs replace the saved pairs. With sync off,
// only recorded hardlinks are detached.
func (r *Reconciler) SyncThemesLocked(ctx context.Context, pairs *[]topology.ThemePair) (ThemeResult, error) {
	return r.SyncThemesLockedIn(ctx, pairs, nil)
}

// SyncThemesLockedIn is SyncThemesLocked limited to the pairs whose VFS
// folder is in only, such as the show and season folders whose links just
// changed. Every pair is still saved, and themes of pairs that are gone are
// still removed. Reading the media folder of every show costs too much on a
// slow share for each small update; a nil only syncs every pair.
func (r *Reconciler) SyncThemesLockedIn(ctx context.Context, pairs *[]topology.ThemePair, only map[string]bool) (ThemeResult, error) {
	return r.syncThemes(ctx, pairs, only)
}

// A separate lock serializes theme writers across processes. Periodic copies
// never acquire the reconcile lock.
func (r *Reconciler) syncThemes(ctx context.Context, pairs *[]topology.ThemePair, only map[string]bool) (ThemeResult, error) {
	var result ThemeResult
	select {
	case r.themes <- struct{}{}:
		defer func() { <-r.themes }()
	case <-ctx.Done():
		return result, ctx.Err()
	}
	unlock, err := acquireLock(ctx, filepath.Join(r.config.StateDir, "themes.lock"))
	if err != nil {
		return result, err
	}
	defer unlock()
	state, err := r.readThemeState()
	if err != nil {
		return result, err
	}
	if !r.config.ThemeSync {
		// Only inspect saved paths. Never discover, remove or write back
		// themes while sync is disabled.
		var changed []string
		for key, record := range state.Files {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			path, err := r.detachRecordedTheme(key, record)
			if err != nil && !os.IsNotExist(err) {
				result.Failures = append(result.Failures, Failure{LogicalPath: key, TargetPath: record.SourcePath, Reason: err.Error()})
			}
			if path != "" {
				r.recordTheme(state, key, record.VFSDir, record.SourcePath, record.Origin, path)
				result.Linked++
				changed = append(changed, path)
			}
		}
		if len(changed) == 0 {
			return result, nil
		}
		return result, r.saveThemes(ctx, state, changed)
	}
	if pairs != nil {
		state.Pairs = append([]topology.ThemePair(nil), (*pairs)...)
	}
	current := make(map[string]struct{}, len(state.Pairs))
	var changed []string
	resolver := newTargetValidator(r.config.AllowedSourceRoots)
	for _, pair := range state.Pairs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		current[pair.VFSDir] = struct{}{}
		if only != nil && !only[pair.VFSDir] {
			continue
		}
		changed = append(changed, r.syncThemePair(pair, state, &result, resolver)...)
		r.markSeen(state, pair)
	}
	for dir := range state.Seen {
		if _, kept := current[dir]; !kept {
			delete(state.Seen, dir)
		}
	}
	// A pair can disappear when a show folder is renamed. Themes this plugin
	// placed there go with it; files written into the VFS stay.
	for key, record := range state.Files {
		if _, kept := current[record.VFSDir]; kept {
			continue
		}
		delete(state.Files, key)
		if record.Origin != "source" {
			continue
		}
		vfsPath, err := r.existingParentPath(key)
		if err != nil {
			continue
		}
		if info, err := os.Lstat(vfsPath); err == nil && info.Mode().IsRegular() && sameStat(info, record.VFSSize, record.VFSModified) {
			if os.Remove(vfsPath) == nil {
				result.Removed++
				changed = append(changed, vfsPath)
			}
		}
	}
	return result, r.saveThemes(ctx, state, changed)
}

// Replace only a regular VFS file that still shares its source's inode.
func (r *Reconciler) detachRecordedTheme(key string, record themeRecord) (string, error) {
	path, err := r.existingParentPath(key)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", err
	}
	source, err := os.Lstat(record.SourcePath)
	if err != nil || !os.SameFile(info, source) {
		return "", err
	}
	// Read the bytes from the VFS, even if the saved media root has changed.
	if err := copyTheme(path, path, true); err != nil {
		return "", err
	}
	return path, nil
}

func (r *Reconciler) saveThemes(ctx context.Context, state *themeState, changed []string) error {
	return r.store.Update(context.WithoutCancel(ctx), func(tx *dbstate.Tx) error {
		if err := tx.Put(themeStateKey, state); err != nil {
			return err
		}
		return appendJournal(tx, changed)
	})
}

func (r *Reconciler) markSeen(state *themeState, pair topology.ThemePair) {
	vfsDir, err := r.existingParentPath(pair.VFSDir)
	if err != nil {
		return
	}
	if state.Seen == nil {
		state.Seen = make(map[string]string)
	}
	state.Seen[pair.VFSDir] = vfsFolderSignature(vfsDir)
}

// SyncChangedThemes syncs only the pairs whose VFS folder changed since they
// were last synced, such as one a theme was written into. It is for polls:
// a full sync reads every show's media folder, which on a slow share takes
// minutes, while this checks two folder times per pair. Themes added in a
// media folder are picked up by the next full sync, after a reconcile.
func (r *Reconciler) SyncChangedThemes(ctx context.Context) (ThemeResult, error) {
	var result ThemeResult
	if _, err := os.Lstat(r.config.Root); os.IsNotExist(err) {
		return result, nil
	}
	if !r.config.ThemeSync {
		return result, nil
	}
	// The SQLite read snapshots pairs and signatures together. Scan directories
	// without either lock and re-read current pairs under the theme lock before copying.
	state, err := r.readThemeState()
	if err != nil {
		return result, err
	}
	only := make(map[string]bool)
	for _, pair := range state.Pairs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		dir, err := r.logicalPath(pair.VFSDir)
		if err != nil {
			return result, err
		}
		if seen, ok := state.Seen[pair.VFSDir]; !ok || seen != vfsFolderSignature(dir) {
			only[pair.VFSDir] = true
		}
	}
	if len(only) == 0 {
		return result, nil
	}
	return r.syncThemes(ctx, nil, only)
}

func (r *Reconciler) syncThemePair(pair topology.ThemePair, state *themeState, result *ThemeResult, resolver *targetValidator) []string {
	fail := func(key, target string, err error) {
		result.Failures = append(result.Failures, Failure{LogicalPath: key, TargetPath: target, Reason: err.Error()})
	}
	vfsDir, err := r.existingParentPath(pair.VFSDir)
	if err != nil || checkDirectory(vfsDir) != nil {
		return nil // the VFS folder does not exist yet
	}
	sourceDir, err := r.themeSourceDir(pair.SourceDir, resolver)
	if err != nil {
		fail(pair.VFSDir, pair.SourceDir, err)
		return nil
	}
	if info, err := os.Stat(sourceDir); err != nil || !info.IsDir() {
		return nil // offline or moved: leave everything as it is
	}
	sources, duplicates, err := sourceThemes(sourceDir)
	if err != nil {
		fail(pair.VFSDir, sourceDir, err)
		return nil
	}
	for _, duplicate := range duplicates {
		fail(path.Join(pair.VFSDir, duplicate.name), duplicate.path, errors.New("another theme with the same name is already shared"))
	}
	inVFS := vfsThemes(vfsDir)

	var changed []string
	for _, name := range sortedKeys(sources) {
		sourcePath := sources[name]
		key := path.Join(pair.VFSDir, name)
		vfsPath := filepath.Join(vfsDir, filepath.FromSlash(name))
		sourceInfo, err := os.Lstat(sourcePath)
		if err != nil || !sourceInfo.Mode().IsRegular() {
			continue
		}
		record, recorded := state.Files[key]
		vfsInfo, present := inVFS[name]
		delete(inVFS, name)
		switch {
		case present && os.SameFile(sourceInfo, vfsInfo):
			// Detach hardlinks left by older versions.
			if err := r.placeTheme(sourcePath, vfsDir, name, true); err != nil {
				fail(key, sourcePath, err)
				continue
			}
			r.recordTheme(state, key, pair.VFSDir, sourcePath, "source", vfsPath)
			result.Linked++
			changed = append(changed, vfsPath)
		case !present:
			if err := r.placeTheme(sourcePath, vfsDir, name, false); err != nil {
				fail(key, sourcePath, err)
				continue
			}
			origin := "source"
			if recorded {
				origin = record.Origin
			}
			r.recordTheme(state, key, pair.VFSDir, sourcePath, origin, vfsPath)
			result.Linked++
			changed = append(changed, vfsPath)
		case recorded && sameStat(sourceInfo, record.SourceSize, record.SourceModified) && sameStat(vfsInfo, record.VFSSize, record.VFSModified):
			// In sync.
		case recorded && sameStat(vfsInfo, record.VFSSize, record.VFSModified):
			// Replaced in the media folder: replace the VFS copy.
			if err := r.placeTheme(sourcePath, vfsDir, name, true); err != nil {
				fail(key, sourcePath, err)
				continue
			}
			r.recordTheme(state, key, pair.VFSDir, sourcePath, record.Origin, vfsPath)
			result.Linked++
			changed = append(changed, vfsPath)
		default:
			if !sameContent(sourcePath, vfsPath) {
				fail(key, sourcePath, errors.New("the VFS folder has a different theme with the same name"))
				continue
			}
			origin := "source"
			if recorded {
				origin = record.Origin
			}
			r.recordTheme(state, key, pair.VFSDir, sourcePath, origin, vfsPath)
		}
	}

	for _, name := range sortedKeys(inVFS) {
		vfsInfo := inVFS[name]
		key := path.Join(pair.VFSDir, name)
		vfsPath := filepath.Join(vfsDir, filepath.FromSlash(name))
		if record, recorded := state.Files[key]; recorded {
			// Removed from the media folder, which is reachable: remove the copy,
			// unless the VFS file changed since, which makes it new.
			delete(state.Files, key)
			if sameStat(vfsInfo, record.VFSSize, record.VFSModified) {
				if err := os.Remove(vfsPath); err != nil {
					fail(key, vfsPath, err)
					continue
				}
				result.Removed++
				changed = append(changed, vfsPath)
				continue
			}
		}
		if !r.config.ThemeWriteBack {
			continue
		}
		destination, err := writeBackPath(sourceDir, name)
		if err != nil {
			fail(key, sourceDir, err)
			continue
		}
		if _, err := os.Lstat(destination); err == nil {
			if !sameContent(vfsPath, destination) {
				fail(key, destination, errors.New("the media folder has a different theme with the same name"))
				continue
			}
		} else if err := copyTheme(vfsPath, destination, false); err != nil {
			fail(key, destination, err)
			continue
		} else {
			result.WrittenBack++
		}
		r.recordTheme(state, key, pair.VFSDir, destination, "vfs", vfsPath)
	}
	return changed
}

// themeSourceDir confines a theme folder to the allowed source roots, also
// after resolving symlinks.
func (r *Reconciler) themeSourceDir(dir string, resolver *targetValidator) (string, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return "", ErrOutsideRoot
	}
	for _, root := range r.config.AllowedSourceRoots {
		if !strictUnder(dir, root) {
			continue
		}
		resolved, ok := resolver.evalSymlinks(dir)
		if !ok {
			return dir, nil // missing: the caller skips it
		}
		resolvedRoot, ok := resolver.evalSymlinks(root)
		if !ok {
			resolvedRoot = root
		}
		if !strictUnder(resolved, resolvedRoot) {
			return "", ErrOutsideRoot
		}
		return dir, nil
	}
	return "", ErrOutsideRoot
}

type duplicateTheme struct{ name, path string }

// sourceThemes lists a media folder's themes by the name they get in the VFS
// folder: theme.<ext> stays at the top and everything else goes in theme-music.
func sourceThemes(dir string) (map[string]string, []duplicateTheme, error) {
	themes := make(map[string]string)
	var duplicates []duplicateTheme
	add := func(name, filePath string) {
		if _, taken := themes[name]; taken {
			duplicates = append(duplicates, duplicateTheme{name, filePath})
			return
		}
		themes[name] = filePath
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	folders := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if entry.IsDir() {
			folders[strings.ToLower(name)] = name
			continue
		}
		if !entry.Type().IsRegular() || !isThemeAudio(name) {
			continue
		}
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		switch {
		case strings.EqualFold(stem, "theme"):
			add("theme"+strings.ToLower(filepath.Ext(name)), filepath.Join(dir, name))
		case numberedTheme.MatchString(stem):
			add(vfsThemeFolder+"/"+name, filepath.Join(dir, name))
		}
	}
	for _, folder := range sourceThemeFolders {
		actual, ok := folders[folder]
		if !ok {
			continue
		}
		inside, err := os.ReadDir(filepath.Join(dir, actual))
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range inside {
			name := entry.Name()
			if strings.HasPrefix(name, ".") || !entry.Type().IsRegular() || !isThemeAudio(name) {
				continue
			}
			add(vfsThemeFolder+"/"+name, filepath.Join(dir, actual, name))
		}
	}
	return themes, duplicates, nil
}

// vfsThemes lists the theme files in a VFS folder where Silo reads them.
func vfsThemes(dir string) map[string]fs.FileInfo {
	themes := make(map[string]fs.FileInfo)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return themes
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		if entry.IsDir() && strings.EqualFold(name, vfsThemeFolder) {
			inside, err := os.ReadDir(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			for _, file := range inside {
				if strings.HasPrefix(file.Name(), ".") || !file.Type().IsRegular() || !isThemeAudio(file.Name()) {
					continue
				}
				if info, err := file.Info(); err == nil {
					themes[vfsThemeFolder+"/"+file.Name()] = info
				}
			}
			continue
		}
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		if entry.Type().IsRegular() && isThemeAudio(name) && strings.EqualFold(stem, "theme") {
			if info, err := entry.Info(); err == nil {
				themes["theme"+strings.ToLower(filepath.Ext(name))] = info
			}
		}
	}
	return themes
}

func isThemeAudio(name string) bool {
	_, ok := themeAudioExtensions[strings.ToLower(filepath.Ext(name))]
	return ok
}

// writeBackPath is where a theme written into the VFS goes in the media
// folder, following the folder the media already uses.
func writeBackPath(sourceDir, name string) (string, error) {
	if !strings.Contains(name, "/") {
		return filepath.Join(sourceDir, name), nil
	}
	file := path.Base(name)
	entries, _ := os.ReadDir(sourceDir)
	existing := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() {
			existing[strings.ToLower(entry.Name())] = entry.Name()
		}
	}
	for _, folder := range sourceThemeFolders {
		if actual, ok := existing[folder]; ok {
			return filepath.Join(sourceDir, actual, file), nil
		}
	}
	folder := filepath.Join(sourceDir, vfsThemeFolder)
	if err := os.Mkdir(folder, 0o777); err != nil && !os.IsExist(err) {
		return "", fmt.Errorf("vfs: create theme folder: %w", err)
	}
	if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
		return "", fmt.Errorf("vfs: %s is not a folder", folder)
	}
	return filepath.Join(folder, file), nil
}

// placeTheme puts a media-folder theme into the VFS folder.
func (r *Reconciler) placeTheme(sourcePath, vfsDir, name string, replace bool) error {
	destination := filepath.Join(vfsDir, filepath.FromSlash(name))
	if err := ensureParents(r.config.Root, filepath.Dir(destination)); err != nil {
		return err
	}
	return copyTheme(sourcePath, destination, replace)
}

// copyTheme always copies the bytes before publishing the temporary file.
func copyTheme(source, destination string, replace bool) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("vfs: theme is not a regular file")
	}
	if info.Size() > maxThemeBytes {
		return errors.New("vfs: theme file is too large")
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	return installCopy(destination, in, maxThemeBytes, replace)
}

func (r *Reconciler) recordTheme(state *themeState, key, vfsDir, sourcePath, origin, vfsPath string) {
	record := themeRecord{VFSDir: vfsDir, SourcePath: sourcePath, Origin: origin}
	if info, err := os.Lstat(sourcePath); err == nil {
		record.SourceSize, record.SourceModified = info.Size(), info.ModTime().UnixNano()
	}
	if info, err := os.Lstat(vfsPath); err == nil {
		record.VFSSize, record.VFSModified = info.Size(), info.ModTime().UnixNano()
	}
	state.Files[key] = record
}

func sameStat(info fs.FileInfo, size, modified int64) bool {
	return info.Size() == size && info.ModTime().UnixNano() == modified
}

// sameContent reports whether two files hold the same bytes.
func sameContent(a, b string) bool {
	aInfo, aErr := os.Stat(a)
	bInfo, bErr := os.Stat(b)
	if aErr != nil || bErr != nil || aInfo.Size() != bInfo.Size() {
		return false
	}
	if os.SameFile(aInfo, bInfo) {
		return true
	}
	aSum, aErr := fileHash(a)
	bSum, bErr := fileHash(b)
	return aErr == nil && bErr == nil && aSum == bSum
}

func fileHash(file string) (string, error) {
	in, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer in.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, io.LimitReader(in, maxThemeBytes+1)); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (r *Reconciler) readThemeState() (*themeState, error) {
	var saved themeState
	found, err := r.store.Get(themeStateKey, &saved)
	if err != nil {
		return nil, fmt.Errorf("vfs: read theme state: %w", err)
	}
	if !found {
		return &themeState{Version: themeStateVersion, Files: make(map[string]themeRecord)}, nil
	}
	if saved.Version != themeStateVersion || saved.Files == nil {
		return nil, errors.New("vfs: invalid theme state")
	}
	pairs := make(map[string]bool, len(saved.Pairs))
	for _, pair := range saved.Pairs {
		if _, err := r.logicalPath(pair.VFSDir); err != nil || !filepath.IsAbs(pair.SourceDir) {
			return nil, errors.New("vfs: invalid theme pair")
		}
		pairs[pair.VFSDir] = true
	}
	for key, record := range saved.Files {
		if !pairs[record.VFSDir] || path.Clean(key) != key || !strings.HasPrefix(key, record.VFSDir+"/") || !filepath.IsAbs(record.SourcePath) || (record.Origin != "source" && record.Origin != "vfs") {
			return nil, fmt.Errorf("vfs: invalid theme record for %q", key)
		}
	}
	return &saved, nil
}

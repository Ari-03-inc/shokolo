package vfs

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Ari-03-inc/shokolo/internal/topology"
)

const sidecarPrefix = "sidecar:"

func IsSidecarKey(key string) bool { return strings.HasPrefix(key, sidecarPrefix) }

func IsSidecar(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ass", ".ssa", ".srt", ".vtt", ".sup", ".sub", ".idx", ".mks",
		".mka", ".flac", ".ac3", ".eac3", ".dts", ".aac", ".opus", ".ogg", ".wav":
		return true
	}
	return false
}

func stem(path string) string { return strings.TrimSuffix(path, filepath.Ext(path)) }

// Keep sidecars out of the topology. The manifest key follows the video's
// stable identity through a rename, while its suffix identifies the track.
func (v *targetValidator) sidecars(plan topology.Plan, desired, previous map[string]ManifestItem, retained map[string]bool) []Failure {
	var failures []Failure
	paths := make(map[string]bool)
	for _, link := range desired {
		paths[link.LogicalPath] = true
	}
	unavailable := make(map[string]bool)
	for _, entry := range plan.Entries {
		switch entry.Kind {
		case topology.KindEpisode, topology.KindMovie, topology.KindMovieExtra:
		default:
			continue
		}
		video, ok := desired[entry.StableKey]
		if !ok {
			continue
		}
		dir := filepath.Dir(video.TargetPath)
		if retained[entry.StableKey] {
			unavailable[entry.StableKey] = true
			continue
		}
		v.list(dir)
		if _, ok := v.evalSymlinks(dir); !ok || v.listed[dir] == nil {
			if previous[entry.StableKey] == video {
				unavailable[entry.StableKey] = true
			}
			continue
		}
		prefix := stem(filepath.Base(video.TargetPath)) + "."
		names := v.tracks[dir]
		for i := sort.SearchStrings(names, prefix); i < len(names) && strings.HasPrefix(names[i], prefix); i++ {
			name := names[i]
			if name == filepath.Base(video.TargetPath) {
				continue
			}
			suffix := name[len(prefix)-1:]
			logical := stem(video.LogicalPath) + suffix
			target := filepath.Join(dir, name)
			fail := func(err error) {
				failures = append(failures, Failure{LogicalPath: logical, TargetPath: target, Reason: fmt.Sprintf("sidecar: %v", err)})
			}
			if len(filepath.Base(logical)) > 255 || !utf8.ValidString(suffix) {
				fail(fmt.Errorf("cannot preserve suffix within a valid 255-byte filename"))
				continue
			}
			if paths[logical] {
				fail(ErrPathConflict)
				continue
			}
			if _, err := v.validate(target); err != nil {
				fail(err)
				continue
			}
			if v.listed[dir][name]&os.ModeSymlink != 0 {
				info, err := os.Stat(target)
				if err != nil || !info.Mode().IsRegular() {
					continue
				}
			}
			paths[logical] = true
			desired[sidecarPrefix+entry.StableKey+"|"+suffix] = ManifestItem{LogicalPath: logical, TargetPath: target}
		}
	}
	// A temporarily unreadable share isn't evidence that its tracks vanished.
	for key, item := range previous {
		if !IsSidecarKey(key) {
			continue
		}
		parent, _, _ := strings.Cut(strings.TrimPrefix(key, sidecarPrefix), "|")
		if unavailable[parent] {
			desired[key] = item
			retained[key] = true
		}
	}
	return failures
}

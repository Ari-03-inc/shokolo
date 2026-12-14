package vfs

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

// Index each directory once. Include videos Shoko hasn't indexed yet, and
// strip track tags from right to left so the longest video stem wins.
func tracksByStem(entries map[string]os.FileMode, planned []string) map[string][]string {
	index := make(map[string][]string, len(planned))
	for _, base := range planned {
		index[base] = nil
	}
	var tracks []string
	for name, mode := range entries {
		if !mode.IsRegular() && mode&os.ModeSymlink == 0 {
			continue
		}
		if IsSidecar(name) {
			tracks = append(tracks, name)
			continue
		}
		switch strings.ToLower(filepath.Ext(name)) {
		case ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".webm", ".wmv", ".mpg", ".mpeg", ".ts", ".m2ts", ".ogm", ".flv":
			index[stem(name)] = nil
		}
	}
	slices.Sort(tracks)
	for _, name := range tracks {
		base := name
		for strings.Contains(base, ".") {
			base = stem(base)
			if _, found := index[base]; found {
				index[base] = append(index[base], name)
				break
			}
		}
	}
	return index
}

// Keep sidecars out of the topology. The manifest key follows the video's
// stable identity through a rename, while its suffix identifies the track.
func (v *targetValidator) sidecars(plan topology.Plan, desired, previous map[string]ManifestItem, retained map[string]bool) []Failure {
	var failures []Failure
	paths := make(map[string]bool)
	videos := make(map[string][]string)
	for _, link := range desired {
		paths[link.LogicalPath] = true
		dir := filepath.Dir(link.TargetPath)
		videos[dir] = append(videos[dir], stem(filepath.Base(link.TargetPath)))
	}
	tracks := make(map[string]map[string][]string)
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
		filename := filepath.Base(video.TargetPath)
		_, present := v.listed[dir][filename]
		if _, ok := v.evalSymlinks(dir); !ok || !present {
			if previous[entry.StableKey] == video {
				unavailable[entry.StableKey] = true
			}
			continue
		}
		if tracks[dir] == nil {
			tracks[dir] = tracksByStem(v.listed[dir], videos[dir])
		}
		base := stem(filename)
		for _, name := range tracks[dir][base] {
			if name == filename {
				continue
			}
			suffix := name[len(base):]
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
	// An unmounted share can leave a readable but empty directory.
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

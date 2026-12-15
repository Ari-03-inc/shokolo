package vfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/topology"
)

// Artwork maps extensionless, VFS-relative paths to Shoko image IDs.
type Artwork struct {
	Images   map[string]string
	Download func(context.Context, string) ([]byte, string, error)
}

type artworkFile struct {
	ID   string
	Hash string
}

const artworkKey = "artwork_entries"

func PlanArtwork(client *shoko.Client, snapshot shoko.Snapshot, plan topology.Plan, overrides map[int]shoko.ShowPoster) *Artwork {
	a := &Artwork{Images: make(map[string]string), Download: client.Image}
	put := func(base, id string) {
		if id != "" && a.Images[base] == "" {
			a.Images[base] = id
		}
	}
	folder := func(dir string, images shoko.Images, poster string, logos bool) {
		if poster != "" {
			put(filepath.Join(dir, "poster"), (shoko.Image{UID: poster}).ImageID())
		}
		put(filepath.Join(dir, "poster"), preferredID(images.Posters))
		put(filepath.Join(dir, "fanart"), preferredID(images.Backdrops))
		if logos {
			put(filepath.Join(dir, "clearlogo"), preferredID(images.Logos))
		}
	}
	seen := make(map[string]bool)
	for _, entry := range plan.Entries {
		owner := entry.ItemToken()
		series := snapshot.Series[entry.ShokoSeriesID]
		group := snapshot.Groups[owner.GroupID]
		override := overrides[owner.GroupID]
		if entry.ItemDir != "" && !seen[entry.ItemDir] {
			seen[entry.ItemDir] = true
			if owner.TMDBShowID > 0 {
				folder(entry.ItemDir, snapshot.TMDBShows[owner.TMDBShowID].Images, "", true)
				folder(entry.ItemDir, plan.Layouts[topology.Scope(owner)].MainSeries().Images, "", true)
			}
			if owner.GroupID > 0 {
				folder(entry.ItemDir, group.Images, override.Show, true)
				mainID := group.IDs.MainSeries
				if group.IDs.PreferredSeries != nil {
					mainID = *group.IDs.PreferredSeries
				}
				folder(entry.ItemDir, snapshot.Series[mainID].Images, "", true)
			}
			folder(entry.ItemDir, series.Images, "", true)
		}
		if entry.SeasonDir != "" && !seen[entry.SeasonDir] {
			seen[entry.SeasonDir] = true
			if entry.SeasonNumber == 0 {
				folder(entry.SeasonDir, group.Images, override.Specials, false)
			}
			layout := plan.Layouts[topology.Scope(owner)]
			if layout.TMDB != nil {
				season := layout.TMDB.Seasons[entry.SeasonNumber]
				folder(entry.SeasonDir, season.Images, "", false)
				for _, sid := range season.SeriesIDs {
					folder(entry.SeasonDir, snapshot.Series[sid].Images, "", false)
				}
				if entry.SeasonNumber == 0 {
					folder(entry.SeasonDir, layout.MainSeries().Images, "", false)
				}
			}
			for _, slot := range layout.Seasons {
				if slot.Number == entry.SeasonNumber {
					series = snapshot.Series[slot.SeriesID]
					break
				}
			}
			folder(entry.SeasonDir, series.Images, "", false)
		}
		if entry.Kind == topology.KindEpisode {
			images := snapshot.Episodes[entry.ShokoEpisodeID].Images
			base := strings.TrimSuffix(entry.LogicalPath, filepath.Ext(entry.LogicalPath)) + "-thumb"
			if tmdb := plan.Layouts[topology.Scope(owner)].TMDB; tmdb != nil {
				if ep := tmdb.Episodes[topology.Position{Season: entry.SeasonNumber, Number: entry.EpisodeNumber}].Episode; ep != nil {
					put(base, preferredID(ep.Images.Thumbnails))
					put(base, preferredID(ep.Images.Backdrops))
				}
			}
			put(base, preferredID(images.Thumbnails))
			put(base, preferredID(images.Backdrops))
		}
	}
	return a
}

func preferredID(images []shoko.Image) string {
	var first string
	for _, img := range images {
		if !img.Available || img.Disabled {
			continue
		}
		id := img.ImageID()
		if id == "" {
			continue
		}
		if img.Preferred {
			return id
		}
		if first == "" {
			first = id
		}
	}
	return first
}

func imageExtension(data []byte, contentType string) string {
	for _, kind := range []string{http.DetectContentType(data), contentType} {
		switch strings.ToLower(strings.TrimSpace(strings.SplitN(kind, ";", 2)[0])) {
		case "image/jpeg", "image/jpg":
			return ".jpg"
		case "image/png":
			return ".png"
		case "image/webp":
			return ".webp"
		}
	}
	return ""
}

// syncArtwork runs after link validation and the deletion guard. Until a
// replacement is safely installed, retain the prior image and its ownership.
func (r *Reconciler) syncArtwork(ctx context.Context, a *Artwork, trustUnchanged, allowRemoval bool, result *Result) (map[string]artworkFile, []string) {
	owned := make(map[string]artworkFile)
	var changed []string
	fail := func(path string, err error) {
		result.Failures = append(result.Failures, Failure{LogicalPath: path, Reason: "artwork: " + err.Error()})
	}
	if _, err := r.store.Get(artworkKey, &owned); err != nil || owned == nil {
		fail(artworkKey, fmt.Errorf("invalid ownership state: %v", err))
		return nil, nil
	}
	installed := make(map[string]string)
	pending := make(map[string][]string)
	for logical, file := range owned {
		base := strings.TrimSuffix(logical, filepath.Ext(logical))
		if a.Images[base] != file.ID {
			continue
		}
		if !trustUnchanged {
			path, err := r.existingParentPath(logical)
			if err == nil {
				_, err = os.Lstat(path)
			}
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				fail(logical, err)
			}
		}
		installed[base] = logical
	}
	for base, id := range a.Images {
		if installed[base] == "" {
			pending[id] = append(pending[id], base)
		}
	}
	// A show and its first season often share the same poster. Download it
	// once and release its bytes before fetching the next image.
	for _, id := range sortedKeys(pending) {
		if ctx.Err() != nil {
			break
		}
		data, kind, err := a.Download(ctx, id)
		ext := imageExtension(data, kind)
		if err == nil && (ext == "" || len(data) == 0) {
			err = errors.New("unsupported or empty image")
		}
		if err != nil {
			fail(id, err)
			continue
		}
		sum := sha256.Sum256(data)
		image := artworkFile{ID: id, Hash: hex.EncodeToString(sum[:])}
		for _, base := range pending[id] {
			logical := base + ext
			path, err := r.existingParentPath(logical)
			if err != nil {
				fail(logical, err)
				continue
			}
			if err := installArtwork(path, data, owned[logical].Hash, image.Hash); err != nil {
				fail(logical, err)
				continue
			}
			installed[base] = logical
			owned[logical] = image
			changed = append(changed, path)
		}
	}
	if !allowRemoval {
		return owned, changed
	}
	for logical, old := range owned {
		base := strings.TrimSuffix(logical, filepath.Ext(logical))
		if a.Images[base] != "" && (installed[base] == "" || installed[base] == logical) {
			continue
		}
		path, err := r.existingParentPath(logical)
		if err == nil {
			var hash string
			hash, err = artworkHash(path)
			if err == nil && hash != "" && hash != old.Hash {
				err = ErrNotOwned
			}
			if err == nil && hash != "" {
				err = os.Remove(path)
				if err == nil {
					changed = append(changed, path)
				}
			}
		}
		if err != nil && !os.IsNotExist(err) {
			fail(logical, err)
			if !errors.Is(err, ErrNotOwned) {
				continue
			}
		}
		delete(owned, logical)
	}
	return owned, changed
}

func installArtwork(path string, data []byte, oldHash, newHash string) error {
	hash, err := artworkHash(path)
	if err != nil {
		return err
	}
	// A prior install may have reached disk before its ownership commit failed.
	if hash == newHash {
		return nil
	}
	if hash != "" && hash != oldHash {
		return ErrNotOwned
	}
	return installCopy(path, bytes.NewReader(data), int64(len(data)), hash != "")
}

// An empty hash denotes a missing file. Never follow a symlink to adopt artwork.
func artworkHash(path string) (string, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", ErrNotOwned
	}
	return fileHash(path)
}

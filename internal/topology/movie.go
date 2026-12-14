package topology

import (
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

// EpisodeIDs returns the episodes covered by one playback of this link.
// Silo may report only the first file of a stack.
func (e Entry) EpisodeIDs() []int {
	if len(e.ShokoEpisodeIDs) != 0 {
		return e.ShokoEpisodeIDs
	}
	return []int{e.ShokoEpisodeID}
}

// A multi-episode file is one playable version. Keep its lowest episode ID as
// its stable marker regardless of xref order. Without a feature in the folder
// Silo would scan extras as the movie itself.
func (p *planBuilder) mergeMovieFiles() {
	type key struct{ series, file int }
	files := make(map[key]*Entry)
	keep := make(map[key]bool)
	primary := make(map[int]bool)
	for i := range p.Entries {
		e := &p.Entries[i]
		if e.Kind != KindMovie {
			continue
		}
		k := key{e.ShokoSeriesID, e.ShokoFileID}
		// A variation covering any new episode keeps all its bindings.
		if !p.bindings[e.StableKey].skip {
			keep[k] = true
		}
		if first := files[k]; first != nil {
			first.ShokoEpisodeIDs = append(first.EpisodeIDs(), e.ShokoEpisodeID)
			continue
		}
		files[k] = e
	}
	for k, e := range files {
		if !keep[k] {
			delete(files, k)
			continue
		}
		if len(e.ShokoEpisodeIDs) > 1 {
			slices.Sort(e.ShokoEpisodeIDs)
			e.ShokoEpisodeID = e.ShokoEpisodeIDs[0]
			e.StableKey = stableKey(k.file, e.ShokoEpisodeID)
		}
		primary[k.series] = true
	}
	kept := p.Entries[:0]
	for i := range p.Entries {
		e := &p.Entries[i]
		if e.Kind == KindMovie && files[key{e.ShokoSeriesID, e.ShokoFileID}] != e {
			continue
		}
		if e.Kind == KindMovieExtra && !primary[e.ShokoSeriesID] {
			if _, warned := primary[e.ShokoSeriesID]; !warned {
				p.Diagnostics = append(p.Diagnostics, Diagnostic{Code: "orphan_movie_extra", SeriesID: e.ShokoSeriesID, FileID: e.ShokoFileID, Severity: "warning",
					Message: fmt.Sprintf("omitted movie extras for series %d: no primary feature file is present", e.ShokoSeriesID)})
				primary[e.ShokoSeriesID] = false
			}
			continue
		}
		kept = append(kept, *e)
	}
	p.Entries = kept
}

type movieBinding struct {
	percentage   shoko.CrossReferencePercentage
	releaseGroup int
	skip         bool
}

var completeMovie = regexp.MustCompile(`(?i)\b(?:complete|full)(?:\s+(?:movie|film|version)\b|$)`)
var moviePart = regexp.MustCompile(`(?i)\b(?:part|pt|cd|disc)[ ._-]*(\d{1,2})\b`)

func movieEpisodePart(ep shoko.Episode) (number int, complete bool) {
	check := func(title string) {
		complete = complete || completeMovie.MatchString(title)
		if match := moviePart.FindStringSubmatch(title); match != nil {
			number, _ = strconv.Atoi(match[1])
		}
	}
	check(ep.Name)
	if ep.AniDB != nil {
		check(ep.AniDB.Title)
		for _, title := range ep.AniDB.Titles {
			check(title.Name)
		}
	}
	return number, complete
}

// Percentage splits are independent releases of one episode. Other files
// stack by explicit part title, or by regular episode order when no parts
// are labelled. A complete title or a file covering multiple episodes stands
// alone. Never join different release groups or repeat a coverage slot.
func renderMovieParts(files []*Entry, episodes map[int]shoko.Episode, bindings map[string]movieBinding) {
	if len(files) < 2 {
		return
	}
	type release struct{ group, splitEpisode, percentageGroup int }
	groups := make(map[release]map[int][]*Entry)
	labelled := make(map[int]int)
	complete := make(map[int]bool)
	for _, e := range files {
		id := e.ShokoEpisodeID
		part, full := movieEpisodePart(episodes[id])
		if full {
			complete[id] = true
		} else if part > 0 {
			labelled[id] = part
		}
	}
	for _, e := range files {
		if len(e.ShokoEpisodeIDs) > 1 {
			continue
		}
		b := bindings[e.StableKey]
		key := release{group: b.releaseGroup}
		slot := labelled[e.ShokoEpisodeID]
		if splitPart(b.percentage) {
			key.splitEpisode, key.percentageGroup = e.ShokoEpisodeID, b.percentage.Group
			slot = b.percentage.Start
		} else if slot == 0 {
			ep := episodes[e.ShokoEpisodeID]
			if complete[e.ShokoEpisodeID] || len(labelled) != 0 {
				continue
			}
			slot = naturalNumber(ep)
		}
		if groups[key] == nil {
			groups[key] = make(map[int][]*Entry)
		}
		groups[key][slot] = append(groups[key][slot], e)
	}

	var stacks [][]*Entry
	for key, slots := range groups {
		if len(slots) < 2 {
			continue
		}
		// Multiple versions may have identical coverage. Pair the nth file
		// in each slot by stable ID and leave unmatched versions standalone.
		count := len(files)
		order := slices.Sorted(maps.Keys(slots))
		for _, slot := range order {
			slices.SortFunc(slots[slot], func(a, b *Entry) int { return cmp.Compare(a.ShokoFileID, b.ShokoFileID) })
			count = min(count, len(slots[slot]))
		}
		for i := range count {
			stack := make([]*Entry, 0, len(order))
			for _, slot := range order {
				stack = append(stack, slots[slot][i])
			}
			if key.splitEpisode == 0 || disjointParts(stack, bindings) {
				stacks = append(stacks, stack)
			}
		}
	}
	for _, stack := range stacks {
		renderMovieStack(stack, len(stacks) > 1)
	}
}

// Overlapping percentage ranges would replay part of the movie.
func disjointParts(stack []*Entry, bindings map[string]movieBinding) bool {
	end := 0
	for _, e := range stack {
		p := bindings[e.StableKey].percentage
		if p.Start < end {
			return false
		}
		end = cmp.Or(p.End, p.Start+p.Size)
	}
	return true
}

// Silo removes only the part token from the filename stem to group files.
// Use one title budget even for different extensions and double-digit parts.
func renderMovieStack(stack []*Entry, distinguish bool) {
	first := stack[0]
	token := first.ItemToken()
	token.AniDBAnimeID = first.AniDBAnimeID
	markers := " " + identity.FormatMarkers(token)
	if distinguish {
		markers += fmt.Sprintf(" [Release=%d]", first.ShokoFileID)
	}
	var ids []int
	limit := maxNameBytes
	for i, e := range stack {
		ids = append(ids, e.ShokoEpisodeID)
		limit = min(limit, maxNameBytes-len(fmt.Sprintf(" - pt%d", i+1))-len(markers)-len(cleanExtension(e.TargetPath)))
	}
	ids = slices.Compact(ids)
	base := strings.TrimSuffix(filepath.Base(first.ItemDir), " "+identity.FormatMarkers(first.ItemToken()))
	title := truncateBytes(fileTitle(base), limit)
	for i, e := range stack {
		e.PartNumber = i + 1
		e.ShokoEpisodeIDs = ids
		e.LogicalPath = filepath.Join(e.ItemDir, fmt.Sprintf("%s - pt%d%s%s", title, e.PartNumber, markers, cleanExtension(e.TargetPath)))
	}
}

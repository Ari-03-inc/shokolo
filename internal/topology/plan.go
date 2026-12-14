// Package topology turns a Shoko graph into a deterministic logical library.
// It has no filesystem or Silo SDK dependency, which lets the same plan later
// be rendered by a native catalog source instead of symlinks.
package topology

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
)

type Mode string

const ModeAniDB Mode = "anidb"

type Policy struct {
	Mode              Mode
	VFSRoot           string
	ManagedFolderMap  map[int]string
	IncludeIgnored    bool
	IncludeVariations bool
}

type Kind string

type Entry struct {
	StableKey   string `json:"stable_key"`
	LogicalPath string `json:"logical_path"`
	TargetPath  string `json:"target_path"`
	SourcePath  string `json:"source_path"`
	// SourceRoot is the mapped managed-folder root the target is under.
	SourceRoot     string `json:"source_root,omitempty"`
	Kind           Kind   `json:"kind"`
	ExtraKind      string `json:"extra_kind,omitempty"`
	MediaRoot      string `json:"media_root"`
	ItemDir        string `json:"item_dir"`
	SeasonDir      string `json:"season_dir,omitempty"`
	AniDBAnimeID   int    `json:"anidb_anime_id,omitempty"`
	PartNumber     int    `json:"part_number,omitempty"`
	ShokoFileID    int    `json:"shoko_file_id"`
	ShokoGroupID   int    `json:"shoko_group_id,omitempty"`
	ShokoSeriesID  int    `json:"shoko_series_id"`
	ShokoEpisodeID int    `json:"shoko_episode_id"`
	SeasonNumber   int    `json:"season_number,omitempty"`
	EpisodeNumber  int    `json:"episode_number,omitempty"`
}

type Diagnostic struct {
	FileID   int    `json:"file_id,omitempty"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

type Plan struct {
	Entries     []Entry      `json:"entries"`
	Diagnostics []Diagnostic `json:"diagnostics,omitempty"`
	// ThemePairs links VFS movie, show and season folders to the media folders their
	// theme songs are kept in sync with.
	ThemePairs []ThemePair `json:"theme_pairs,omitempty"`
}

func (p Policy) Validate() error {
	if p.Mode == "" {
		p.Mode = ModeAniDB
	}
	if p.Mode != ModeAniDB {
		return fmt.Errorf("topology: unsupported mode %q", p.Mode)
	}
	if p.VFSRoot == "" || !filepath.IsAbs(p.VFSRoot) {
		return errors.New("topology: vfs root must be absolute")
	}
	if filepath.Clean(p.VFSRoot) == string(filepath.Separator) {
		return errors.New("topology: refusing filesystem root")
	}
	if len(p.ManagedFolderMap) == 0 {
		return errors.New("topology: managed-folder map is empty")
	}
	return nil
}

// Build creates one logical leaf entry per Shoko file/episode binding. A
// single physical file may consequently appear at multiple episode paths,
// matching the behavior Silo's scanner already supports for leaf symlinks.
func Build(snapshot shoko.Snapshot, policy Policy) (Plan, error) {
	if err := policy.Validate(); err != nil {
		return Plan{}, err
	}
	plan := Plan{Entries: make([]Entry, 0)}
	bindings := make(map[string]shoko.CrossReferencePercentage)
	groupLayouts := newSnapshotGroupLayouts(snapshot)
	seriesGroups := newSeriesGroups(snapshot)
	// A variation is another version of an episode, so it is left out where
	// another file already gives that episode a link. But Shoko users also
	// mark the parts of an episode split across files as variations, to clear
	// them from Shoko's release review, and those parts are the episode's only
	// files. So variations are added last, and only for episodes that still
	// have no link. An explicit split movie part is kept even when another
	// part already covers the same episode.
	covered := make(map[int]struct{})
	for _, variations := range []bool{false, true} {
		for _, file := range snapshot.Files {
			if file.IsIgnored && !policy.IncludeIgnored {
				continue
			}
			if file.IsVariation != variations {
				continue
			}
			plan.addFile(snapshot, policy, file, covered, bindings, groupLayouts, seriesGroups)
		}
	}
	plan.render(snapshot, bindings)
	sort.Slice(plan.Entries, func(i, j int) bool {
		if plan.Entries[i].LogicalPath == plan.Entries[j].LogicalPath {
			return plan.Entries[i].StableKey < plan.Entries[j].StableKey
		}
		return plan.Entries[i].LogicalPath < plan.Entries[j].LogicalPath
	})
	plan.ThemePairs = ThemePairs(plan.Entries)
	return plan, nil
}

// addFile adds an entry for each episode the file is linked to. Unless the
// policy includes variations, variations are skipped for covered episodes
// except when the file holds a part of a split movie.
func (plan *Plan) addFile(snapshot shoko.Snapshot, policy Policy, file shoko.File, covered map[int]struct{}, bindings map[string]shoko.CrossReferencePercentage, groupLayouts map[int]GroupLayout, seriesGroups map[int]int) {
	skipCovered := file.IsVariation && !policy.IncludeVariations
	location, ok, diagnostic := chooseLocation(file, policy.ManagedFolderMap)
	if !ok {
		if diagnostic.Message != "" {
			plan.Diagnostics = append(plan.Diagnostics, diagnostic)
		}
		return
	}
	relative, safe := safeRelativePath(location.RelativePath)
	if !safe {
		plan.Diagnostics = append(plan.Diagnostics, Diagnostic{
			FileID:   file.ID,
			Message:  fmt.Sprintf("managed-folder relative path %q escapes its source root", location.RelativePath),
			Severity: "error",
		})
		return
	}
	sourceRoot := policy.ManagedFolderMap[location.ManagedFolderID]
	var movie, tv bool
	for _, reference := range file.SeriesIDs {
		for _, episodeReference := range reference.EpisodeIDs {
			seriesID := pointerValue(reference.SeriesID.ID)
			episode, episodeID, ok := resolveEpisode(snapshot, seriesID, episodeReference)
			if !ok {
				plan.Diagnostics = append(plan.Diagnostics, Diagnostic{
					FileID:   file.ID,
					Message:  fmt.Sprintf("could not resolve episode xref (shoko id %d, AniDB id %d)", pointerValue(episodeReference.ID), episodeReference.AniDB),
					Severity: "warning",
				})
				continue
			}
			if seriesID == 0 {
				seriesID = episode.IDs.ParentSeries
			}
			series, seriesOK := snapshot.Series[seriesID]
			if !seriesOK {
				plan.Diagnostics = append(plan.Diagnostics, Diagnostic{
					FileID:   file.ID,
					Message:  fmt.Sprintf("episode %d references missing series %d", episodeID, seriesID),
					Severity: "warning",
				})
				continue
			}
			kind, known := classify(series)
			if !known {
				plan.Diagnostics = append(plan.Diagnostics, Diagnostic{FileID: file.ID, Severity: "warning", Message: fmt.Sprintf("missing or ambiguous AniDB.Type for series %d, using Series", seriesID)})
			}
			movie = movie || kind == KindMovie
			tv = tv || kind == KindEpisode
			if _, done := covered[episodeID]; done && skipCovered && !(kind == KindMovie && splitPart(episodeReference.Percentage)) {
				continue
			}
			groupID := seriesGroups[seriesID]
			target := filepath.Join(sourceRoot, relative)
			entry := Entry{
				StableKey:      stableKey(file.ID, episodeID),
				TargetPath:     target,
				SourcePath:     target,
				SourceRoot:     filepath.Clean(sourceRoot),
				Kind:           kind,
				ShokoFileID:    file.ID,
				ShokoGroupID:   groupID,
				ShokoSeriesID:  seriesID,
				ShokoEpisodeID: episodeID,
				AniDBAnimeID:   cmp.Or(series.AnimeID(), reference.SeriesID.AniDB),
			}
			if _, seen := bindings[entry.StableKey]; seen {
				continue
			}
			bindings[entry.StableKey] = episodeReference.Percentage
			segment := cleanSegment(rootSegment(strings.TrimSpace(series.Name), series.AniDB.AirYear()))
			if kind == KindMovie {
				entry.MediaRoot = MoviesRoot
				entry.ShokoGroupID = cmp.Or(groupID, series.IDs.ParentGroup)
				if !IsRegularEpisode(episode) {
					entry.Kind, entry.ExtraKind = KindMovieExtra, movieExtra(episode)
				}
			} else {
				entry.MediaRoot = SeriesRoot
				entry.SeasonNumber, entry.EpisodeNumber = EpisodeNumbers(episode)
				if groupID != 0 {
					segment = groupRootSegment(snapshot, snapshot.Groups[groupID], groupID, series)
					entry.SeasonNumber, entry.EpisodeNumber = groupLayouts[groupID].Position(series, episode)
				}
			}
			entry.ItemDir = filepath.Join(entry.MediaRoot, segment)
			plan.Entries = append(plan.Entries, entry)
			if !file.IsVariation {
				covered[episodeID] = struct{}{}
			}
		}
	}
	if movie && tv {
		plan.Diagnostics = append(plan.Diagnostics, Diagnostic{FileID: file.ID, Severity: "warning", Message: "file cross-references both a Movie and a TV series"})
	}
}

// newSeriesGroups maps each series to the group it is a season of: the group
// the series itself names as its parent, when that group lists it, and
// otherwise the lowest-numbered known group that lists it. A series can be in
// two lists while a move between groups is only half read.
func newSeriesGroups(snapshot shoko.Snapshot) map[int]int {
	groups := make(map[int]int, len(snapshot.Series))
	for groupID, memberIDs := range snapshot.GroupSeries {
		if _, known := snapshot.Groups[groupID]; !known {
			continue
		}
		for _, seriesID := range memberIDs {
			current, taken := groups[seriesID]
			if taken && current == snapshot.Series[seriesID].IDs.ParentGroup {
				continue
			}
			if !taken || groupID < current || groupID == snapshot.Series[seriesID].IDs.ParentGroup {
				groups[seriesID] = groupID
			}
		}
	}
	return groups
}

func completeAirDate(series shoko.Series) (time.Time, bool) {
	if series.AniDB == nil {
		return time.Time{}, false
	}
	date, err := time.Parse("2006-01-02", series.AniDB.AirDate)
	return date, err == nil
}

// chooseLocation picks the location of a file that its links lead to: one in a
// mapped managed folder, preferably accessible. Among those it prefers the
// file itself to a symbolic link to it, whose target is a path as Shoko sees
// it and may not resolve where Silo reads the VFS, then a location of a group
// daily Shoko keeps rather than counts as a duplicate, then the primary of its
// group, and otherwise Shoko's order. A file with one location, or from a
// stable server, which sends none of these, gets its first accessible one.
func chooseLocation(file shoko.File, roots map[int]string) (shoko.Location, bool, Diagnostic) {
	var best, fallback *shoko.Location
	for i := range file.Locations {
		location := &file.Locations[i]
		root, mapped := roots[location.ManagedFolderID]
		if !mapped || strings.TrimSpace(root) == "" {
			continue
		}
		if location.IsAccessible {
			if best == nil || locationRank(*location) > locationRank(*best) {
				best = location
			}
		} else if fallback == nil || locationRank(*location) > locationRank(*fallback) {
			fallback = location
		}
	}
	if best != nil {
		return *best, true, Diagnostic{}
	}
	if fallback == nil {
		return shoko.Location{}, false, Diagnostic{
			FileID:   file.ID,
			Message:  "file has no location in a configured managed-folder map",
			Severity: "warning",
		}
	}
	return *fallback, true, Diagnostic{
		FileID:   file.ID,
		Message:  "using an inaccessible Shoko location as a planned target",
		Severity: "warning",
	}
}

// locationRank orders a file's locations for chooseLocation; higher is
// better.
func locationRank(location shoko.Location) int {
	rank := 0
	if !location.IsSymbolicLink {
		rank += 4
	}
	if location.IsPreferredGroup {
		rank += 2
	}
	if location.PrimaryID != 0 && location.PrimaryID == location.ID {
		rank++
	}
	return rank
}

func resolveEpisode(snapshot shoko.Snapshot, seriesID int, reference shoko.EpisodeCrossReferenceIDs) (shoko.Episode, int, bool) {
	if reference.ID != nil {
		if episode, ok := snapshot.Episodes[*reference.ID]; ok {
			return episode, *reference.ID, true
		}
	}
	for id, episode := range snapshot.Episodes {
		if seriesID != 0 && episode.IDs.ParentSeries != seriesID {
			continue
		}
		if episode.AniDB != nil && reference.AniDB != 0 && episode.AniDB.ID == reference.AniDB {
			return episode, id, true
		}
		if episode.IDs.AniDB != 0 && episode.IDs.AniDB == reference.AniDB {
			return episode, id, true
		}
	}
	return shoko.Episode{}, 0, false
}

// ItemToken identifies the Silo library item, independent of the folder name.
// A movie keeps its franchise ID on Entry but never inherits the group's marker.
func (e Entry) ItemToken() identity.Token {
	if e.Kind == KindMovie || e.Kind == KindMovieExtra {
		return identity.Token{MovieID: e.ShokoSeriesID}
	}
	if e.ShokoGroupID > 0 {
		return identity.Token{GroupID: e.ShokoGroupID}
	}
	return identity.Token{SeriesID: e.ShokoSeriesID}
}

func splitPart(p shoko.CrossReferencePercentage) bool {
	return p.Group > 1 || p.Start > 0 || (p.End > 0 && p.End < 100) || (p.Size > 0 && p.Size < 100)
}

// Resolve collisions and number parts after selecting files, so ignored files
// and filtered releases cannot create a collision or an extra movie part.
func (plan *Plan) render(snapshot shoko.Snapshot, bindings map[string]shoko.CrossReferencePercentage) {
	owners := make(map[string]identity.Token)
	collisions := make(map[string]bool)
	movies := make(map[int][]*Entry)
	for i := range plan.Entries {
		e := &plan.Entries[i]
		key := strings.ToLower(e.ItemDir)
		owner := e.ItemToken()
		if prior, ok := owners[key]; ok && prior != owner {
			collisions[key] = true
		}
		owners[key] = owner
		if e.Kind == KindMovie {
			movies[e.ShokoSeriesID] = append(movies[e.ShokoSeriesID], e)
		}
	}
	for _, parts := range movies {
		numberMovieParts(parts, snapshot.Episodes, bindings)
	}
	for i := range plan.Entries {
		e := &plan.Entries[i]
		title := filepath.Base(e.ItemDir)
		token := e.ItemToken()
		if collisions[strings.ToLower(e.ItemDir)] {
			suffix := " " + identity.FormatMarkers(token)
			e.ItemDir = filepath.Join(e.MediaRoot, truncateBytes(title, maxNameBytes-len(suffix))+suffix)
		}
		token.AniDBAnimeID, token.EpisodeID, token.FileID = e.AniDBAnimeID, e.ShokoEpisodeID, e.ShokoFileID
		dir := e.ItemDir
		suffix := ""
		switch e.Kind {
		case KindEpisode:
			token.SeriesID = e.ShokoSeriesID
			e.SeasonDir = filepath.Join(dir, fmt.Sprintf("Season %02d", e.SeasonNumber))
			dir = e.SeasonDir
			title = fileTitle(snapshot.Series[e.ShokoSeriesID].Name)
			suffix = fmt.Sprintf(" - S%02dE%02d", e.SeasonNumber, e.EpisodeNumber)
		case KindMovie:
			if e.PartNumber > 0 {
				suffix = fmt.Sprintf(" - pt%d", e.PartNumber)
			}
		case KindMovieExtra:
			dir = filepath.Join(dir, e.ExtraKind+"s")
			title = cleanSegment(cmp.Or(snapshot.Episodes[e.ShokoEpisodeID].Name, e.ExtraKind))
		}
		suffix += " " + identity.FormatMarkers(token) + filepath.Ext(e.TargetPath)
		e.LogicalPath = filepath.Join(dir, cleanSegment(truncateBytes(title, maxNameBytes-len(suffix))+suffix))
	}
}

// A regular episode can be split across files. Alternate full releases of
// the same episode occupy the same slot and do not create additional parts.
func numberMovieParts(parts []*Entry, episodes map[int]shoko.Episode, bindings map[string]shoko.CrossReferencePercentage) {
	sort.Slice(parts, func(i, j int) bool {
		a, b := parts[i], parts[j]
		return cmp.Or(
			cmp.Compare(naturalNumber(episodes[a.ShokoEpisodeID]), naturalNumber(episodes[b.ShokoEpisodeID])),
			cmp.Compare(a.ShokoEpisodeID, b.ShokoEpisodeID),
			cmp.Compare(bindings[a.StableKey].Start, bindings[b.StableKey].Start),
			cmp.Compare(a.ShokoFileID, b.ShokoFileID),
		) < 0
	})
	offset := 0
	for len(parts) > 0 {
		n := 1
		for n < len(parts) && parts[n].ShokoEpisodeID == parts[0].ShokoEpisodeID {
			n++
		}
		split := 0
		for _, e := range parts[:n] {
			if splitPart(bindings[e.StableKey]) {
				split++
				e.PartNumber = offset + split
			} else if offset > 0 || n < len(parts) {
				e.PartNumber = offset + 1
			}
		}
		offset += max(split, 1)
		parts = parts[n:]
	}
}

func groupRootSegment(snapshot shoko.Snapshot, group shoko.Group, groupID int, current shoko.Series) string {
	return rootSegment(cleanSegment(group.Name), groupYear(snapshot, group, groupID, current))
}

func groupYear(snapshot shoko.Snapshot, group shoko.Group, groupID int, current shoko.Series) int {
	if group.IDs.MainSeries != 0 {
		if main, ok := snapshot.Series[group.IDs.MainSeries]; ok && !IsMovie(main) {
			if year := main.AniDB.AirYear(); year != 0 {
				return year
			}
		}
	}
	earliest := time.Time{}
	hasEarliest := false
	seen := make(map[int]struct{}, len(snapshot.GroupSeries[groupID]))
	for _, memberID := range snapshot.GroupSeries[groupID] {
		if _, duplicate := seen[memberID]; duplicate {
			continue
		}
		seen[memberID] = struct{}{}
		member, ok := snapshot.Series[memberID]
		if !ok || IsMovie(member) {
			continue
		}
		date, complete := completeAirDate(member)
		if complete && (!hasEarliest || date.Before(earliest)) {
			earliest, hasEarliest = date, true
		}
	}
	if hasEarliest {
		return earliest.Year()
	}
	return current.AniDB.AirYear()
}

func rootSegment(title string, year int) string {
	if title == "" {
		title = "Unknown Series"
	}
	if year == 0 {
		return truncateBytes(title, maxNameBytes)
	}
	yearToken := fmt.Sprintf("(%d)", year)
	if strings.Contains(title, yearToken) {
		return truncateBytes(title, maxNameBytes)
	}
	return truncateBytes(title, maxNameBytes-len(yearToken)-1) + " " + yearToken
}

// maxNameBytes is the file name limit of common Linux and macOS filesystems.
const maxNameBytes = 255

// truncateBytes shortens value to at most limit bytes without splitting a
// character. The Shoko ID markers keep shortened names unique.
func truncateBytes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return strings.TrimSpace(value[:cut])
}

// partTokenPattern matches the tokens Silo reads as "part N of a split file".
var partTokenPattern = regexp.MustCompile(`(?i)(?:^|[.\-_\s])(?:cd|disc|part|pt)(?:\s*|[._-]?)\d{1,2}(?:$|[.\-_\s])`)

// fileTitle is the series title used in link names. Silo takes the show's title
// from the folder, so a token like "Part 2" that belongs to the series name is
// removed here to keep it from being misread as part 2 of a split episode.
func fileTitle(name string) string {
	title := cleanSegment(name)
	for {
		stripped := partTokenPattern.ReplaceAllString(title, " ")
		if stripped == title {
			break
		}
		title = stripped
	}
	return cleanSegment(title)
}

func stableKey(fileID, episodeID int) string {
	return "file:" + strconv.Itoa(fileID) + "/episode:" + strconv.Itoa(episodeID)
}

func safeRelativePath(value string) (string, bool) {
	// Daily servers report paths with a leading slash and stable servers without
	// one. Either way the path is relative to the managed folder.
	value = strings.TrimLeft(strings.TrimSpace(strings.ReplaceAll(value, "\\", "/")), "/")
	if value == "" {
		return "", false
	}
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(value)))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return filepath.FromSlash(cleaned), true
}

func pointerValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func cleanSegment(value string) string {
	value = strings.TrimSpace(value)
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			builder.WriteByte('_')
		case unicode.IsControl(r):
			builder.WriteByte('_')
		default:
			builder.WriteRune(r)
		}
	}
	// Silo's scanner skips dot-prefixed folders, which would hide .hack entirely.
	value = strings.TrimSpace(strings.Trim(strings.TrimSpace(builder.String()), "."))
	if value == "" {
		return "Unknown"
	}
	return value
}

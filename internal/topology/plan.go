// Package topology turns a Shoko graph into a deterministic logical library.
// It has no filesystem or Silo SDK dependency, which lets the same plan later
// be rendered by a native catalog source instead of symlinks.
package topology

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

type Mode string

const ModeAniDB Mode = "anidb"

type Policy struct {
	PriorSlots               SlotLedger
	IncludeTags, ExcludeTags string
	Mode                     Mode
	VFSRoot                  string
	ManagedFolderMap         map[int]string
	IncludeIgnored           bool
	IncludeVariations        bool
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
	// ShokoEpisodeIDs holds all episodes played together when a movie
	// file or stack spans more than one episode.
	ShokoEpisodeIDs []int `json:"shoko_episode_ids,omitempty"`
	SeasonNumber    int   `json:"season_number,omitempty"`
	EpisodeNumber   int   `json:"episode_number,omitempty"`
}

type Diagnostic struct {
	FileID   int    `json:"file_id,omitempty"`
	Message  string `json:"message"`
	Severity string `json:"severity"`
}

type Plan struct {
	EpisodeSpans map[int][]int          `json:"-"`
	Slots        SlotLedger             `json:"-"`
	Layouts      map[string]GroupLayout `json:"-"`
	Entries      []Entry                `json:"entries"`
	Diagnostics  []Diagnostic           `json:"diagnostics,omitempty"`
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

type planBuilder struct {
	Plan
	filtered     map[int]bool
	seriesGroups map[int]int
	covered      map[int]bool
	warned       map[int]bool
	bindings     map[string]movieBinding
}

// Build creates one link per TV episode binding and one per distinct
// feature file in each movie. Silo plays a stack as a single release.
func Build(snapshot shoko.Snapshot, policy Policy) (Plan, error) {
	if err := policy.Validate(); err != nil {
		return Plan{}, err
	}
	plan := planBuilder{
		Plan:         Plan{Entries: make([]Entry, 0)},
		filtered:     make(map[int]bool),
		seriesGroups: newSeriesGroups(snapshot),
		covered:      make(map[int]bool),
		warned:       make(map[int]bool),
		bindings:     make(map[string]movieBinding),
	}
	plan.filterTags(snapshot, policy)
	// A variation is another version of an episode, so it is left out where
	// another file already gives that episode a link. But Shoko users also
	// mark the parts of an episode split across files as variations, to clear
	// them from Shoko's release review, and those parts are the episode's only
	// files. So variations are added last, and only for episodes that still
	// have no link. An explicit split movie part is kept even when another
	// part already covers the same episode.
	for _, variations := range []bool{false, true} {
		for _, file := range snapshot.Files {
			if file.IsIgnored && !policy.IncludeIgnored {
				continue
			}
			if file.IsVariation != variations {
				continue
			}
			plan.addFile(snapshot, policy, file)
		}
	}
	if err := plan.buildGroupLayouts(snapshot, policy); err != nil {
		return Plan{}, err
	}
	plan.EpisodeSpans = episodeSpans(plan.Entries)
	plan.render(snapshot, policy.PriorSlots)
	sort.Slice(plan.Entries, func(i, j int) bool {
		if plan.Entries[i].LogicalPath == plan.Entries[j].LogicalPath {
			return plan.Entries[i].StableKey < plan.Entries[j].StableKey
		}
		return plan.Entries[i].LogicalPath < plan.Entries[j].LogicalPath
	})
	plan.ThemePairs = ThemePairs(plan.Entries)
	return plan.Plan, nil
}

// addFile emits adjacent entries for the same file. Keep an index only
// for files spanning contiguous episodes in one regular season.
func episodeSpans(entries []Entry) map[int][]int {
	spans := make(map[int][]int)
	for len(entries) > 0 {
		first := entries[0]
		end := 1
		for end < len(entries) && entries[end].ShokoFileID == first.ShokoFileID {
			end++
		}
		file := entries[:end]
		entries = entries[end:]
		if len(file) < 2 || first.SeasonNumber == 0 {
			continue
		}
		slices.SortFunc(file, func(a, b Entry) int { return cmp.Compare(a.EpisodeNumber, b.EpisodeNumber) })
		ids := make([]int, 0, len(file))
		for i, e := range file {
			if e.ShokoSeriesID != first.ShokoSeriesID || e.SeasonNumber != first.SeasonNumber || e.EpisodeNumber != file[0].EpisodeNumber+i {
				break
			}
			ids = append(ids, e.ShokoEpisodeID)
		}
		if len(ids) == len(file) {
			spans[first.ShokoFileID] = ids
		}
	}
	return spans
}

func tagSet(raw string) map[string]bool {
	set := make(map[string]bool)
	for tag := range strings.SplitSeq(raw, ",") {
		if name := strings.ToLower(strings.TrimSpace(tag)); name != "" {
			set[name] = true
		}
	}
	return set
}

func (plan *planBuilder) filterTags(snapshot shoko.Snapshot, policy Policy) {
	include, exclude := tagSet(policy.IncludeTags), tagSet(policy.ExcludeTags)
	if len(include)+len(exclude) == 0 {
		return
	}
	for _, id := range slices.Sorted(maps.Keys(snapshot.Series)) {
		matched := len(include) == 0
		reason := "no include_tags match"
		for _, tag := range snapshot.SeriesTags[id] {
			name := strings.ToLower(strings.TrimSpace(tag.Name))
			if exclude[name] {
				matched = false
				reason = "exclude_tags matched " + name
				break
			}
			matched = matched || include[name]
		}
		if !matched {
			plan.filtered[id] = true
			plan.Diagnostics = append(plan.Diagnostics, Diagnostic{Severity: "info", Message: fmt.Sprintf("filtered series %d: %s", id, reason)})
		}
	}
}

// addFile adds an entry for each episode the file is linked to. Unless the
// policy includes variations, variations are skipped for covered episodes
// except when the file holds a part of a split movie.
func (plan *planBuilder) addFile(snapshot shoko.Snapshot, policy Policy, file shoko.File) {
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
			episode, episodeID, ok := resolveEpisode(snapshot, pointerValue(reference.SeriesID.ID), episodeReference)
			if !ok {
				plan.Diagnostics = append(plan.Diagnostics, Diagnostic{
					FileID:   file.ID,
					Message:  fmt.Sprintf("could not resolve episode xref (shoko id %d, AniDB id %d)", pointerValue(episodeReference.ID), episodeReference.AniDB),
					Severity: "warning",
				})
				continue
			}
			seriesID := cmp.Or(pointerValue(reference.SeriesID.ID), episode.IDs.ParentSeries)
			if plan.filtered[seriesID] {
				continue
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
			if !known && !plan.warned[seriesID] {
				plan.warned[seriesID] = true
				plan.Diagnostics = append(plan.Diagnostics, Diagnostic{FileID: file.ID, Severity: "warning", Message: fmt.Sprintf("missing or ambiguous AniDB.Type for series %d, using Series", seriesID)})
			}
			movie = movie || kind == KindMovie
			tv = tv || kind == KindEpisode
			covered := skipCovered && plan.covered[episodeID]
			// Decide on movie variations after merging all bindings for the file.
			if covered && (kind != KindMovie || !IsRegularEpisode(episode)) {
				continue
			}
			groupID := plan.seriesGroups[seriesID]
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
			if _, seen := plan.bindings[entry.StableKey]; seen {
				continue
			}
			plan.bindings[entry.StableKey] = movieBinding{
				percentage:   episodeReference.Percentage,
				releaseGroup: pointerValue(episodeReference.ReleaseGroup),
				skip:         covered && !splitPart(episodeReference.Percentage),
			}
			if kind == KindMovie {
				segment := cleanSegment(rootSegment(strings.TrimSpace(series.Name), series.AniDB.AirYear()))
				entry.ItemDir = filepath.Join(MoviesRoot, segment)
				entry.MediaRoot = MoviesRoot
				entry.ShokoGroupID = cmp.Or(groupID, series.IDs.ParentGroup)
				if !IsRegularEpisode(episode) {
					entry.Kind, entry.ExtraKind = KindMovieExtra, movieExtra(episode)
				}
			} else {
				entry.MediaRoot = SeriesRoot
			}
			plan.Entries = append(plan.Entries, entry)
			if !file.IsVariation {
				plan.covered[episodeID] = true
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
	return p.Start > 0 || (p.End > 0 && p.End < 100) || (p.Size > 0 && p.Size < 100)
}

// Resolve collisions and number parts after selecting files, so ignored files
// and filtered releases cannot create a collision or an extra movie part.
func (plan *planBuilder) render(snapshot shoko.Snapshot, prior SlotLedger) {
	plan.mergeMovieFiles()
	owners := make(map[string]identity.Token)
	for key, slot := range prior {
		if key.Kind == state.Folder {
			token, _, ok := identity.ParseProviderID(key.Scope)
			if ok {
				owners[strings.ToLower(filepath.Join(SeriesRoot, slot.Slug))] = token
			}
		}
	}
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
	for i := range plan.Entries {
		e := &plan.Entries[i]
		title := filepath.Base(e.ItemDir)
		token := e.ItemToken()
		folderKey := state.SlotKey{Scope: ShowScope(e.ShokoGroupID, e.ShokoSeriesID), Kind: state.Folder}
		// An arriving namesake must not move an existing show. Reserve its
		// disambiguated slug too, so it survives the other show's removal.
		if collisions[strings.ToLower(e.ItemDir)] && (e.Kind != KindEpisode || prior[folderKey].Slug == "") {
			suffix := " " + identity.FormatMarkers(token)
			e.ItemDir = filepath.Join(e.MediaRoot, truncateBytes(title, maxNameBytes-len(suffix))+suffix)
			if e.Kind == KindEpisode {
				slot := plan.Slots[folderKey]
				slot.Slug = filepath.Base(e.ItemDir)
				plan.Slots[folderKey] = slot
			}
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
			title = fileTitle(title)
		case KindMovieExtra:
			dir = filepath.Join(dir, e.ExtraKind+"s")
			title = cleanSegment(cmp.Or(snapshot.Episodes[e.ShokoEpisodeID].Name, e.ExtraKind))
		}
		suffix += " " + identity.FormatMarkers(token) + cleanExtension(e.TargetPath)
		e.LogicalPath = filepath.Join(dir, cleanSegment(truncateBytes(title, maxNameBytes-len(suffix))+suffix))
	}
	for _, files := range movies {
		renderMovieParts(files, snapshot.Episodes, plan.bindings)
	}
}

// ShowTitleYear seeds the folder and supplies the year for Silo. Group
// titles win, with the same series selection as a fallback for blank names.
func ShowTitleYear(group shoko.Group, members []shoko.Series) (string, int) {
	title := strings.TrimSpace(group.Name)
	for _, id := range []int{pointerValue(group.IDs.PreferredSeries), group.IDs.MainSeries} {
		for _, s := range members {
			if id > 0 && s.IDs.ID == id {
				title = cmp.Or(title, strings.TrimSpace(s.Name))
				if year := s.AniDB.AirYear(); year > 0 {
					return title, year
				}
			}
		}
	}
	var first shoko.Series
	for _, s := range members {
		if first.IDs.ID == 0 || (s.AniDB.AirYear() > 0 && (first.AniDB.AirYear() == 0 || airedBefore(s, first))) {
			first = s
		}
	}
	return cmp.Or(title, strings.TrimSpace(first.Name)), first.AniDB.AirYear()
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

func cleanExtension(path string) string {
	ext := strings.Trim(filepath.Ext(strings.TrimRight(path, ". ")), ". ")
	if ext == "" {
		return ""
	}
	return "." + truncateBytes(cleanSegment(ext), 32)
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

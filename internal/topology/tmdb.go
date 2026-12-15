package topology

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Ari-03-inc/shokolo/internal/shoko"
	"github.com/Ari-03-inc/shokolo/internal/state"
)

// TMDBLayout is shared by the VFS and metadata readers. Multiple source
// series can contribute to a season, and one source episode can span slots.
type TMDBLayout struct {
	Show       shoko.TMDBShow
	Title      string
	Year       int
	Seasons    map[int]*TMDBSeason
	Episodes   map[Position]TMDBPlacement
	Additional map[EpisodeKey][]Position
}

type TMDBSeason struct {
	shoko.TMDBSeason
	SeriesIDs []int
	AirDate   string
}

type TMDBPlacement struct {
	Key     EpisodeKey
	Episode *shoko.TMDBEpisode
}

func specialSeries(s shoko.Series) bool {
	if s.AniDB != nil {
		switch strings.ToLower(strings.TrimSpace(s.AniDB.Type)) {
		case "ova", "special", "tvspecial", "musicvideo", "other":
			return true
		}
	}
	return false
}

// LocalizedTitle keeps Shoko's chosen title unless the requested language
// has a translation. Episode Groups often have no translations at all.
func LocalizedTitle(title string, titles []shoko.Title, language string) (string, string) {
	base := func(tag string) string {
		lang, _, _ := strings.Cut(strings.ToLower(tag), "-")
		return lang
	}
	var best shoko.Title
	if language != "" {
		for _, t := range titles {
			if strings.TrimSpace(t.Name) == "" || t.Synthesized || (!strings.EqualFold(t.Language, language) && (base(language) == "x" || base(t.Language) != base(language))) {
				continue
			}
			if best.Name == "" || t.Preferred {
				best = t
			}
			if t.Preferred {
				break
			}
		}
	}
	return cmp.Or(strings.TrimSpace(best.Name), strings.TrimSpace(title)), base(best.Language)
}

func (t *TMDBLayout) add(pos Position, key EpisodeKey, ep *shoko.TMDBEpisode, meta map[int]shoko.TMDBSeason, dates map[int]string) {
	t.Episodes[pos] = TMDBPlacement{key, ep}
	season := t.Seasons[pos.Season]
	if season == nil {
		season = &TMDBSeason{TMDBSeason: meta[pos.Season], AirDate: dates[pos.Season]}
		season.SeasonNumber = pos.Season
		t.Seasons[pos.Season] = season
	}
	if !slices.Contains(season.SeriesIDs, key.SeriesID) {
		season.SeriesIDs = append(season.SeriesIDs, key.SeriesID)
	}
}

// CompileTMDB also serves legacy ID requests before the first published crawl.
func (p Policy) CompileTMDB(id int, members []shoko.Series, episodes map[int][]shoko.Episode, b shoko.TMDBBundle) (GroupLayout, error) {
	l, _, err := reserve(p.PriorSlots).compileTMDB(fmt.Sprintf("tmdb:%d", id), members, episodes, b, p.TitleLanguage)
	return l, err
}

func (r reservations) compileTMDB(scope string, members []shoko.Series, episodes map[int][]shoko.Episode, b shoko.TMDBBundle, language string) (GroupLayout, []Diagnostic, error) {
	t := &TMDBLayout{
		Show: b.Show, Seasons: make(map[int]*TMDBSeason),
		Episodes:   make(map[Position]TMDBPlacement),
		Additional: make(map[EpisodeKey][]Position),
	}
	l := GroupLayout{TMDB: t, OrderedMembers: SeasonSeries(members), Positions: make(map[EpisodeKey]Position)}
	orderMembers(l.OrderedMembers, "release_date")
	main := l.MainSeries()
	title, _ := LocalizedTitle(b.Show.Title, b.Show.Titles, language)
	t.Title = cmp.Or(title, strings.TrimSpace(main.Name))
	t.Year = cmp.Or(shoko.DateYear(b.Show.FirstAiredAt), main.AniDB.AirYear())

	// Reserve the entire catalog, including episodes without local files.
	meta := make(map[int]shoko.TMDBSeason)
	dates := make(map[int]string)
	seasons := r.pool(state.SlotKey{Scope: scope, Kind: state.Season})
	specials := r.pool(state.SlotKey{Scope: scope, Kind: state.Special})
	realSeasons := make(map[int]bool)
	realSpecials := make(map[int]bool)
	for _, s := range b.Seasons {
		meta[s.SeasonNumber] = s
		if s.SeasonNumber > 0 {
			realSeasons[s.SeasonNumber] = true
		}
	}
	byID := make(map[int]*shoko.TMDBEpisode)
	for i := range b.Episodes {
		ep := &b.Episodes[i]
		n, num := ep.SeasonNumber, ep.EpisodeNumber
		if ep.ID <= 0 || ep.IsHidden || n < 0 || num <= 0 {
			continue
		}
		if existing := byID[ep.ID]; existing == nil || (ep.SeasonNumber == 0 && existing.SeasonNumber != 0) {
			byID[ep.ID] = ep
		}
		if n == 0 {
			realSpecials[num] = true
		} else {
			realSeasons[n] = true
		}
		if shoko.DateYear(ep.AiredAt) > 0 && (dates[n] == "" || ep.AiredAt < dates[n]) {
			dates[n] = ep.AiredAt
		}
	}
	for n := range realSeasons {
		seasons.taken[n] = true
		seasons.next = max(seasons.next, n+1)
	}
	maps.Copy(specials.taken, realSpecials)
	// A newly published TMDB coordinate overrides an older fallback pin.
	claim := func(key state.SlotKey, reserved map[int]bool) int {
		if reserved[r.slots[key].Number] {
			delete(r.slots, key)
		}
		return r.claim(key, 0)
	}

	// Append after the entire catalog, even when a link arrives later.
	// Only mapped targets count toward a series' dominant season.
	last := make(map[int]int)
	for _, ep := range byID {
		last[ep.SeasonNumber] = max(last[ep.SeasonNumber], ep.EpisodeNumber)
	}
	mapped := mappedEpisodes(l.OrderedMembers, episodes, b.XRefs, byID)
	var diagnostics []Diagnostic
	for _, series := range l.OrderedMembers {
		sid := series.IDs.ID
		eps := slices.Clone(episodes[sid])
		slices.SortFunc(eps, func(a, b shoko.Episode) int {
			return cmp.Or(cmp.Compare(naturalNumber(a), naturalNumber(b)), cmp.Compare(a.IDs.ID, b.IDs.ID))
		})
		var unmapped []shoko.Episode
		counts := make(map[int]int)
		dominant := 0
		regularMappedToSpecial := false
		for _, ep := range eps {
			key := EpisodeKey{sid, ep.IDs.ID}
			targets := mapped[key]
			for index, target := range targets {
				pos := Position{target.SeasonNumber, target.EpisodeNumber}
				if pos.Season > 0 {
					counts[pos.Season]++
					if dominant == 0 || counts[pos.Season] > counts[dominant] || (counts[pos.Season] == counts[dominant] && pos.Season < dominant) {
						dominant = pos.Season
					}
				} else if IsRegularEpisode(ep) {
					regularMappedToSpecial = true
				}
				if _, occupied := t.Episodes[pos]; occupied {
					diagnostics = append(diagnostics, Diagnostic{
						Code: "tmdb_episode_collision", SeriesID: sid, EpisodeID: key.EpisodeID, Severity: "warning",
						Message: fmt.Sprintf("%s S%02dE%02d already assigned, placing episode %d in Specials", scope, pos.Season, pos.Number, key.EpisodeID),
					})
					if index > 0 {
						// The episode is already linked via its primary slot;
						// skip emitting a colliding secondary symlink.
						continue
					}
					// Only the first binding owns the external episode IDs.
					pos = Position{Number: claim(state.SlotKey{Scope: scope, Kind: state.Special, ShokoID: key.EpisodeID}, realSpecials)}
					target = nil
				}
				if _, placed := l.Positions[key]; placed {
					t.Additional[key] = append(t.Additional[key], pos)
				} else {
					l.Positions[key] = pos
				}
				t.add(pos, key, target, meta, dates)
			}
			if len(targets) == 0 {
				unmapped = append(unmapped, ep)
			}
		}
		regular := numbers{taken: make(map[int]bool), next: 1}
		for _, ep := range unmapped {
			key := EpisodeKey{sid, ep.IDs.ID}
			var pos Position
			switch {
			case IsRegularEpisode(ep) && dominant > 0 && !specialSeries(series):
				last[dominant]++
				pos = Position{dominant, last[dominant]}
			case IsRegularEpisode(ep) && !regularMappedToSpecial && !specialSeries(series):
				n := claim(state.SlotKey{Scope: scope, Kind: state.Season, ShokoID: sid, OrderingGroup: "default"}, realSeasons)
				pos = Position{n, regular.take(naturalNumber(ep))}
			default:
				pos = Position{Number: claim(state.SlotKey{Scope: scope, Kind: state.Special, ShokoID: key.EpisodeID}, realSpecials)}
			}
			l.Positions[key] = pos
			t.add(pos, key, nil, meta, dates)
		}
	}
	if specials.next > maxSpecial {
		return GroupLayout{}, nil, fmt.Errorf("topology: %s exhausted all %d Season 0 numbers", scope, maxSpecial)
	}
	for _, n := range slices.Sorted(maps.Keys(t.Seasons)) {
		s := t.Seasons[n]
		if n > 0 {
			l.Seasons = append(l.Seasons, Season{SeriesID: s.SeriesIDs[0], Number: n, Name: s.Title})
		}
	}
	return l, diagnostics, nil
}

// Shoko cross-references carry the playback order for split episodes.
func mappedEpisodes(members []shoko.Series, episodes map[int][]shoko.Episode, xrefs []shoko.TMDBEpisodeXRef, byID map[int]*shoko.TMDBEpisode) map[EpisodeKey][]*shoko.TMDBEpisode {
	refs := make(map[int][]int)
	ordered := slices.Clone(xrefs)
	slices.SortFunc(ordered, func(a, b shoko.TMDBEpisodeXRef) int {
		return cmp.Or(cmp.Compare(a.Index, b.Index), cmp.Compare(a.TmdbEpisodeID, b.TmdbEpisodeID))
	})
	for _, x := range ordered {
		if x.AnidbEpisodeID > 0 && byID[x.TmdbEpisodeID] != nil {
			refs[x.AnidbEpisodeID] = append(refs[x.AnidbEpisodeID], x.TmdbEpisodeID)
		}
	}

	mapped := make(map[EpisodeKey][]*shoko.TMDBEpisode)
	for _, m := range members {
		for _, ep := range episodes[m.IDs.ID] {
			aid := ep.IDs.AniDB
			if aid == 0 && ep.AniDB != nil {
				aid = ep.AniDB.ID
			}
			ids := refs[aid]
			if len(ids) == 0 {
				ids = ep.IDs.TMDB.Episode
			}
			key := EpisodeKey{m.IDs.ID, ep.IDs.ID}
			for _, id := range ids {
				target := byID[id]
				if target == nil || slices.Contains(mapped[key], target) {
					continue
				}
				mapped[key] = append(mapped[key], target)
			}
		}
	}
	return mapped
}

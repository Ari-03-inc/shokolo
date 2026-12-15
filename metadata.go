package main

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Ari-03-inc/shokolo/internal/config"
	"github.com/Ari-03-inc/shokolo/internal/identity"
	"github.com/Ari-03-inc/shokolo/internal/shoko"
	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

// A show combines its member credits and ratings, with aliases from the main series.

// seriesDetails is what one series contributes beyond its own record. Each part
// is fetched separately, so a failed part is left out without losing the rest.
type seriesDetails struct {
	genres    []shoko.Tag
	cast      []shoko.Role
	tmdbShows []shoko.TMDBShow
	genresErr error
	castErr   error
	tmdbErr   error
}

const detailConcurrency = 8

func translationFields(cfg config.Connection) []string {
	var fields []string
	if cfg.TitleLanguage != "" {
		fields = append(fields, "Titles")
	}
	if cfg.OverviewLanguage != "" {
		fields = append(fields, "Overviews")
	}
	return fields
}

func fetchSeriesDetails(ctx context.Context, client *shoko.Client, members []shoko.Series, fields []string) []seriesDetails {
	details := make([]seriesDetails, len(members))
	limit := make(chan struct{}, detailConcurrency)
	var wg sync.WaitGroup
	for i, series := range members {
		wg.Add(1)
		go func(i, id int) {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			detail := &details[i]
			detail.genres, detail.genresErr = client.SeriesGenres(ctx, id)
			detail.cast, detail.castErr = client.SeriesCast(ctx, id)
			detail.tmdbShows, detail.tmdbErr = client.SeriesTMDBShows(ctx, id, fields...)
		}(i, series.IDs.ID)
	}
	wg.Wait()
	return details
}

// Merge each successful source independently across member series.
func addShowDetails(ctx context.Context, client *shoko.Client, item *pluginv1.MetadataItem, members []shoko.Series, mainSeriesID int, now time.Time, cfg config.Connection) error {
	if len(members) == 0 {
		return nil
	}
	// Native layouts already have the show's translations, but each
	// member can still supply a stricter content rating.
	var fields []string
	if !strings.HasPrefix(item.ProviderId, "tmdb:") {
		fields = translationFields(cfg)
	}
	details := fetchSeriesDetails(ctx, client, members, fields)
	if err := ctx.Err(); err != nil {
		return err
	}

	item.FirstAirDate, item.LastAirDate, item.Status = showSchedule(members, now)
	item.Ratings = anidbRatings(members)
	main := mainSeries(members, mainSeriesID)
	item.TitleAliases = titleAliases(main)
	for i, member := range members {
		if len(fields) > 0 && member.IDs.ID == main.IDs.ID && len(details[i].tmdbShows) == 1 {
			show := details[i].tmdbShows[0]
			applyTranslations(item, show.Titles, show.Overviews, cfg)
		}
	}
	item.TitleAliasesComplete = len(item.TitleAliases) > 0

	addCredits(item, details)
	restricted := false
	for _, series := range members {
		restricted = restricted || (series.AniDB != nil && series.AniDB.Restricted)
	}
	item.ContentRating = contentRating(details, restricted)
	return nil
}

func addCredits(item *pluginv1.MetadataItem, details []seriesDetails) {
	for _, d := range details {
		logDetailError("genres", d.genresErr)
		logDetailError("cast and studios", d.castErr)
		logDetailError("content rating", d.tmdbErr)
	}
	item.Genres = genres(details)
	item.Studios = studios(details)
	item.People = people(details)
}

func logDetailError(field string, err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "shokolo: failed to fetch %s: %v\n", field, err)
	}
}

func mainSeries(members []shoko.Series, mainSeriesID int) shoko.Series {
	for _, series := range members {
		if series.IDs.ID == mainSeriesID {
			return series
		}
	}
	return members[0]
}

// startDate returns a Shoko date as YYYY-MM-DD. Daily servers can send a partial
// "YYYY" or "YYYY-MM", which becomes the first day of that period, as Shokofin
// reads it.
func startDate(value string) string {
	value = strings.TrimSpace(value)
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if date, err := time.Parse(layout, value); err == nil {
			return date.Format("2006-01-02")
		}
	}
	return ""
}

// endDate is startDate for the end of a period: a partial date becomes the last
// day of that period.
func endDate(value string) string {
	value = strings.TrimSpace(value)
	if date, err := time.Parse("2006-01-02", value); err == nil {
		return date.Format("2006-01-02")
	}
	if date, err := time.Parse("2006-01", value); err == nil {
		return date.AddDate(0, 1, -1).Format("2006-01-02")
	}
	if date, err := time.Parse("2006", value); err == nil {
		return date.AddDate(1, 0, -1).Format("2006-01-02")
	}
	return ""
}

func seriesAirDate(series shoko.Series) string {
	if series.AniDB == nil {
		return ""
	}
	return startDate(series.AniDB.AirDate)
}

// showSchedule returns the show's first air date, last air date and status.
// The show is still running while any series is, and has a last air date only
// once every series has ended. Each series' state follows Shoko's own release
// status rule (AnidbReleaseStatus.Infer on daily servers), without its check of
// every episode's air date: a partial date has passed only once its whole
// period has, and a movie or single-episode series without an end date is
// finished once it has started.
func showSchedule(members []shoko.Series, now time.Time) (first, last, status string) {
	today := now.UTC().Format("2006-01-02")
	var airing, upcoming, ended int
	for _, series := range members {
		if series.AniDB == nil {
			continue
		}
		start := startDate(series.AniDB.AirDate)
		if start == "" {
			continue
		}
		if first == "" || start < first {
			first = start
		}
		started := endDate(series.AniDB.AirDate) <= today
		end := endDate(series.AniDB.EndDate)
		if end == "" && started && (strings.EqualFold(series.AniDB.Type, "Movie") || series.AniDB.EpisodeCount == 1) {
			end = start
		}
		switch {
		case !started:
			upcoming++
		case end != "" && end <= today:
			ended++
			if end > last {
				last = end
			}
		default:
			airing++
		}
	}
	switch {
	case airing > 0 || (upcoming > 0 && ended > 0):
		return first, "", "returning"
	case upcoming > 0:
		return first, "", "upcoming"
	case ended > 0:
		return first, last, "ended"
	}
	return first, "", ""
}

// anidbRatings averages the AniDB scores of the show's series, as Shokofin
// does, on Silo's 0-100 scale. Silo shows it once an administrator enables the
// AniDB rating source the manifest declares.
func anidbRatings(members []shoko.Series) *structpb.Struct {
	var total float64
	var votes int64
	var count int
	for _, series := range members {
		if series.AniDB == nil || series.AniDB.Rating == nil {
			continue
		}
		rating := series.AniDB.Rating
		if rating.Value <= 0 || rating.MaxValue <= 0 {
			continue
		}
		total += math.Min(rating.Value/rating.MaxValue, 1) * 100
		votes += max(rating.Votes, 0)
		count++
	}
	if count == 0 {
		return nil
	}
	source := map[string]any{"score": math.Round(total/float64(count)*100) / 100}
	if votes > 0 {
		source["votes"] = float64(votes)
	}
	ratings, err := structpb.NewStruct(map[string]any{"sources": map[string]any{"anidb": source}})
	if err != nil {
		return nil
	}
	return ratings
}

// setTitleLanguage marks the show's title as being in the library's language.
// The title is Shoko's name for the group or series, which follows Shoko's own
// language settings. Without a language, Silo instead shows the first alias in
// the library's language, which is often an AniDB synonym or abbreviation such
// as "AoT". The original title becomes the AniDB main title.
func setTitleLanguage(item *pluginv1.MetadataItem, language string, series shoko.Series) {
	if base := baseLanguage(language); base != "" && item.TitleLanguage == "" && strings.TrimSpace(item.Title) != "" {
		item.TitleLanguage = base
	}
	if series.AniDB == nil {
		return
	}
	for _, title := range series.AniDB.Titles {
		if strings.EqualFold(title.Type, "main") && strings.TrimSpace(title.Name) != "" {
			item.OriginalTitle = strings.TrimSpace(title.Name)
			item.OriginalLanguage = baseLanguage(aliasLanguage(title.Language))
			return
		}
	}
}

// baseLanguage reduces a language tag such as "en-US" or "ja-Latn" to its base
// language.
func baseLanguage(tag string) string {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(tag)), "-")
	base, _, _ = strings.Cut(base, "_")
	return base
}

// aliasKindOrder lists official titles first, so a client that shows the first
// alias in a language shows the official one rather than a synonym.
var aliasKindOrder = map[string]int{"localized": 0, "original": 1, "alternate": 2}

// titleAliases turns the main series' AniDB titles into Silo aliases, official
// titles first.
func titleAliases(series shoko.Series) []*pluginv1.TitleAlias {
	if series.AniDB == nil {
		return nil
	}
	seen := make(map[string]struct{})
	var aliases []*pluginv1.TitleAlias
	for _, title := range series.AniDB.Titles {
		name := strings.TrimSpace(title.Name)
		var kind string
		switch strings.ToLower(title.Type) {
		case "main":
			kind = "original"
		case "official":
			kind = "localized"
		case "kanjireading":
			continue // a reading aid, not a title
		default:
			kind = "alternate"
		}
		language := aliasLanguage(title.Language)
		key := strings.ToLower(name) + "\x00" + language + "\x00" + kind
		if _, duplicate := seen[key]; name == "" || duplicate {
			continue
		}
		seen[key] = struct{}{}
		aliases = append(aliases, &pluginv1.TitleAlias{Title: name, Language: language, Kind: kind})
	}
	sort.SliceStable(aliases, func(i, j int) bool {
		return aliasKindOrder[aliases[i].GetKind()] < aliasKindOrder[aliases[j].GetKind()]
	})
	return aliases
}

// aliasLanguage maps AniDB's private language codes to BCP 47. Romanized
// titles keep their language with a Latin script, which Silo reduces to the
// base language.
func aliasLanguage(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	switch code {
	case "x-jat":
		return "ja-Latn"
	case "x-kot":
		return "ko-Latn"
	case "x-zht":
		return "zh-Latn"
	case "x-tht":
		return "th-Latn"
	case "", "x-other", "x-unk", "unk":
		return ""
	}
	return code
}

// genres is the union of the tags Shoko classifies as genres, without the
// "18 restricted" flag, which AniDB files under genres.
func genres(details []seriesDetails) []string {
	seen := make(map[string]struct{})
	var result []string
	for _, detail := range details {
		for _, tag := range detail.genres {
			name := strings.ToLower(strings.TrimSpace(tag.Name))
			if _, duplicate := seen[name]; name == "" || name == "18 restricted" || duplicate {
				continue
			}
			seen[name] = struct{}{}
			result = append(result, titleCase(name))
		}
	}
	return result
}

func titleCase(value string) string {
	words := strings.Fields(value)
	for i, word := range words {
		runes := []rune(word)
		runes[0] = unicode.ToUpper(runes[0])
		words[i] = string(runes)
	}
	return strings.Join(words, " ")
}

// studios are the animation studios credited on the show's series, without
// production committees, as Shokofin filters them.
func studios(details []seriesDetails) []string {
	seen := make(map[string]struct{})
	var result []string
	for _, detail := range details {
		for _, role := range detail.cast {
			name := strings.TrimSpace(role.Staff.Name)
			if role.RoleName != "Studio" || name == "" || (role.Staff.Type != "" && role.Staff.Type != "Company") {
				continue
			}
			key := strings.ToLower(name)
			if _, duplicate := seen[key]; duplicate || strings.Contains(key, "seisaku iinkai") {
				continue
			}
			seen[key] = struct{}{}
			result = append(result, name)
		}
	}
	return result
}

// personKinds maps Shoko staff roles to the credit kinds sent to Silo.
var personKinds = map[string]string{
	"Actor":             "actor",
	"Director":          "director",
	"SeriesComposer":    "writer",
	"SourceWork":        "creator",
	"Music":             "composer",
	"Producer":          "producer",
	"CharacterDesign":   "character_designer",
	"AnimationDirector": "director",
	"ArtDirector":       "art_director",
	"Screenplay":        "writer",
	"Staff":             "staff",
}

// characterRank orders voice actors from main to background characters.
var characterRank = map[string]int{
	"Main Character":       0,
	"Minor Character":      1,
	"Background Character": 2,
	"Cameo":                3,
}

func people(details []seriesDetails) []*pluginv1.PersonRecord {
	type credit struct {
		record *pluginv1.PersonRecord
		rank   int
	}
	var credits []credit
	seen := make(map[string]struct{})
	for _, detail := range details {
		for _, role := range detail.cast {
			kind, known := personKinds[role.RoleName]
			name := strings.TrimSpace(role.Staff.Name)
			if !known || name == "" {
				continue
			}
			character := ""
			if role.Character != nil {
				character = strings.TrimSpace(role.Character.Name)
			}
			personKey := strings.ToLower(name)
			if role.Staff.ID != nil && *role.Staff.ID > 0 {
				personKey = "id:" + strconv.Itoa(*role.Staff.ID)
			}
			key := kind + "\x00" + personKey + "\x00" + strings.ToLower(character)
			if _, duplicate := seen[key]; duplicate {
				continue
			}
			seen[key] = struct{}{}
			rank, ranked := characterRank[role.RoleDetails]
			if !ranked {
				rank = len(characterRank)
			}
			record := &pluginv1.PersonRecord{Name: name, Kind: kind, Character: character}
			if image := role.Staff.Image; image != nil && image.Available && !image.Disabled {
				record.PhotoPath = imagePath(*image)
			}
			credits = append(credits, credit{record: record, rank: rank})
		}
	}
	sort.SliceStable(credits, func(i, j int) bool { return credits[i].rank < credits[j].rank })
	records := make([]*pluginv1.PersonRecord, len(credits))
	for i, credit := range credits {
		credit.record.SortOrder = int32(i)
		records[i] = credit.record
	}
	return records
}

// usContentRatingAge orders the US ratings by the age Silo reads from them.
// Only ratings in this list are sent, because Silo hides any title whose
// rating it cannot read from every viewer with an age limit.
var usContentRatingAge = map[string]int{
	"TV-Y": 0, "TV-G": 0, "G": 0, "TV-Y7": 7, "TV-PG": 8, "PG": 8,
	"PG-13": 13, "TV-14": 14, "R": 17, "TV-MA": 17, "NC-17": 18,
}

// contentRating is the strictest US rating of the show's linked TMDB shows. A
// series AniDB marks restricted makes the whole show 18+.
func contentRating(details []seriesDetails, restricted bool) string {
	if restricted {
		return "18+"
	}
	var best string
	for _, detail := range details {
		for _, show := range detail.tmdbShows {
			best = strictestUSRating(best, show.ContentRatings)
		}
	}
	return best
}

func strictestUSRating(best string, ratings []shoko.ContentRating) string {
	bestAge, known := usContentRatingAge[best]
	if !known {
		best, bestAge = "", -1
	}
	for _, rating := range ratings {
		value := strings.ToUpper(strings.TrimSpace(rating.Rating))
		age, known := usContentRatingAge[value]
		if known && strings.EqualFold(rating.Country, "US") && age > bestAge {
			best, bestAge = value, age
		}
	}
	return best
}

// Shoko omits alternate TMDB translations from its normal episode list.
// Ask only for linked episodes that still need a configured language.
func fillEpisodeTranslations(ctx context.Context, client *shoko.Client, ep shoko.Episode, r *pluginv1.EpisodeRecord, cfg config.Connection) {
	needTitle := cfg.TitleLanguage != "" && !languageMatches(r.TitleLanguage, cfg.TitleLanguage)
	needOverview := cfg.OverviewLanguage != "" && r.OverviewLanguage == ""
	if (!needTitle && !needOverview) || (len(ep.IDs.TMDB.Episode) == 0 && len(ep.TMDBEpisodes()) == 0) {
		return
	}
	translations, err := client.EpisodeTranslations(ctx, ep.IDs.ID)
	if err != nil {
		logDetailError("episode translations", err)
		return
	}
	for _, tmdb := range translations {
		if needTitle {
			if title, lang := bestTitle(tmdb.Titles, cfg.TitleLanguage); title != "" {
				r.Title, r.TitleLanguage = title, lang
				needTitle = false
			}
		}
		if needOverview {
			if overview, lang := localizedOverview("", tmdb.Overviews, cfg.OverviewLanguage); lang != "" {
				r.Overview, r.OverviewLanguage = overview, lang
				needOverview = false
			}
		}
	}
}

func episodeRecord(season, number int, episode shoko.Episode, cfg config.Connection) *pluginv1.EpisodeRecord {
	ids := identity.Token{EpisodeID: episode.IDs.ID, SeriesID: episode.IDs.ParentSeries}.ProviderIDs()
	if cfg.EmitExternalEpisodeIDs {
		ids = episodeIDs(episode)
	}
	linked := episode.TMDBEpisodes()
	title, language := resolveTitle(episode, linked, cfg.TitleLanguage)
	overview, overviewLanguage := localizedOverview(episode.Description, episode.Overviews, cfg.OverviewLanguage)
	for _, tmdb := range linked {
		if overviewLanguage != "" {
			break
		}
		overview, overviewLanguage = localizedOverview(episode.Description, tmdb.Overviews, cfg.OverviewLanguage)
	}
	record := &pluginv1.EpisodeRecord{
		SeasonNumber:     int32(season),
		EpisodeNumber:    int32(number),
		Title:            title,
		TitleLanguage:    language,
		Overview:         overview,
		OverviewLanguage: overviewLanguage,
		Runtime:          episode.RuntimeMinutes(),
		StillPath:        episodeStill(episode.Images),
		ProviderId:       identity.FormatProviderID("episode", episode.IDs.ID),
		ProviderIds:      idsStruct(ids),
	}
	if episode.AniDB != nil {
		record.AirDate = startDate(episode.AniDB.AirDate)
	}
	// Silo stores TMDB and IMDb scores for episodes, so AniDB's episode score
	// has nowhere to go.
	for _, tmdb := range linked {
		rating := tmdb.UserRating
		if rating == nil || rating.Value <= 0 || rating.MaxValue <= 0 {
			continue
		}
		if ratings, err := structpb.NewStruct(map[string]any{"tmdb": math.Min(rating.Value/rating.MaxValue, 1) * 10}); err == nil {
			record.Ratings = ratings
			break
		}
	}
	return record
}

// placeholderEpisodeTitle matches the names AniDB gives episodes whose real
// title it does not know yet, such as "Episode 12" or "TBA".
var placeholderEpisodeTitle = regexp.MustCompile(`(?i)^\s*((?:episode|special|ova|credits?|trailer|folge)\s*s?\d+(?:\.\d+)?|第\s*[0-9０-９]+\s*話|tba|tbd|to be announced)\s*$`)

// synthesizedEpisodeName reports whether Shoko made the episode's name up.
// Daily servers drop AniDB's generic titles, such as "Episode 5", and name an
// episode left with no title in the first language of the episode title
// settings, such as "第5話" or "Folge 5", which no pattern can know. Such an
// episode has no AniDB titles at all, unless a Shoko user named it. Stable
// servers keep AniDB's generic titles, so placeholderEpisodeTitle finds them.
func synthesizedEpisodeName(episode shoko.Episode) bool {
	if episode.HasCustomName || episode.AniDB == nil {
		return false
	}
	for _, title := range episode.AniDB.Titles {
		if title.Synthesized && title.Name == episode.Name {
			return true
		}
	}
	return len(episode.AniDB.Titles) == 0
}

func episodeTitle(episode shoko.Episode) string {
	title, _ := resolveTitle(episode, episode.TMDBEpisodes(), "")
	return title
}

// Combine titles only for file-scoped requests. The individual episodes
// still have distinct names and identities in GetEpisodes.
func combinedTitle(span []int, episodes map[int]shoko.Episode, episodeID int, title, language string) string {
	if len(span) < 2 || !slices.Contains(span, episodeID) {
		return title
	}
	parts := make([]string, 0, len(span))
	for _, id := range span {
		name := title
		if id != episodeID {
			ep := episodes[id]
			name, _ = resolveTitle(ep, ep.TMDBEpisodes(), language)
		}
		if !usableTitle(name) {
			return title
		}
		parts = append(parts, name)
	}
	return strings.Join(slices.Compact(parts), " / ")
}

func usableTitle(s string) bool {
	return strings.TrimSpace(s) != "" && !placeholderEpisodeTitle.MatchString(s)
}

func languageMatches(code, preferred string) bool {
	return strings.EqualFold(code, preferred) || (baseLanguage(code) != "x" && baseLanguage(code) == baseLanguage(preferred))
}

// Pick from the requested language first. Within a language Shoko's
// preferred title takes precedence over official, main and alternate titles.
func bestTitle(titles []shoko.Title, language string) (string, string) {
	best, rank := shoko.Title{}, 0
	for _, t := range titles {
		if t.Synthesized || !usableTitle(t.Name) || (language != "" && !languageMatches(t.Language, language)) {
			continue
		}
		score := 1
		switch {
		case t.Preferred:
			score = 4
		case strings.EqualFold(t.Type, "Official"):
			score = 3
		case strings.EqualFold(t.Type, "Main"):
			score = 2
		}
		if score > rank {
			best, rank = t, score
		}
	}
	return strings.TrimSpace(best.Name), baseLanguage(aliasLanguage(best.Language))
}

func resolveTitle(ep shoko.Episode, linked []shoko.TMDBEpisode, language string) (string, string) {
	var titles []shoko.Title
	if ep.AniDB != nil {
		titles = ep.AniDB.Titles
	}
	if language != "" {
		if title, lang := bestTitle(titles, language); title != "" {
			return title, lang
		}
		for _, tmdb := range linked {
			if title, lang := bestTitle(tmdb.Titles, language); title != "" {
				return title, lang
			}
		}
	}
	name := strings.TrimSpace(ep.Name)
	if usableTitle(name) && !synthesizedEpisodeName(ep) {
		return name, ""
	}
	for _, tmdb := range linked {
		if usableTitle(tmdb.Title) {
			return strings.TrimSpace(tmdb.Title), ""
		}
		if title, lang := bestTitle(tmdb.Titles, ""); title != "" {
			return title, lang
		}
	}
	if title, lang := bestTitle(titles, ""); title != "" {
		return title, lang
	}
	return name, ""
}

func localizedOverview(fallback string, options []shoko.Overview, language string) (string, string) {
	if language != "" {
		for _, o := range options {
			if languageMatches(o.Language, language) && strings.TrimSpace(o.Value) != "" {
				return sanitizeDescription(o.Value), baseLanguage(o.Language)
			}
		}
	}
	return sanitizeDescription(fallback), ""
}

func localizeSeries(item *pluginv1.MetadataItem, series shoko.Series, cfg config.Connection) {
	var titles []shoko.Title
	if series.AniDB != nil {
		titles = series.AniDB.Titles
	}
	applyTranslations(item, titles, series.Overviews, cfg)
}

func applyTranslations(item *pluginv1.MetadataItem, titles []shoko.Title, overviews []shoko.Overview, cfg config.Connection) {
	if cfg.TitleLanguage != "" {
		if title, lang := bestTitle(titles, cfg.TitleLanguage); title != "" {
			item.Title, item.TitleLanguage = title, lang
		}
	}
	if cfg.OverviewLanguage != "" {
		if overview, lang := localizedOverview("", overviews, cfg.OverviewLanguage); lang != "" {
			item.Overview, item.OverviewLanguage = overview, lang
		}
	}
}

// episodeStill picks an episode's still. Stable servers list stills as
// thumbnails. Daily servers have one image per episode, its backdrop, while a
// stable episode's backdrops are the series' fan art, so backdrops are only
// used when they come from a daily server.
func episodeStill(images shoko.Images) string {
	if still := selectImage(images.Thumbnails); still != nil {
		return imagePath(*still)
	}
	if backdrop := selectImage(images.Backdrops); backdrop != nil && shokoImageUUIDPattern.MatchString(backdrop.UID) {
		return imagePath(*backdrop)
	}
	return ""
}

// AniDB descriptions carry BBCode and link markup and trailing source and note
// lines. The patterns follow Shokofin's description cleaner.
var (
	descriptionLink         = regexp.MustCompile(`https?://[^\s\[\]]+ \[([^\]]+)\]|\[url=[^\]]+\]([^\[]*)\[/url\]`)
	descriptionSpoiler      = regexp.MustCompile(`(?is)\[spoiler(?:="?[^"\]]*"?)?\](.*?)\[/spoiler\]`)
	descriptionBBCode       = regexp.MustCompile(`(?i)\[/?[ibu]\]`)
	descriptionMiscLine     = regexp.MustCompile(`(?m)^\*[^\n]*$|\n-{3,6}\s*`)
	descriptionSourceLine   = regexp.MustCompile(`(?im)^[ \t]*[\(\[]?sources?\s*:[^\n]*$`)
	descriptionSourceInline = regexp.MustCompile(`(?i)\s*[\(\[]sources?\s*:[^\)\]\n]*[\)\]]`)
	descriptionSummaryLine  = regexp.MustCompile(`\nSummary(?::| by| written by| of the previous)[^\n]*`)
	descriptionNote         = regexp.MustCompile(`(?m)(?:^|\* ?)Note(?: [1-9][0-9]?)?:`)
	descriptionEmptyBracket = regexp.MustCompile(`\[\s*\]|\(\s*\)|\{\s*\}`)
	descriptionBlankLines   = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)
)

func sanitizeDescription(value string) string {
	value = strings.ReplaceAll(strings.ReplaceAll(value, "\r\n", "\n"), "\r", "\n")
	value = descriptionLink.ReplaceAllString(value, "$1$2")
	value = descriptionSpoiler.ReplaceAllString(value, "$1")
	value = descriptionBBCode.ReplaceAllString(value, "")
	if match := descriptionNote.FindStringIndex(value); match != nil {
		value = value[:match[0]]
	}
	value = descriptionMiscLine.ReplaceAllString(value, "")
	value = descriptionSourceLine.ReplaceAllString(value, "")
	value = descriptionSourceInline.ReplaceAllString(value, "")
	value = descriptionSummaryLine.ReplaceAllString(value, "")
	value = descriptionEmptyBracket.ReplaceAllString(value, "")
	value = descriptionBlankLines.ReplaceAllString(value, "\n\n")
	return strings.TrimSpace(value)
}

// Only a unique movie link identifies this film. TV IDs on the same series
// belong to a different catalog item.
func movieIDs(series shoko.Series) map[string]string {
	ids := identity.Token{MovieID: series.IDs.ID, SeriesID: series.IDs.ID, AniDBAnimeID: series.AnimeID()}.ProviderIDs()
	if mal := series.IDs.MAL; len(mal) == 1 && mal[0] > 0 {
		ids["mal"] = strconv.Itoa(mal[0])
	}
	if movies := series.IDs.TMDB.Movie; len(movies) == 1 && movies[0] > 0 {
		ids["tmdb"] = strconv.Itoa(movies[0])
	}
	if len(series.IDs.IMDB) == 1 && len(series.IDs.TMDB.Movie) <= 1 {
		ids["imdb"] = series.IDs.IMDB[0]
	}
	return ids
}

func movieMetadata(ctx context.Context, client *shoko.Client, series shoko.Series, language string, cfg config.Connection) (*pluginv1.MetadataItem, error) {
	item := seriesMetadata(series, "movie")
	item.ReleaseDate = seriesAirDate(series)
	item.Ratings = anidbRatings([]shoko.Series{series})
	item.TitleAliases = titleAliases(series)
	item.TitleAliasesComplete = len(item.TitleAliases) > 0
	setTitleLanguage(item, language, series)

	var d seriesDetails
	d.genres, d.genresErr = client.SeriesGenres(ctx, series.IDs.ID)
	d.cast, d.castErr = client.SeriesCast(ctx, series.IDs.ID)
	addCredits(item, []seriesDetails{d})
	movies, err := client.SeriesTMDBMovies(ctx, series.IDs.ID, translationFields(cfg)...)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		logDetailError("TMDB movie details", err)
		movies = nil
	}
	var ratings []shoko.ContentRating
	for _, movie := range movies {
		if len(series.IDs.TMDB.Movie) == 1 && movie.ID != series.IDs.TMDB.Movie[0] {
			continue
		}
		ratings = append(ratings, movie.ContentRatings...)
		if len(movies) != 1 || len(series.IDs.TMDB.Movie) > 1 {
			continue
		}
		item.Title = cmp.Or(item.Title, movie.Title)
		item.OriginalTitle = cmp.Or(item.OriginalTitle, item.Title)
		item.Overview = cmp.Or(item.Overview, sanitizeDescription(movie.Overview))
		item.Runtime = movie.Runtime
		applyTranslations(item, movie.Titles, movie.Overviews, cfg)
		date, _, _ := strings.Cut(movie.ReleasedAt, "T")
		item.ReleaseDate = cmp.Or(startDate(date), item.ReleaseDate)
		if item.ReleaseDate != "" {
			item.Year = int32(positiveID(item.ReleaseDate[:4]))
		}
		addTMDBRating(item, movie.UserRating)
	}
	localizeSeries(item, series, cfg)
	item.ContentRating = strictestUSRating("", ratings)
	if series.AniDB != nil && series.AniDB.Restricted {
		item.ContentRating = "18+"
	}
	return item, nil
}

// Silo stores the top-level TMDB rating out of ten and source scores out of 100.
func addTMDBRating(item *pluginv1.MetadataItem, rating *shoko.Rating) {
	if rating == nil || rating.MaxValue <= 0 || rating.Value <= 0 {
		return
	}
	score := 10 * math.Min(rating.Value/rating.MaxValue, 1)
	source := map[string]any{"score": math.Round(score*1000) / 100}
	if rating.Votes > 0 {
		source["votes"] = rating.Votes
	}
	sources, _ := item.Ratings.AsMap()["sources"].(map[string]any)
	if sources == nil {
		sources = map[string]any{}
	}
	sources["tmdb"] = source
	item.Ratings, _ = structpb.NewStruct(map[string]any{"sources": sources, "tmdb": score})
}

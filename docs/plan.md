# Shokolo Master Plan & v0.9.0 Codebase Audit

Shokolo builds on the imported [Crowquillx ShokoAnime VFS v0.9.0](https://github.com/crowquillx/silo-shoko-plugin/tree/596f21792aa5f50a314d7878df4ae9aba33f0f4a) codebase to turn Silo Server into a true **Shokofin-class anime media server**: Shoko Server remains the single source of truth for file matching, movies vs. TV series, season/episode ordering, metadata, artwork, and watch state.

---

## 1. What Auditing Crowquillx v0.9.0 Revealed

Importing v0.9.0 and auditing every package line by line changed the scope of the plan. We get a huge head start on plumbing, but we also uncovered serious hidden bugs and single-root TV assumptions that must be fixed before running Shokolo unattended on a real library.

### What v0.9.0 Already Does Well (Reuse)
- **Shoko 5 + 6 client foundations** ([`internal/shoko/client.go`](../internal/shoko/client.go)): auto-detects `/ManagedFolder` vs `/ImportFolder`, decodes v6 location preferences, and handles v6 UUID vs v5 image identifiers.
- **Resumable step-budgeted crawl & VFS link safety** ([`internal/reconcile/engine.go`](../internal/reconcile/engine.go), [`internal/vfs/reconciler.go`](../internal/vfs/reconciler.go)): survives Silo's ~10s scheduled-task timeout, confines link targets to `AllowedSourceRoots`, verifies exact symlink targets before removal, and uses `TrustUnchanged` for O(changed) incremental updates.
- **Live SignalR watcher & Autoscan integration** ([`internal/signalr/client.go`](../internal/signalr/client.go), [`internal/live/`](../internal/live/)): debounces Shoko 5/6 events, emits changed paths through `scan_source.v1`, and integrates with the optional `shoko-season-posters` companion.
- **Intro/outro/recap/preview markers** ([`markers.go`](../markers.go), [`internal/introdb/`](../internal/introdb/), [`internal/animap/`](../internal/animap/)): full TheIntroDB v4 client with rate limiting, singleflight caching, and automated `animap.json` sync + SHA-256 verification.
- **Per-profile watch sync & S3 image store** ([`watchsync.go`](../watchsync.go), [`internal/imagestore/store.go`](../internal/imagestore/store.go)): encrypted per-profile credentials, additive scrobbling/import, and singleflight S3 presigned artwork delivery.
- **CI, cross-compilation & Sigstore provenance signing** ([`Makefile`](../Makefile), [`.github/workflows/release.yml`](../.github/workflows/release.yml)): builds verified binaries for `linux/amd64`, `linux/arm64`, `darwin/arm64` with `plugin.sigstore.json` attestations and catalog index generation.

### What Is Broken, Missing, or Risky in v0.9.0 (Must Fix)

| Area | Concrete Findings in Imported Codebase |
|---|---|
| **Movies & Dual-Root Traps** | Movies were deliberately removed in commit `1b99c2d2` (`KindMovie` does not exist; `movie_vfs_test.go` prohibits `Movies/`). `manifest.json:41` advertises `"movie": 1`, yet `Search`/`GetMetadata` let `GroupID` override `SeriesID` (`main.go:531,584`) and only run TV logic (`FirstAirDate`, `/TMDB/Show`). Adding `Movies/` + `Series/` naively breaks `topology/themes.go:47` (collapses all shows under `"Series"`), `live.go:577` (`describeShows`), `silocatalog/admin.go:149` (`type=series`), `reconciler.go:637` (`pruneDepth`), `main.go:1330` (`firstPoll`), `markers_animap.go:93` (skips non-`KindEpisode`), and `watchsync.go:249` (hardcodes `EPISODE` and ignores `TMDB.Movie`). |
| **Season Instability & Collisions** | Season numbers are purely positional from `/Group/{id}/Series` (`internal/topology/group.go:19-28`): adding a movie/prequel shifts subsequent seasons. Duplicate `GroupSeries` IDs aren't deduplicated; missing series silently dump regular episodes into `Season 00`. Season 0 math (`min(memberIndex,99)*1000 + offset + n`) collides at Credits ≥ 200, Parody ≥ 100, Other ≥ 100, or group size ≥ 100 (and can emit 6-digit numbers exceeding Silo's 5-digit parser). Shoko 6 `Ordering/preferred` is unimplemented. `plan.go:155-174` has an outer `seriesID` loop-mutation bug. |
| **Why *Yu Yu Hakusho* Showed `"Episode 1"`** | Four vectors identified: **(1) Silo external-ID uniqueness collision** — `episodeIDs()` (`main.go:1924-1942`) unconditionally emits `tmdb[0]`/`tvdb`/`imdb`, and Silo rejects duplicate episode external IDs when the same show exists in another library (leaving `"Episode N"` placeholders); **(2)** `MetadataEpisodes` sends comma-separated `includeDataFrom=AniDB,TMDB` (`client.go:560`); **(3)** single-episode `Client.Episode()` omits `TMDB` (`client.go:447`); **(4)** `episodeTitle()` (`metadata.go:512-523`) never falls back to `AniDB.Titles` when `Name` is a placeholder. |
| **Data-Safety & Crawl Wedge Bugs** | **No mass-deletion circuit breaker**: an empty/truncated Shoko response wipes the VFS. HTTP 200 empty-body / `null` responses decode as 0 files (`client.go:168,815`). Target validation failures delete existing symlinks *before* the `written == 0` guard (`reconciler.go:194-319`). `Episodes()` pagination stops early if Shoko caps page sizes (`client.go:462,481`). Any mid-crawl 404/403 permanently wedges `.shokoanime-crawl-state.json` (`engine.go:408-615`), causing `PollChanges` to spawn an infinite retry storm. |
| **Forced Writes to Source Media** | Theme sync (`internal/vfs/themes.go:301-336,528`) **actively writes into raw source folders** with hardlinks and has no opt-out flag. Corrupt `.shokoanime-themes.json` silently resets state and resurrects deleted themes back into source folders. Runs under the global VFS lock for up to 30 minutes. |
| **Autoscan Journal & Refresh Gaps** | Journal (`internal/vfs/journal.go`) lacks a `GenerationID` (recreated journals silently drop changes `1..N`), has no self-healing for a crash-truncated tail line (bricks all future reconciles/polls), uses wall-clock binary search vulnerable to NTP steps, and commits non-transactionally with the manifest. `refreshQueue` (`refreshqueue.go:121-128`) permanently drops failed Silo refreshes; `Sweep()` never triggers metadata-only refreshes after SignalR outages; `manifest.json` omits `stay_running: true`. |
| **Private-Network Artwork & Metadata Gaps** | `direct` artwork fails Silo's `netguard` private-IP guard without S3 or a public reverse proxy; local VFS artwork is unimplemented. Missing `sort_title` (`Group.SortName` is decoded but unused!), episode `runtime`, `MAL` IDs, verified 1:1 `Group` external IDs, movie `release_date`/`runtime`/MPAA ratings, language preferences, and `Season 00` → `"Specials"` on ungrouped series. |

---

## 2. Expanded Phased Roadmap

### Phase 0 — Rebrand, Identity Isolation & State Foundation
*Goal: Make Shokolo a clean, independent plugin with transactional local state that can run side-by-side with Crowquillx without collisions.*

1. **Distinct Plugin Identity & Packaging (`manifest.json`, `go.mod`, CI/release):**
   - Rename module, `plugin_id` (`shokolo.shoko`), `display_name` (`Shokolo`), `image_resolver` scheme (`shokolo://image/...`), capability IDs (`shokolo`, `shokolo_theintrodb`), and hidden state prefixes (`.shokolo-*`).
   - Set `"default_enabled": false` on `metadata_provider.v1` so non-anime libraries aren't queried unnecessarily; evaluate and enable `stay_running: true` so Silo doesn't idle-stop the SignalR watcher after 30 minutes.
   - Repoint `.github/workflows/release.yml` and `scripts/generate-repository-index.sh` to Shokolo's own release/catalog feed while preserving MIT + `animap` ODbL-1.0/DbCL-1.0 attribution notices.
2. **Decoupled Transactional State Store (SQLite WAL):**
   - Move lock, VFS manifest, Autoscan journal, crawl state, Shoko snapshot, persisted topology `SlotLedger`, theme state, and persistent refresh queue out of `VFSRoot` into a dedicated local plugin state directory backed by SQLite in WAL mode (zero-CGO pure-Go driver, e.g. `modernc.org/sqlite`).
   - Eliminates NFS/SMB `flock` hazards, stops rewriting/fsyncing 10–100 MB monolithic JSON snapshots on every SignalR event, removes dotfiles from media trees, enables atomic commits of manifest + journal + snapshot + slots, and makes dual-root VFS trivial.
3. **Unified Identity Codec (`internal/identity/token.go`):**
   - Make `internal/identity` the single source of truth for both filename markers (`[Shoko Group=G]`, `[Shoko Movie=S]`, `[Shoko Series=S]`, `[Shoko Episode=E]`, `[Shoko File=F]`, `[AniDB Anime=A]`) and typed provider IDs (`movie:<S>`, `group:<G>`, `series:<S>`, `episode:<E>`, `group:<G>:season:<N>`).
   - Parse basename first (preventing parent folder false positives) while maintaining backward compatibility with legacy v0.9.0 markers for smooth migration.

**Phase 0 Gate:** Binary builds with `CGO_ENABLED=0`, passes `go test`/`go vet`, installs cleanly alongside Crowquillx v0.9.0 in Silo with zero capability/scheme/catalog collisions, and persists state in SQLite WAL outside the VFS tree.

---

### Phase 1 — First-Class Movies & Dual-Root VFS (`Movies/` and `Series/`)
*Goal: Films appear as proper playable Movies in Silo Movies with full Shoko metadata; TV shows and sequels stay cleanly organized in Silo Series.*

1. **Deterministic Movie vs. Series Classification (`internal/topology/classify.go`):**
   - Classify `AniDB.Type == "Movie"` as `KindMovie` (whether standalone like *Your Name.* or part of a franchise group) and exclude films from TV season numbering so franchise sequels never shift.
   - Keep `TV`, `TVSeries`, `TVShort`, `OVA`, `Web`, `TVSpecial`, `Other`, and `MusicVideo` under `Series/` (a single-episode OVA stays TV unless explicitly overridden). Flag ambiguous types or movie-to-TV cross-references in structured diagnostics.
   - Route non-regular episodes on a Movie series (`Trailer`, `Credits`, `Special`, `Parody`, `Other`) into Silo-recognized movie extras folders (`trailers/`, `extras/`, `featurettes/`) as `KindMovieExtra`.
   - Handle multi-part movies (multiple regular episodes or split files with `Percentage` xrefs) with clean Silo part naming (`- pt1`, `- pt2`) by applying `fileTitle` before the suffix and sharing only item markers across the stack.
2. **Dual-Root VFS Layout (`Movies/` & `Series/`):**
   - Default to `<VFSRoot>/Movies/` and `<VFSRoot>/Series/` sub-roots (with optional separate `movies_vfs_root` / `series_vfs_root` overrides).
   - Single-file movie path: `Movies/<Movie Title> (<Year>)/<Movie Title> (<Year>) [Shoko Movie=<S>] [AniDB Anime=<A>] [Shoko Episode=<E>] [Shoko File=<F>]<ext>` (retaining franchise `ShokoGroupID` as collection metadata without triggering TV Group resolution).
   - Disambiguate colliding `<Title> (<Year>)` folders across distinct groups/series/movies automatically.
   - Add explicit `MediaRoot`, `ItemDir`, and `SeasonDir` fields on `topology.Entry` so no downstream code ever parses path depth via `parts[0]`.
3. **Full Movie Metadata & Shoko TMDB Movie Client:**
   - Extend `internal/shoko/` with `/Series/{id}/TMDB/Movie` and `/TMDB/Movie/{id}` support.
   - In `Search`, `GetMetadata`, and `GetImages`, prioritize `SeriesID` / `MovieSeriesID` over `GroupID` whenever `itemType == "movie"` or the token is a movie token.
   - Populate movie-native fields: `release_date`, `runtime`, MPAA `content_rating` from `/TMDB/Movie`, and verified 1:1 `tmdb` movie IDs (strictly preventing TVDB *show* IDs from leaking onto standalone movies).
4. **Fix All Single-Root / TV-Only Downstream Consumers:**
   - `vfs.Reconciler`: protect top-level `Movies/` and `Series/` roots from `pruneEmptyFolders`; compute `pruneDepth` from root depth.
   - `main.go:firstPoll`: emit sentinel paths inside *both* `Movies/` and `Series/` roots so Autoscan triggers both Silo libraries.
   - `live.go:describeShows` & `silocatalog/admin.go`: support `type=movie` lookup, paginated catalog search, `Entry.ItemDir` folder matching, and movie metadata refresh/retirement.
   - `markers_animap.go:93` & `markers.go:138`: accept `topology.KindMovie` and prefer verified `tmdb_id` for movie markers.
   - `watchsync.go:249`: emit `WATCH_SYNC_MEDIA_TYPE_MOVIE` with `TMDB.Movie` on inbound watch import, and ensure outbound movie scrobbling resolves all episodes from the committed plan for stacked movie links.

**Phase 1 Gate:** *Your Name.* scans into Silo Movies as a playable movie with Shoko synopsis, release date, runtime, MPAA rating, and poster (no Season 01 page). A franchise fixture `(TV S1, Movie, TV S2)` puts the Movie in Silo Movies and keeps TV S2 at `Season 02` across scan, refresh, and restart.

---

### Phase 2 — Stable TV Numbering, Shoko 6 `Ordering/preferred` & Rich Metadata
*Goal: Eliminate season shifts, Season 0 collisions, and generic `"Episode 1"` titles; honor every Shoko 6 custom ordering and enrich metadata across the board.*

1. **Persisted Cross-Series `SlotLedger` (`internal/topology/slots.go`):**
   - Persist `(ShowScope, ShokoSeriesID, OrderingGroupKey) → SeasonNumber` in SQLite.
   - Existing season slots never change when a new prequel, movie, OVA, or tag change arrives; newly added series append to the next free slot. Removed/hidden series leave tombstones so downstream seasons never shift and restoring a series reclaims its original slot.
   - Persist canonical show folder `(Title, Year)` slugs (preferring `Group.IDs.PreferredSeries` → `MainSeries` → earliest member) so adding an older series never renames the show folder and churns Silo catalog items.
2. **Shoko 6 `Ordering/preferred` Support (`internal/shoko/` + `internal/topology/`):**
   - Call `/Init/Version` on startup for explicit v5 vs v6 capability detection.
   - On Shoko 6, fetch `GET /api/v3/Series/{id}/Ordering/preferred` (and `/Ordering` as needed), joining episodes strictly via non-null `ShokoEpisodeID`.
   - Support multi-season preferred orders inside one series (consuming consecutive slots keyed by `(SeriesID, OrderingGroupID)`), preserve ordering-group season names in `SeasonTitles`, flag null `ShokoEpisodeID` entries in diagnostics, and deduplicate placed specials appearing in both regular and specials groups. Retain automatic AniDB fallback for Shoko 5.x.
3. **Collision-Free, Compact Season 0 Allocation:**
   - Replace the brittle `min(memberIndex,99)*1000 + 400/600/800/900` math with persisted `ShokoEpisodeID`-bound Season 0 slots (`1..99999`).
   - Natural `S00E01..N` for primary series AniDB `Special`s; monotonic collision-free slots for subsequent series' specials and `Credits`/`Trailer`/`Parody`/`Other`/missing-AniDB entries. Zero collisions at any scale, and Season 0 numbers never shift when seasons are reordered.
4. **Fix Generic Episode Titles (*Yu Yu Hakusho*) & Enrich Metadata:**
   - **External-ID safety:** Only emit verified 1:1 TMDB/TVDB/IMDb episode and series IDs (never blindly grab `[0]` on many-to-one links). Add an optional `emit_external_episode_ids` config toggle (can be disabled during side-by-side staging trials so existing Silo libraries don't cause external-ID uniqueness collisions that leave `"Episode 1"` placeholders!).
   - **Title resolution pipeline:** Send repeated `includeDataFrom=AniDB&includeDataFrom=TMDB` query params, add `TMDB` to single-episode `Client.Episode()`, add `AniDB.Titles` fallback (respecting user title-language preferences) when `Episode.Name` is a placeholder or synthesized, widen placeholder regex for typed/localized generics, and support combined multi-episode titles when a single file spans contiguous episodes.
   - **High-value metadata additions:** Wire up `Group.SortName` → `sort_title`, `Episode.Duration` → `runtime`, `MAL` IDs, verified 1:1 `Group` external IDs, `CharacterDesign` + additional staff roles, resilient partial-failure merging (one failed member `/Tags` or `/Cast` call shouldn't drop the whole show's genres/cast), fix ungrouped `"Season 00"` → `"Specials"`, fix `plan.go` duplicate `GroupSeries` / missing-layout-S00 / outer-`seriesID`-mutation bugs, and add configurable `title_language`, `overview_language`, and Shoko filter / custom-tag inclusion & exclusion.

**Phase 2 Gate:** *Yu Yu Hakusho* episodes display real titles; a raw `S01E13.mkv` sequel file maps and plays as `S02E01` with sequel metadata; multi-season Shoko 6 preferred orders, duplicate specials, and `Special 401` + `Credit 1` produce zero collisions and stable slots across rebuilds.

---

### Phase 3 — Unattended Safety, Local Artwork & Live Sync Hardening
*Goal: Make Shokolo completely safe to run 24/7 with read-only source mounts, private-network artwork, and zero chance of accidental VFS wipes.*

1. **Catastrophic-Drop Protection & Crawl Reliability:**
   - Reject HTTP 200 empty-body / `null` responses in `shoko.Client.do` and `decodePage`.
   - Fix `Client.Episodes()` / `MetadataEpisodes()` pagination to respect `total`, fail `fetchFilePage` on premature empty pages, deduplicate `state.Files`, and confirm vanished files on full crawls.
   - Add a **mass-deletion circuit breaker** (abort before removing symlinks if a reconcile would drop >25% & >50 links, or 100% of a managed folder, unless explicitly overridden). Never remove an existing manifest symlink just because `targetValidator` failed on a transient mount error.
   - Fix the permanent full-crawl wedge: handle mid-crawl 404/403 gracefully with bounded retry + clear/backoff instead of looping `ErrCrawlPending` forever; narrow `IsHidden` so generic proxy/WAF 403s aren't treated as deletions.
2. **Read-Only Source Safety & Safe Theme Sync:**
   - Gate theme sync behind explicit config toggles: `theme_sync` (default `false`), and when enabled, default to **source → VFS read-only copy** (`theme_write_back` separately opt-in, never hardlinking writable VFS files to raw source files).
   - Move theme state to SQLite (fail loudly on errors instead of silently resurrecting deleted themes), decouple slow media-share I/O from the global VFS lock, and update `topology.ThemePairs` to use `Entry.ItemDir`/`Entry.SeasonDir`.
3. **Private-Network Local VFS Artwork (`image_mode: "local"`):**
   - Add a 4th artwork mode alongside `direct`, `public_url`, and `s3`: materialize Shoko posters, backdrops, logos, season posters (`Season NN/poster.jpg`), and episode stills directly into VFS folders (content-hashed to avoid redundant writes, honoring `shoko-season-posters` overrides) so Silo's local artwork reader loads them reliably on private LANs without `netguard` blocks, S3, or exposing Shoko publicly.
   - Also support unauthenticated public `Image.RemoteURL` fallback where Shoko exposes one.
4. **Autoscan Journal & Refresh Pipeline Hardening:**
   - Add a persistent `GenerationID` UUID to the journal (`<generation>:<sequence>` markers) so recreated/wiped roots always return `ErrUnusableMarker` and trigger a repair scan instead of silently skipping changes.
   - Commit manifest + journal + snapshot + slots atomically in one SQLite transaction; defer pruning of emptied directories until Silo polls past the removal sequence.
   - Persist pending Silo metadata refreshes in SQLite, retry transient 5xx/429/timeout failures with exponential backoff instead of dropping them, carry `batch.Refresh` across VFS apply retries, track `Watcher.Connected` goroutines cleanly, and hash key metadata/artwork fields so `Sweep()` and full crawls automatically push missed metadata-only edits after SignalR outages.

**Phase 3 Gate:** Simulated Shoko outage, empty-body HTTP 200, mid-crawl 404, unmounted drive, and journal reset leave existing symlinks intact and recover cleanly; source media mounts remain strictly read-only with unchanged mtimes/checksums; posters load on clients that cannot reach Shoko's LAN IP.

---

### Phase 4 — Shokofin-Class Power Features & Diagnostics
*Goal: Close the remaining usability gap with Shokofin so Shokolo is effortless to inspect, customize, and operate.*

1. **Sidecar Subtitles & External Audio Linking:**
   - Discover adjacent external subtitle (`.ass`, `.srt`, `.vtt`, `.sup`, `.mks`), external audio (`.mka`, `.flac`, `.ac3`), and font/chapter sidecars next to source videos and symlink them into the VFS with matching logical basenames (preserving language/forced/SDH tags so Silo binds them automatically).
2. **Flexible Library Structure Modes & Season Merging:**
   - Configurable `structure_mode`: `shoko_groups` (default), `anidb_anime` (1 AniDB entry = 1 show), and `tmdb` (TMDB show/season/movie hierarchy).
   - Configurable season ordering (`pinned_preferred`, `release_date`, `chronological`) and optional Shokofin-style season merging for users who prefer merged cours.
3. **Dry-Run Diff, Plan Preview & Admin Diagnostics (`http_routes.v1` + CLI):**
   - CLI `shokolo plan --dry-run --diff` and authenticated admin routes under `/api/v2/plugin-content/...` exposing:
     - Live SignalR connection, animap sync, and last reconcile status (replacing raw `.shokoanime-live-status.json` inspection).
     - Interactive preview of planned Movies vs. Series tree and diffs before committing policy or ordering changes.
     - Season-pinning `SlotLedger` viewer/editor (for intentional manual re-slotting).
     - Actionable review queue for undated shows, unmatched/ambiguous files, null `ShokoEpisodeID` entries, split/variation files, and broken links.
4. **Enhanced Multi-User Watch Sync:**
   - Complete two-way Movie + Episode watch sync per Silo profile.
   - Opt-in explicit unwatch propagation (`POST /api/v3/Episode/{id}/Watched/false`).
   - File-scoped resume progress sync (`PATCH /api/v3/File/{id}/Scrobble` in .NET ticks) strictly when the exact `Shoko File` ID is unambiguous (skipping multi-version ambiguity rather than guessing).
   - Optional user rating sync.

---

### Phase 5 — Migration, Cutover & Future Native Silo Integration
*Goal: Migrate smoothly from the live Crowquillx v0.9.0 setup without losing watch history, and keep the architecture ready for Silo's future native catalog API.*

1. **Crowquillx → Shokolo Migration Tooling:**
   - CLI config converter (`shokolo migrate-config`) and plan differ comparing the live Crowquillx VFS against Shokolo's dual-root plan — explicitly listing every film moving from Series → Movie.
   - Watch-history preservation / reconciliation step for movies whose Silo `content_id` changes when moving from Series to Movie (exporting watched state from Shoko/Silo before cutover and verifying re-import into the new Silo Movies library).
2. **Staged Cutover Playbook:**
   - Install Shokolo side-by-side in Silo with a fresh writable VFS root (e.g., `/media/shokolo-vfs`) and staging **Anime Movies (Shokolo)** + **Anime TV Shows (Shokolo)** libraries while keeping existing libraries untouched for instant rollback.
   - Run full-library comparison by Shoko file/episode ID, verify playback, metadata, artwork, and watch state, then retire the old Crowquillx library and uninstall Crowquillx.
3. **Long-Term Silo Ecosystem Readiness:**
   - **Franchise Collections / Box Sets:** Map Shoko parent/franchise groups (linking movies + TV series together) into Silo Collections once Silo's `RuntimeHost` or admin API exposes collection management.
   - **Native `catalog_source.v1` Renderer:** Keep `internal/topology` strictly renderer-independent so if Silo introduces declarative catalog sources and many-to-many file bindings, Shokolo can drop the symlink VFS without rewriting layout, classification, or pinning logic.

---

See the [research index](research-overview.md) for all Shoko API, Silo host, experiment, and multi-agent research traces.

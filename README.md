# Shokolo

**Shokolo builds on [`crowquillx/silo-shoko-plugin`](https://github.com/crowquillx/silo-shoko-plugin) v0.9.0.** Thank you to **Crowquillx**, whose work made Shokolo possible. The original MIT attribution is preserved in [LICENSE](LICENSE).

> [!IMPORTANT]
> This is an unofficial, community project. It is not affiliated with, endorsed by or supported by the Shoko or Silo projects. Please do not contact the Shoko or Silo maintainers about it. For bugs, questions or feature requests, [open an issue](https://github.com/Ari-03-inc/shokolo/issues) here, and pull requests are welcome.

Shokolo builds a virtual media library for Silo from Shoko’s TMDB links, groups and series. It links media files into a separate output directory and supplies metadata and artwork.

Shokolo supports Linux amd64, Linux arm64 and macOS arm64, and Shoko Server 5.x and 6.x, stable or daily. The plugin detects which one it is talking to, so upgrading Shoko, whether from 5.3.3 to 6.0 or from a daily build to stable, needs no configuration change.

## Install

1. In **Administration → Plugins → Catalog**, add [Shokolo’s release catalog](https://github.com/Ari-03-inc/shokolo/releases/latest/download/repository.json) and install **Shokolo**.
2. In **Installed**, open **Shokolo → Configure → Shokolo connection**:
   - **Shoko Server URL:** Base URL Silo can reach, e.g. `http://192.168.1.10:8111` or `http://shoko:8111` (any `/webui/...` or `/swagger/...` path pasted from a browser is stripped automatically).
   - **Artwork source:** Defaults to **Local VFS artwork** (`local`), which copies posters, fanart, logos, and episode thumbs into the VFS so private LAN / Docker Shoko servers work without hitting Silo's private-IP artwork guard.
   - **API key:** From **Shoko Web UI → Settings → API Keys**. The VFS holds what that Shoko user can see; a user with restricted tags omits tagged shows (`Reconcile Shokolo VFS` warns under `shoko_user` if restricted tags are active).
   - **VFS output root:** **Optional.** Leave blank to default to `$HOME/shokolo-vfs` — which is **`/config/silo/shokolo-vfs`** in Silo's standard Docker container (just like Shokofin stores its VFS under Jellyfin's `/config`). You don't need to create this folder manually; Shokolo creates it as long as its parent is writable by Silo.
   - **Local state directory:** **Optional.** Leave blank to persist SQLite state under `$XDG_STATE_HOME/shokolo/<root-hash>` or `$HOME/.local/state/shokolo/<root-hash>` (`/config/silo/.local/state/shokolo/...` in Docker).
   - **Managed-folder path map (JSON):** Map each Shoko numeric managed-folder ID (`GET /api/v3/ManagedFolder` on Shoko 6, `GET /api/v3/ImportFolder` on Shoko 5) to the path **as Silo sees it**:

```json
{"1": "/media/anime/shows", "2": "/media/anime/movies"}
```

3. Click **Check connection** (verifies Shoko, your API key, every mapped folder, writability of `VFS output root`, S3 if enabled, and Silo refresh settings if set), then click **Save config**.
4. Run **Reconcile Shokolo VFS** under **Server → Scheduled Tasks**. On a real library, the task hands heavy commits / local artwork downloads off to a background worker before Silo's ~10-second task RPC timeout; run it again (or check `GET /status`) to see completion. Schedule it daily as a repair sweep.
5. Create two typed libraries in **Libraries**:
   - **Anime Movies** (Movies) → `/config/silo/shokolo-vfs/Movies` (or `<vfs_root>/Movies`)
   - **Anime Shows** (TV / Series) → `/config/silo/shokolo-vfs/Series` (or `<vfs_root>/Series`)
   Enable the **Shokolo** metadata provider on both (it ships disabled by default so your non-anime libraries are untouched), and scan both libraries once the first reconcile finishes.
6. Enable Autoscan: open **Autoscan**, turn Autoscan on, add the **Shokolo VFS changes** source, and set Silo's **default poll interval** to 30–60 seconds. *(Silo requires enabling Autoscan in its own host settings; plugins cannot auto-enable it on your behalf.)*

### What is the VFS and how much disk space does it use?

Just like **Shokofin** on Jellyfin, Shokolo never moves, renames, or duplicates your anime video files (your `/media/anime/...` mounts can stay strictly read-only `:ro`). Instead, it fills `<vfs_root>/Movies` and `<vfs_root>/Series` with lightweight **symlinks (shortcuts)** pointing at your real files:

- **Video & subtitle symlinks:** Under **1 MB total** even for thousands of episodes — zero copied video data.
- **Local VFS artwork (`image_mode: local`):** Typically **~50–300 MB total** for cached posters, backdrops, logos, and episode thumbs across a ~1,500-episode library.
- **SQLite state (`state.db`):** Usually **a few MB to ~20 MB**.

### Common setup issues

- **`mkdir ...: no such file or directory` / permission denied on VFS root:** In Silo's Docker container, `/data` and `/media` are usually not writable; leave **VFS output root** blank (uses `/config/silo/shokolo-vfs`) or pick a path inside Silo's writable `/config/silo` volume. **Check connection** verifies this immediately before saving.
- **Pasting `http://.../webui/dashboard` into Shoko Server URL:** Handled automatically — Shokolo trims `/webui/...`, `/swagger/...`, and `/api/v3/...`.
- **Missing posters on LAN/Docker installs:** Use **Local VFS artwork** (now the default) so Silo doesn't block downloads from private IPs (`192.168.x.x`, `10.x.x.x`, Docker bridge networks).
- **Multi-season anime (`TMDB shows` vs. `Shoko groups`):** Shokolo defaults to **`TMDB shows`** (`structure_mode: tmdb`), which automatically groups sequels sharing a TMDB show (e.g., *Frieren* S1+S2, *Jujutsu Kaisen* S1–S3) into one show with clean `Season 01`, `Season 02`, `Season 03` folders — even on a default Shoko 6 install where each season lives in its own separate Shoko group (and falls back to Shoko groups / AniDB automatically if an entry isn't linked to TMDB). If you prefer **`Shoko groups`** mode, enable **Auto-Group Series** in Shoko (**Settings → Import → Relations**) and run **Actions → Recreate All Groups** (or group sequels manually in Shoko) so sequels share one Shoko group instead of creating separate `Season 01` folders.
- **Generic `"Episode 1"` titles during a side-by-side trial:** Silo enforces unique TMDB/TVDB/IMDb episode IDs across libraries. If you keep an older anime library alongside Shokolo temporarily, turn off **Emit external episode IDs** until you retire the old library.

## Local state and side-by-side installs

Use a fresh VFS output root for Shokolo, separate from any existing Crowquillx library. Shokolo has its own plugin ID (`shokolo.shoko`), image scheme (`shokolo://image/`), and provider IDs. It reads the original filename markers and leaves the original plugin’s state alone. Source folders can stay read-only. Only optional [theme write-back](#theme-songs) requires write access.

Set **Local state directory** (`state_dir`) to a persistent, writable absolute path on a local filesystem outside the VFS and media folders. Use one directory per VFS root, shared by the plugin and any bootstrap runs. By default Shokolo uses `$XDG_STATE_HOME/shokolo/<root-hash>` (or `$HOME/.local/state/shokolo/<root-hash>`, and `UserConfigDir/shokolo/state/<root-hash>` on macOS/Windows) and refuses to fall back to temporary storage. In containers, mount a persistent local volume here.

The directory holds `state.db` (SQLite in WAL mode), a reconcile lock and the optional `animap.json` cache. The database tracks owned symlinks, crawl progress, committed Shoko data, Autoscan changes, pending refreshes, artwork ownership, theme sync, live status and animap metadata. Keep this directory when upgrading. Deleting it loses link ownership and pending work.

The first Autoscan poll after a build requests a scan of both libraries. Later polls replay committed paths. If a marker belongs to an earlier database generation or its changes have expired, Shokolo requests a repair scan. Rebuilding the VFS alone preserves the journal. A pending crawl resumes in the background.

Ignored files are left out. A file marked as a variation is left out for any episode another file already covers, since it is another version of that episode. It is kept for an episode with no other file, such as the parts of one AniDB episode that is split across files and marked as variations to clear them from Shoko's release review.

A file Shoko knows in several places, such as hard links or a symbolic link and the file it leads to, gets one link in the VFS. It leads to an accessible copy in a mapped managed folder. On Shoko 6, which groups the places that are the same file, the plugin prefers the file itself to a symbolic link, whose target is a path as Shoko sees it and may not resolve where Silo reads the VFS, then a copy Shoko keeps rather than counts as a duplicate. When no copy is accessible, for example while a network share is down, the link keeps leading to where the file was, and the **Reconcile Shokolo VFS** task output warns about it. The task output lists up to 100 such warnings under `diagnostics` and counts all of them by message under `diagnostic_summary`.

## Live updates

The plugin listens to Shoko Server's events, as Shokofin does, so the VFS follows Shoko within seconds instead of waiting for the reconcile task:

- When Shoko matches a new file to episodes, removes a match, moves, renames or deletes a file, or marks it ignored or a variation, the plugin reads that file again from Shoko, with its series and group, and updates only the links that change. A file whose content Shoko already knows, such as one removed and added back, keeps its stored match and gets no match event, so it is read again when Shoko finishes hashing it. A new episode is in the VFS about 10 seconds after Shoko matches it, and in Silo at the Autoscan source's next poll.
- When a series' or episode's metadata changes, for example its episode type or number, the plugin reads that series again and moves its links if their names change.
- On Shoko 6, the plugin updates group metadata after a rename, moves links when a series changes groups and crawls everything after a group recreation. Shoko 5 sends no group events, so there a group change reaches the VFS with the next hourly check, described below.
- Events are gathered into one update once Shoko has been quiet for 10 seconds, or after a minute at most, so a large import does not update the VFS file by file.

Shoko does not replay events it sent while the plugin was not listening, and sends none for some changes. So once an hour, and when it connects again after losing the connection, the plugin checks the VFS against Shoko: it reads Shoko's file list and every group with its series, and updates the links of whatever differs. That finds new, moved and deleted files, renamed groups and series, and changes to group membership and episode ordering. With local artwork or Silo refreshes configured, the check also reads episode lists to catch metadata edits. A plugin that starts more than 10 minutes after the last update crawls the whole library once in the background instead. The **Reconcile Shokolo VFS** task still crawls everything each time it runs, to repair anything else, so it can run every few hours or daily rather than often.

An update that fails, for example because Shoko is busy importing, is tried again after 15 seconds and then at growing intervals up to 5 minutes. After six failures in a row the plugin crawls instead. Shoko 6 can turn its APIv3 off while it runs, and then answers every request with an empty 404. The plugin does not read that as every file, series and group being deleted: updates and crawls fail with an error that names APIv3, and the VFS stays as it is until APIv3 is back. When an update moves links that already existed, for example after an edit to a preferred episode order, the plugin asks Silo to refresh that show, if Silo refreshes are set up.

Updates apply to the data of the last full crawl, which Shokolo keeps in SQLite. An update checks only changed media links and scans each source directory once for enabled sidecars. If theme sync is enabled, it also checks the affected show and season folders. The reconcile task and the crawl a newly started plugin may run check every link, and remove show and season folders that an earlier update left empty. After upgrading from a version without live updates, or changing the managed-folder map, the plugin crawls once when it starts listening to have that data. A new output root is empty until the reconcile task builds it, as on first install.

Shokolo checks missing files individually before dropping them from a crawl. It blocks a run that would remove more than 50 links and more than 25% of the VFS, or every link in a managed folder that had at least five. Check Shoko access, filters, and folder mappings first. For an intentional purge, pass `{"force_mass_delete":true}` to one run of **Reconcile Shokolo VFS**. The override applies only to that run and its background continuation. Once Autoscan has established a cursor, empty folders stay until it acknowledges their removal batch and another full reconcile runs.

To turn live updates off, switch off **Follow Shoko changes live**. The VFS then changes only when the reconcile task runs. A new plugin process waits 30 seconds before it connects, so the short-lived one Silo starts to test a connection never does.

The **Reconcile Shokolo VFS** task reports connection status, events, changes, errors and refreshes under `live`. Running it starts a full crawl. Shokolo also saves the report in the `live_status` entry of `kv_state` at most every 15 seconds.

### Refreshing Silo

Silo fetches a show's metadata when it first scans it, and later only when asked. To have the plugin ask Silo to refresh a show when Shoko changes it, set **Silo server URL (for refreshes)** to a URL the plugin reaches Silo at, such as `http://localhost:8080`, and **Silo admin API key (for refreshes)** to an API key of a Silo administrator with no scope limits. Silo gives plugins no other way to start a refresh. The plugin then refreshes a show in Silo:

- when Shoko reports a change to the metadata of any of its series or episodes, from AniDB, TMDB or Shoko itself, or a changed link to TMDB or another provider;
- when an image of one of them is downloaded, removed, or picked as preferred, in Shoko's Web UI or by a plugin such as [Season Posters](https://github.com/crowquillx/shoko-season-posters) setting season posters;
- on Shoko 6, when its group is renamed, gains or loses a series, or has its artwork changed;
- when the show or specials poster chosen for it with Season Posters changes. That plugin sends no event for these, so its list is compared every 5 minutes.

When Shoko moves a series into another group, as it does when it merges groups after AniDB relations arrive, the old group's show folder leaves the VFS and the series' files appear in the show of the group that now holds them. Silo keeps the old show, with its episodes' TMDB, TVDB and IMDb IDs, until it deletes it, which takes at least its missing-file grace period. Silo stores each of those IDs on one episode only, so meanwhile the episodes of the show that now holds the files cannot take them, and keep Silo's `Episode N` placeholders. With the Silo refresh settings set, the plugin therefore clears those three IDs on the old show's episodes when an update applies the change, before Silo scans it. Nothing else changes: the old show, its titles and any watch state stay until Silo removes the show itself, and the edit locks no field. A show only counts as moved when its folder is gone and one of its series is now in another show, so a show whose last file was replaced or deleted is left alone. A change that only a full crawl applies, such as Shoko recreating every group, is not covered. The live status file reports these as `retired_shows` and `released_episodes`.

Full crawls and hourly checks compare metadata and artwork with the last committed snapshot. When an existing item changes without moving, Shokolo queues a refresh in SQLite. Pending requests survive restarts. Temporary failures retry with exponential backoff starting at 15 seconds, up to six attempts in total.

Shokolo finds movies and shows in Silo by their `[Shoko Movie=<id>]`, `[Shoko TMDB=<id>]`, `[Shoko Group=<id>]` or `[Shoko Series=<id>]` filename markers. If Autoscan added an item that Silo hasn't listed among the library roots yet, Shokolo searches the catalog by title and verifies the VFS folder. Items awaiting their first scan get metadata during that scan. Refreshing a show also refreshes its seasons, episodes and artwork.

Shoko reports one update as several events spread over minutes, such as the AniDB metadata first and then each image as it finishes downloading. So a show is refreshed once it has had no new change for a minute, or 10 minutes after its first change if changes keep coming, and at most once every 5 minutes; a change in that time waits for the next refresh rather than being dropped. Refreshes of different shows are 2 seconds apart, so Shoko's nightly AniDB update, which reports only the shows whose data actually changed, does not flood Silo's job queue.

Silo downloads an image again only when its address changes. New artwork in Shoko always has a new image ID, and so a new address: Shoko reuses an ID only to download the same remote file again.

## Library layout

Shokolo creates two folders under the configured VFS output root. Give each folder its own Silo library. If you previously pointed a TV library at the output root, run **Reconcile Shokolo VFS**, change that library's path to the `Series` subfolder, add the Movies library and scan both.

| Silo library | Folder to scan | Example item folder |
| --- | --- | --- |
| TV | `<vfs_root>/Series` | `Series/Space Trio (2024)/Season 02/` |
| Movies | `<vfs_root>/Movies` | `Movies/Your Name. (2016)/` |

### Show structure and season numbers

Set `structure_mode` before the first reconcile. Every mode keeps movies under `Movies/`.

- `shoko_groups` uses Shoko’s groups and their member order.
- `anidb_anime` gives every non-movie series its own show under `Series/`.
- `tmdb` (default) combines series with the same single positive TMDB show ID, even across Shoko groups. The show has provider ID `tmdb:<id>` and filename marker `[Shoko TMDB=<id>]`. Missing and multiple links fall back to the Shoko group or standalone series.

In TMDB mode, Shokolo uses the show title, year, seasons and episode numbers from Shoko’s TMDB data. Several AniDB series can share one season. An OVA mapped to Specials goes in `Season 00`, as do unmapped OVAs and extras. The default `tmdb_ordering` of `shoko_preferred` follows the TMDB Episode Group selected in Shoko or aired order if none is selected. Choose `aired` to force standard TMDB numbering.

**Upgrading from v0.1.x** — If you never saved `structure_mode`, Shokolo now uses `tmdb`. To keep the Shoko group layout, explicitly select `shoko_groups` before reconciling. The first TMDB reconcile on v0.2.0 or later automatically rebuilds old TMDB pins.

To rebuild one show later, run **Reconcile Shokolo VFS** with `{"reseed_slots":true,"scope":"tmdb:91768"}`. Use `"tmdb:"` for all TMDB shows. Omitting the scope resets all reservations, including Shoko groups and standalone series. Add `"dry_run":true` to preview the change.

For Shoko groups and standalone series, the default `season_ordering` is `pinned_preferred`. Choose `release_date` to assign new slots by AniDB air date and then series ID, or `chronological` to follow Shoko prequel and sequel relations with the same date fallback. Only chronological mode requests relations. Existing slots stay pinned when ordering changes.

For these layouts, turn on `merge_seasons` (off by default) to number consecutive TV series at the start of a show as one continuous Season 01. Specials keep their Season 00 numbers. Shows with a multi-season preferred order keep their separate seasons. Turning merging off restores the underlying reservations.

**Series** skips films. OVAs, web series, TV specials and music videos stay in Series. For Shoko group layouts, nested groups become their own shows. On Shoko 6, each regular group in a series’ preferred ordering gets its own season. Shoko 5 and episodes missing from the preferred order use AniDB numbering. If a preferred episode already has that number, the omitted episode takes the first free number in the same season. Specials, credits, trailers and other extras share `Season 00`. A special placed in a regular season also appears only once, in Specials.

Shokolo saves show folder names and fallback season and special numbers in SQLite. For Shoko layouts, switching between AniDB and a preferred ordering keeps the series’ first season number. Additional seasons and new prequels go at the end. Removing or hiding a series leaves its number reserved for its return. In `tmdb` mode, mapped episodes follow the selected TMDB order. Unmapped regular TV episodes follow the last catalog episode in their most frequently linked season, even if some catalog episodes have no files yet.

In `tmdb` mode the initial show folder uses the TMDB title and first air year, with the main Shoko series filling in missing values. In `shoko_groups` it uses the group title and the year of the preferred series, main series or earliest member. A standalone series uses its own title and year. Later edits update metadata while the folder stays in place. A removed show releases its folder name. If another show has claimed it by the time the show returns, Shokolo adds the returning show’s ID. Keep the state database when moving the library to preserve these assignments.

Use `include_tags` and `exclude_tags` to filter TV series and movies by comma-separated Shoko tag names, including custom tags. Matching ignores case. A series must match at least one inclusion when the list is set. An exclusion always wins. Reconcile reports filtered series in `diagnostics`.

**Movies** contains each AniDB movie in its own folder, including films that belong to a franchise. Multi-part films use `- pt1`, `- pt2` and so on. Movie trailers go in `trailers/`, specials in `featurettes/`, and credits, parodies and other extras in `extras/`. Shokolo leaves these extras out until the movie has a primary feature file.

Each movie filename carries a `[Shoko Movie=<id>]` marker. A complete file gets one link even when it covers several episodes. Files split by percentage stack by start position within the same episode, percentage group and release group. Overlapping ranges stay separate. For separate regular episodes, Shokolo uses numbered part titles when available and otherwise follows episode order within a release group. Files labelled as complete and files covering several episodes stay separate. When several files cover the same part, Shokolo pairs them in file ID order and leaves unmatched files separate. Stacked parts share a filename apart from the part number, with a release identifier when there are multiple stacks.

When distinct items in the same library have identical folder names, Shokolo adds their Shoko IDs to distinguish them. Missing or ambiguous AniDB series types default to Series. Reconcile reports these and files linked to both a film and a TV series under `diagnostics`.

Leave Silo’s **Episode order** at its default. A group may combine several TVDB or TMDB shows. Applying another provider’s order can make Silo’s seasons diverge from the VFS.

### Sidecar subtitles and audio

With `sync_sidecars` on (the default), Shokolo links adjacent tracks beside each episode, movie and movie extra. For `Ep01.mkv`, both `Ep01.en.forced.srt` and `Ep01.mka` take the VFS video’s basename. Language, forced, SDH and default tags stay intact.

The longest matching video name wins. If a folder contains both `Movie.mkv` and `Movie.Extended.mkv`, only the extended version gets `Movie.Extended.en.srt`. If the source video disappears from the directory while its Shoko entry stays unchanged, Shokolo keeps its existing track links until the video is visible again.

- Subtitle extensions include `.ass`, `.ssa`, `.srt`, `.vtt`, `.sup`, `.sub`, `.idx` and `.mks`.
- Audio extensions include `.mka`, `.flac`, `.ac3`, `.eac3`, `.dts`, `.aac`, `.opus`, `.ogg` and `.wav`.

Sidecar sync only reads source directories. Mount media read-only to prevent other applications from writing through symlinks. Reconcile moves and removes owned links with their video and sends changes to Autoscan. Disabling sync removes owned track links on the next reconcile. Conflicts and names exceeding 255 bytes are skipped and reported. Sidecars are excluded from media deletion thresholds and watch matching.

## Preview and admin diagnostics

Save your connection settings as a private JSON object with `base_url`, `api_key`, `vfs_root`, `state_dir` and `managed_folder_map`. Use the installation’s state directory to compare against its current manifest.

```sh
shokolo plan --config connection.json --dry-run --diff
shokolo plan --config connection.json --dry-run --diff --json
```

The command always previews a live Shoko crawl without creating the VFS or changing persisted state. It counts planned media links in Movies (including extras) and Series, reports diagnostics and optionally lists additions, moves and removals. The media diff excludes sidecars and artwork.

Silo administrators can request JSON under `/api/v2/plugin-content/plugins/{installation_id}` using the installed plugin’s ID.

| Request | Result |
| --- | --- |
| `GET /status` | SignalR and animap status, Shoko user and version, last reconcile, pending refresh count and errors |
| `GET /plan/diff` | Current settings and pending slot edits applied to the committed snapshot, compared with owned media links |
| `GET /diagnostics` | Undated shows, ambiguous types, orphaned extras, missing episode IDs or preferred positions, split files, variations and inaccessible links |
| `GET /slots?scope=group:5` | Reservations for one scope. Omit the filter to see all slots. |
| `POST /slots/reseed` | Reconcile with fresh reservations. Accepts an optional JSON body such as `{"scope":"tmdb:"}`. Without a scope all pins are rebuilt. In a completed response, `failures` counts VFS link failures during reconciliation. The scheduled `reconcile` task and logs report theme sync failures separately. |
| `PUT /slots` | Change a season or special number, or release a tombstone |

Append `?live=true` to the diff or diagnostics route to fetch fresh Shoko data, including new relations when switching to chronological order. The default diff avoids network and media directory scans. Diagnostics also checks files on disk.

Copy the key from the slot list. For example, send this JSON to `PUT /slots` to assign season 5.

```json
{"scope":"group:5","kind":"season","shoko_id":8,"ordering_group":"default","number":5}
```

To release a tombstone, replace `"number":5` with `"delete":true`. Invalid and conflicting edits return HTTP 400. Check the diff and reconcile to publish the change to the VFS and metadata together.

## Metadata

Movies use their own Shoko title, synopsis, credits and artwork. The AniDB main title supplies the original title and language. When available, Shoko's TMDB movie data supplies the release date, runtime, rating and strictest US content rating. AniDB's restricted flag takes precedence and sets `18+`. Shokolo publishes a TMDB movie ID only when the series links to exactly one movie. A series linked to multiple TMDB movies also omits the IMDb ID.

In `tmdb` mode, linked shows use Shoko’s TMDB title, overview, air dates and rating when available. TMDB genres and studios supplement the member series’ credits. In `shoko_groups`, the group supplies the show title and description, and members supply the dates, genres and credits. Both layouts use member series for status, cast and AniDB scores, and the main series for title aliases. The strictest US content rating across the show and its members applies. A restricted TMDB show or an AniDB-restricted member sets `18+`.

Mapped episodes in `tmdb` mode use TMDB titles, descriptions, air dates, runtimes, stills and ratings when available. With `title_language` blank, a custom Shoko episode name takes priority. A placeholder such as `Episode 12` or `第12話` can still be replaced. In `shoko_groups` and for unmapped episodes, Shokolo starts with Shoko’s name and description and tries TMDB and then AniDB for generic names.

Set `title_language` or `overview_language` to a code such as `ja` or `en` to request available translations. File metadata combines usable titles for consecutive episodes in one file. Episode lists keep their individual titles.

Shokolo includes an external ID in metadata only when there is one match for that provider. Group-based shows keep their Shoko group ID. For a staging library alongside an existing Silo library, turn off **Emit external episode IDs** (`emit_external_episode_ids`, on by default). This keeps Shoko identifiers while avoiding duplicate external IDs that can leave Silo displaying `Episode N`.

The AniDB rating appears in Silo once an administrator turns on the AniDB rating source the plugin declares.

### Season titles

In `tmdb` mode, seasons use the names from Shoko’s selected TMDB order, with `Season 01`, `Season 02` or `Specials` as fallbacks.

In `shoko_groups`, a series with several preferred seasons uses the ordering groups’ names when available. Otherwise the season uses its Shoko series name. To make long titles easier to distinguish in Silo, turn on **Shorten season titles**. For example, under `Demon Slayer`, `Demon Slayer: Entertainment District Arc` becomes `Entertainment District Arc`. Shortening is off by default.

- A season keeps its full name when only a year, a number or a few characters would be left, such as `Spy x Family (2023)`, `Overlord II` or `Symphogear G`, and when it is named exactly like the show.
- Case and punctuation do not have to match, so `Armored Trooper Votoms: Pailsen Files` is shortened under `Armored Trooper VOTOMS`.
- When the show's title has a subtitle of its own, as in `Ghost in the Shell: Stand Alone Complex`, seasons that share only the first part are shortened too, so `Ghost in the Shell: Arise` becomes `Arise`.
- When fewer than half of a show's seasons start with its title, as in a group that mixes several franchises, every season keeps its full name.
- Shoko gives several seasons the same name when it has no title for them in its language. They are told apart with the rest of their AniDB main title, which is romanised: three more seasons named `Tokyo Revengers` become `Seiya Kessen Hen`, `Tenjiku Hen` and `Santen Sensou Hen`.

Silo keeps the titles it already has until a show's metadata is refreshed, so refresh the library's metadata after changing the setting.

## Posters

In `tmdb` mode, shows use TMDB artwork from Shoko, with the main series as a fallback. Seasons use TMDB season artwork first, then images from the series contributing episodes to that season. For `Season 00`, the main series supplies any poster or backdrop still missing.

In `shoko_groups`, regular seasons use their Shoko series’ preferred poster and backdrop. The show and Specials use group artwork, which usually comes from the main series. The [Season Posters](https://github.com/crowquillx/shoko-season-posters) plugin can override the show poster and, from Season Posters 0.1.9, the Specials poster. Shokolo reads these choices at most once every 10 minutes. Changes appear at the next [Silo metadata refresh](#refreshing-silo).

Silo’s artwork picker can be empty even when the library shows a poster. Shokolo needs its own provider ID or VFS marker to identify a show or season. A request containing only external TMDB, TVDB or IMDb IDs cannot identify the Shokolo item.

## Artwork source

Silo caches artwork in its own storage, but it only downloads artwork from public addresses. A Shoko server on a private network, such as a LAN or Tailscale address, is refused, so Silo cannot cache its posters. Clients then get Shoko's private URL and show the artwork only when they can reach Shoko themselves.

Choose an **Artwork source** in the plugin settings.

- **Local VFS artwork** (`image_mode: "local"`) works with private Shoko servers. Shokolo copies posters, fanart, logos, and episode thumbnails into the VFS and reports changes to Autoscan. It reuses unchanged images and verifies file contents before replacing or removing its own copies. A failed download leaves the old image in place. Silo may also use public HTTPS image links provided by Shoko.
- **Shoko Server URL** (`image_mode: "direct"`) uses the Shoko Server URL. Pick it when that URL is public, or when every client can reach Shoko.
- **Public image URL** uses another URL that serves Shoko's `/api/v3/Image/<id>` path, for example a reverse proxy in front of Shoko. Shoko serves images without an API key, so let the proxy pass only that path; the rest of Shoko's API should stay private.
- **Copy to S3** copies each image into an S3-compatible bucket, such as Garage, MinIO or AWS, the first time Silo asks for it. Silo then gets a link signed for seven days. The endpoint must be public, and the key needs read and write access to the bucket. Nothing in Shoko needs a public address. Silo's own storage settings are not available to plugins, so the bucket and key are set here.

In the S3 mode, an image that cannot be copied falls back to Shoko's own URL, and the error is logged. The connection test also checks that the bucket exists.

Silo asks the plugin for an image's URL each time it downloads it, so queued downloads use a new artwork source on their next attempt. Downloads that already gave up are retried when an item is refreshed, or for the whole catalog by the **Backfill Metadata Images** task in **Administration → Tasks**.

## Intro and credits markers

Silo’s online marker providers look up a show by its TMDB, TVDB or IMDb ID and an episode by its season and number. In `tmdb` mode, mapped episodes in aired order match TMDB’s standard numbering. A preferred Episode Group, an unmapped episode or a `shoko_groups` layout can use different numbers. For example, JoJo’s Stardust Crusaders Battle in Egypt can be season 3 in a Shoko group while its first episode is S02E25 on TMDB. The stock TheIntroDB provider can then fetch or share markers for the wrong episode.

Shokolo’s **TheIntroDB (Shokolo)** provider uses the source episode’s identity to find its external numbering.

- A Shokolo VFS episode is first looked up where [animap](https://github.com/cplieger/animap) places its AniDB episode on TheTVDB. The plugin finds the episode's file in the VFS by its size and its season and number there, takes its AniDB anime, the one in the link name's `[AniDB Anime=<id>]`, and its AniDB episode type and number from Shoko, and asks TheIntroDB for the TheTVDB series, season and episode animap gives. Koyomimonogatari episode 3 is looked up as Monogatari's S00E23, whatever season it is in the Shoko group. An AniDB episode that animap says is a TMDB movie, such as a film in a group, is looked up as that movie.
- When animap says the episode is on no TheTVDB episode, the episode gets no markers. When animap cannot say, because it does not know the anime, the episode spans several TheTVDB episodes, another AniDB episode shares its TheTVDB episode, or its placement rests only on Anime-Lists' default, the plugin goes on to Shoko's TMDB link.
- Otherwise a Shokolo VFS episode is looked up by the TMDB episode Shoko links it to. The plugin asks Shoko where that TMDB episode sits in its show (`GET /api/v3/TMDB/Episode/<id>` in TMDB's default order), then asks TheIntroDB for that show, season and episode.
- An episode Shoko has no TMDB link for is looked up at animap's default placement when there is one, and otherwise gets no markers from this provider. Its number would name some other episode.
- An episode from another library is looked up as Silo numbers it, as long as Silo says that numbering is TVDB's or TMDB's. A movie is looked up first by its TMDB movie ID. If that is missing, the plugin tries animap, then TVDB or IMDb. The provider can therefore replace the stock one for every library.
- Markers found through animap are marked with the algorithm `introdb:v4:shokolo-animap` in Silo, and the others with `introdb:v4:shokolo`.
- Credits and previews are kept only when TheIntroDB timed them on a release within 5 minutes of the file's length. Intros and recaps are kept either way.
- The provider only fetches. It never submits markers to TheIntroDB.

To use it:

1. In Silo’s admin settings, open **Providers → Marker providers**. For the stock **TheIntroDB** provider, turn off **Get markers from this provider** and **Allow sharing with this provider**. These settings apply to every library.
2. Turn on **Get markers from this provider** for **TheIntroDB (Shokolo)**, and leave sharing off. The provider does not share.
3. In the **Playback** settings, set the marker mode to online, or to online with local detection as a fallback. Local detection is chosen per library.

Lookups work without an account, but TheIntroDB currently allows 5,000 anonymous lookups a day, so a first sync of a large library takes several days. Silo's **Sync online markers** task resumes where the budget ran out. A key from your theintrodb.org account, entered as **TheIntroDB API key** in the plugin settings, raises the daily lookup budget. When TheIntroDB asks clients to slow down, the plugin tells Silo to pause the provider for that long.

Online markers outrank local detections in Silo. The exception is a local marker taken from the file's own chapters, which an online marker only replaces when TheIntroDB rates it at least as high.

### animap

animap is a mapping of AniDB anime and episodes to TheTVDB episodes and TMDB movies, checked against AniDB, TheTVDB and TMDB and rebuilt each week. **Use animap episode mappings** in the plugin settings turns it on or off; it is on by default. When it is on, the plugin:

- checks the latest animap release when Silo configures it and every 24 hours after. The check only reads the latest release's tag, and the file, about 11 MB, is downloaded only when the tag is new;
- checks the download against its `animap.json.sha256` and reads it, refusing a file of another format version, one that breaks the format's rules, or one with fewer than 5,000 anime;
- keeps the last good copy in the local state directory as `animap.json`, with its release, checksum and sync status in SQLite, and uses it after a restart. A failed check or download keeps the copy in use and is tried again after an hour.

The reconcile task's output reports it under `animap`: the release tag, when animap built it and how many days ago, when it was downloaded and last checked, and the last error. The database holds the same, and the plugin logs each release it starts using and each failure.

When animap is off, has no copy yet, or cannot place an episode, the provider looks episodes up as before.

## Theme songs

Theme sync is off by default. Enable **Sync theme songs** (`theme_sync`) to copy themes from media folders to the VFS. This works with read-only media mounts.

- A theme in a media folder appears in the matching VFS movie, show or season folder. The plugin looks for `theme.<ext>`, numbered files such as `theme2.mp3`, and audio inside `theme-music`, `theme-songs`, `themes`, `theme songs` or `theme music` folders.
- Enable **Write new themes to source folders** (`theme_write_back`) as well to copy new VFS themes, such as those from [Theme Songs](https://github.com/crowquillx/silo-theme-songs), into the media folder. Shokolo reuses the existing theme folder or creates `theme-music` when needed.
- A theme you delete from a media folder is removed from the VFS, but only while that media folder is reachable.

Nothing in a media folder is ever overwritten or deleted, and a name clash is reported instead. Each copy is a separate file so editing the VFS copy leaves the original unchanged. Even with theme sync off, a full reconcile replaces recorded theme hardlinks from older versions with independent VFS copies. Other existing themes stay untouched.

A media folder is only paired with a movie, show or season when every Shoko file in it belongs to that item, so shared download folders and managed-folder roots are left alone. Themes sync after each reconcile. Autoscan polls, at most every 5 minutes and in the background, sync the movie, show and season folders that something was written into, which is how a theme Theme Songs downloads reaches the media folder. A theme added in a media folder appears in the VFS after the next reconcile, since reading every media folder on each poll takes minutes on a slow share.

Each link name carries the series' AniDB anime ID as `[AniDB Anime=<id>]`. Theme Songs reads it to find each season's anime, since Shoko shows have no TVDB or TMDB IDs for it to map.

A link that cannot be created is skipped and listed under `failures` in the task output, and the rest of the library is still built.

## Watched status

The plugin can mark movies and episodes watched in Shoko when you finish playing them in Silo. It can also export your Silo watch history to Shoko and import watched items from Shoko into Silo. All are off until a profile connects the Shokolo watch provider, and importing also needs its own switch. Manual watched marks without a play stay in Silo.

1. In Shoko's Web UI, open **Settings → API Keys** and generate a key while signed in as the Shoko user whose watched status you want updated. Each Silo profile can use its own Shoko user.
2. In the Silo profile, open **Settings → Watch Providers → Shokolo → Connect**. Enter the Shoko API key, then a Silo server URL the plugin can reach (such as `http://localhost:8080` when the plugin runs on the Silo host), a Silo API key for the account that owns the profile, and the profile's name as Silo shows it. The plugin looks the name up on that account and keeps the profile's ID with the connection; the ID itself also works, and if two profiles share a name the error lists their IDs.

Silo's watch events name only the Silo item, not the Shoko episode, so on each finished play the plugin reads the item from Silo as that profile and resolves its episodes from the VFS filename and committed plan. A single part identifies the episodes of the whole stack. Items outside the Shokolo VFS are skipped. The plugin uses the Shoko Server URL from its global configuration and marks the episode with `POST /api/v3/Episode/<id>/Watched/true`, which also marks the episode's files watched. Each marked episode is logged.

A play counts as finished when Silo reports it completed. Some players stop at position zero after finishing; such a stop counts when Silo has the item marked played for the profile. If Shoko or Silo cannot be reached when a play finishes, the failure is logged and shown on the connection. Silo retries playback stops from Jellyfin-compatible clients, but not from its own apps; the next history export sends such a play.

### Optional profile settings

Each connection has three independent switches, all off by default. They send changes from Silo to the connected Shoko user.

- `sync_unwatch` clears watched status for every resolved Shoko episode when you explicitly mark an episode or movie unwatched.
- `sync_progress` requires Shoko 5.2 or later. It sends positive resume positions on playback starts, pauses and incomplete stops. Shokolo converts seconds to .NET ticks and calls Shoko’s file scrobble endpoint. Silo SDK v0.40.0 supplies no selected file ID. Shokolo skips ambiguous versions, unresolved paths and stacked movies.
- `sync_ratings` sends 1–10 ratings to the episode vote endpoint for TV or the series vote endpoint for a movie. Rating removals require Shoko 5.3 or later.

### Exporting to Shoko

Silo's **Export watched** switch for the connection, on for a new connection, sends the profile's watch history to Shoko. Each sync sends up to 100 plays that Shoko has not received yet, so a long history takes several syncs; failed plays are retried on later syncs. The plugin finds each play's Shoko episode from the item's VFS files and committed plan, as for a finished play. Shoko takes no date when it marks an episode, so an exported episode is recorded as watched on the day of the sync; an episode Shoko already has watched is left alone and keeps its date. Plays of items outside the Shokolo VFS are counted as not found rather than sent.

### Importing from Shoko

To bring watched status the other way, turn on **Import watched movies and episodes from Shoko** in the connection's sync options. It is off by default. Silo's own **Import watched** switch for the connection must also be on, which it is for a new connection. On each sync the plugin lists every episode the connection's Shoko user has watched, and Silo marks the matching movies and episodes watched in the profile, using Shoko's last watched date. Importing only adds watches: unwatching an episode in Shoko does not unwatch it in Silo.

Shokolo imports only regular episodes of an AniDB movie, combining their latest watched date and highest play count into one row per film. Silo matches imported movies by TMDB movie or IMDb ID and imported episodes by their TVDB, TMDB or IMDb episode ID. For episodes with multiple links to one provider, watch import uses the first link. The sync reports how many episodes it skipped because they had no TVDB, TMDB or IMDb link. An ID that belongs to more than one Silo episode is ambiguous and is skipped as well. This happens when Shoko links two episodes to the same TMDB episode, or when the same show is also in another Silo library the profile can see. Episodes you finished in Silo come back from Shoko on the next sync; Silo recognises them as the plays it sent and does not record them twice.

## Build

Requires Go 1.26 or newer.

```sh
make test
make build
```

The local binary is `shokolo`. Release binaries use the Silo naming convention `plugin-<os>-<arch>`.

## Acknowledgments

- [Shoko](https://github.com/ShokoAnime/ShokoServer) for media organization, metadata and artwork.
- [Silo plugin SDK](https://github.com/Silo-Server/silo-plugin-sdk) for Silo integration.
- [animap](https://github.com/cplieger/animap) for the AniDB to TheTVDB and TMDB episode mapping the marker provider uses.

## Third-party data

The marker provider uses data under ODbL-1.0 and DbCL-1.0 from [animap](https://github.com/cplieger/animap). `animap.json` is made available under the [Open Database License (ODbL) 1.0](https://opendatacommons.org/licenses/odbl/1-0/), and its contents under the [Database Contents License (DbCL) 1.0](https://opendatacommons.org/licenses/dbcl/1-0/). The plugin downloads it from animap's releases and keeps an unmodified copy; it does not redistribute it. animap's notice:

> animap is made available under the Open Database License (ODbL) 1.0; its contents under the Database Contents License (DbCL) 1.0. It contains information from AniDB (https://anidb.net): which episodes exist, with their kind, number and AniDB episode id, the anime types and MyAnimeList links, licensed under CC BY-NC-SA 4.0; the initial AniList links from anime-offline-database (https://github.com/cedya77/anime-offline-database), made available under the ODbL 1.0 and DbCL 1.0; the initial mappings from Anime-Lists (https://github.com/Anime-Lists/anime-lists); and AniList ids (https://anilist.co). This product uses the TMDB API but is not endorsed or certified by TMDB. TVDB series and episode ids are from TheTVDB (https://thetvdb.com).

[MIT license](LICENSE).

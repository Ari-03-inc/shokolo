# How Shoko presents anime to Plex

**Silo Server should own file identity, episode links and per-user history.** A Plex adapter can compute season numbers, filenames and metadata from those records. Changing an episode's display order should leave its watch history intact.

Source review on 2026-12-14, with no live Plex installation. The [program catalog](https://docs.shokoanime.com/getting-started/available-programs-plugins) lists three active Plex integrations. The [installation guide](https://docs.shokoanime.com/plex/installing-shoko-relay) identifies modern Relay as a Shoko Server 6+ plugin. Both older Plex agents have [legacy instructions](https://docs.shokoanime.com/plex/legacy-agents-and-scanners/installing-agents-scanners), and the Relay bundle maintainer [archived it on November 27][archive].

## Shoko Relay v1.1.0

1. **Build the library view.** Relay uses Shoko's recognized videos. [Mapping rules][coords] apply manual overrides, custom Shoko ordering, optional TMDB numbering, then episode type and default numbering. [File mapping][mapping] handles several episodes per video, deduplicates coordinates and prefers dedicated links over shared ones for non-split files. Relay [creates symlinks][links] in a Plex-readable directory tree. Its [watcher][watcher] batches changes by series with a five-second quiet period and a one-minute cap.
2. **Resolve Plex requests.** The [match handler][match] accepts an explicit manual ID, otherwise extracts a numeric ID from a supplied path, otherwise uses a GUID. An unparseable supplied path can yield no match even with a usable GUID. It resolves episodes by season and index in the mapped list. Movie requests can identify a specific Shoko episode. The [metadata builder][metadata] emits Plex keys, GUIDs, titles, artwork, credits, ratings, genres, collections and external IDs.
3. **Reconcile playback.** [Scheduled actions][actions] support either or both directions. [Plex imports][resolve] normally resolve the episode GUID. The legacy fallback tries a translated path, then a parent-folder and filename suffix, and takes the first linked episode. [Imports][import] deduplicate watched marks by user and episode. [Exports][export] scrobble watched episodes missing a Plex play. Neither pass propagates an unwatch. Ratings and progress are optional. [Progress export][progress] uses the furthest offset across versions and skips differences under five seconds.

## Earlier implementations and failure cases

- **Shoko Metadata v1.5.1** uses [series][series] and [movie][movies] scanners that send only the basename to Shoko API v2. The [server lookup][lookup] prefers the first regular episode, so two copies of `01.mkv` can be confused. The [agent][agent] adds summaries, collections, tags and artwork.
- **ShokoRelay.bundle v1.2.36** uses a [TV scanner][scanner] that queries API v3 with parent folder and filename, skips zero or multiple matches, then uses the first series for crossovers. Its [agent][oldagent] requests AniDB and TMDB data. A [separate script][script] exchanges watch history and votes.
- **Shoko Server v6.0.1** bundles [LegacyPlex][legacy]. Its [webhook][hook] accepts scrobbles for the two legacy agent GUID schemes and rejects non-regular episodes. The [batch job][job] fills missing watched marks in either direction, but [selects only the first matching file and episode][first].
- **Shoko on Plex v3.7.2** was discontinued in favor of Shoko Metadata. Its [channel][channel] proxied XML filters and searches for the current user.

## Checks worth carrying into Silo

- Give two libraries the same `Season 01/01.mkv` suffix. Require a unique mapping before writing history. Report unresolved matches for repair.
- Link one file to two episodes and another cut to just one. Preserve all links, scope resume offsets to the cut, and verify that reordering and repeated syncs leave each user's history correct. Represent an explicit unwatch separately from missing data.
- Keep generated links outside import roots or exclude them from both full scans and live monitoring. [Relay documents duplicate imports][warning] when the watcher bypasses scan exclusions.

[archive]: https://github.com/natyusha/ShokoRelay.bundle/blob/60b7102ebec3f85862866d06eee997d4d441b396/README.md#L6-L9
[coords]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Plex/PlexMapping.cs#L50-L116
[mapping]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Helpers/MapHelper.cs#L208-L274
[links]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Vfs/VfsBuilder.Targets.cs#L35-L78
[watcher]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Vfs/VfsWatcher.cs#L45-L52
[match]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Controllers/MetadataController.cs#L79-L207
[metadata]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Plex/PlexMetadata.cs#L253-L314
[actions]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Actions/Scheduled/PlexWatchedSyncAction.cs#L16-L99
[resolve]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Sync/SyncToShoko.cs#L100-L154
[import]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Sync/SyncToShoko.cs#L292-L409
[export]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Sync/SyncToPlex.cs#L195-L249
[progress]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/ShokoRelay/Sync/SyncToPlex.cs#L356-L397
[series]: https://github.com/Cazzar/ShokoMetadata.bundle/blob/a78b876b74cddd666148097596e015549a8f1d61/Contents/Resources/Series/Shoko%20Series%20Scanner.py#L114-L145
[movies]: https://github.com/Cazzar/ShokoMetadata.bundle/blob/a78b876b74cddd666148097596e015549a8f1d61/Contents/Resources/Movies/Shoko%20Movie%20Scanner.py#L108-L129
[lookup]: https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Server/Repositories/Cached/AnimeEpisodeRepository.cs#L57-L71
[agent]: https://github.com/Cazzar/ShokoMetadata.bundle/blob/a78b876b74cddd666148097596e015549a8f1d61/Contents/Code/__init__.py#L157-L179
[scanner]: https://github.com/natyusha/ShokoRelay.bundle/blob/a2eaf02ca573cceb855b3d14d663780121da098c/Contents/Scanners/Series/Shoko%20Relay%20Scanner.py#L85-L110
[oldagent]: https://github.com/natyusha/ShokoRelay.bundle/blob/a2eaf02ca573cceb855b3d14d663780121da098c/Contents/Code/__init__.py#L47-L70
[script]: https://github.com/natyusha/ShokoRelay.bundle/blob/a2eaf02ca573cceb855b3d14d663780121da098c/Contents/Scripts/watched-sync.py#L74-L169
[legacy]: https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Plugin.LegacyPlex/README.md#L1-L27
[hook]: https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Plugin.LegacyPlex/Controllers/PlexWebhook.cs#L86-L190
[job]: https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Plugin.LegacyPlex/Jobs/SyncPlexWatchedStatesJob.cs#L83-L130
[first]: https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Plugin.LegacyPlex/TVShow/SVR_Episode.cs#L19-L42
[channel]: https://github.com/ShokoAnime/ShokoOnPlex/blob/f27d46fdb1387e90bee64f9badbe8e85d1bfc8ad/MyAnime.bundle/Contents/Code/__init__.py#L117-L166
[warning]: https://github.com/natyusha/ShokoRelay/blob/225b72d1483431c78095aca224adedd4842d0446/README.md#L19-L30

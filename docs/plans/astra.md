# Make the correct episode play in Silo

**Pilot [crowquillx v0.9.0](../research/existing-silo-plugins.md) unchanged, then extend its Go plugin only where the pilot fails.** It already generates file symlinks from Shoko episode links and serves metadata for those paths. RickDB and Baine rely on Silo’s existing file assignments. [Silo groups files before metadata search](../research/silo-host.md) and gives the provider one representative path at best. Neither a new metadata provider nor [episode sidecars](../research/other-integrations.md) can move a misidentified video to the right season.

## 1. Establish the expected results

Record the installed Silo and Shoko versions. Pick real examples from the curated library and record each Shoko file ID, episode ID, intended show, season, episode and title. Include a sequel labeled S01E13 that belongs at S02E01, a film between two TV series, a special, duplicate basenames, two encodes and a double episode.

Mount originals read-only. Map Shoko managed folders to paths accessible by Silo. Give the plugin a separate writable directory [outside Shoko’s import roots](../research/plex.md). Scan only that directory in a disposable anime library. Enable Shoko alone for series, seasons and episodes. Leave watch sync disconnected. Read-only mounts prevent theme writes.

Inspect the resulting catalog and play each example. S02E01 must show the sequel’s title and open the exact expected video. S01E13 must have no stray copy. [All five initial Search probes](../research/experiments.md) received `provider_ids["_filepath"]`, including two with empty title queries. Only two matches succeeded. Scheduled refresh used the stored ID without the path. Playback and persistence remain unverified.

## 2. Fix only demonstrated gaps

Upstream counts films as seasons. Test two numbering rules against the examples.

- **One Shoko series per show.** Use [Shoko 6.0.1’s preferred order](../research/library-bridge.md) from `GET /api/v3/Series/{seriesID}/Ordering/preferred`. Join episodes to file references by non-null `ShokoEpisodeID`. Use each group’s `SeasonNumber` and each episode’s `EpisodeNumber`, placing `IsSpecial` groups in season zero. Flag missing IDs for review.
- **Several series per show.** Use [Shokofin-style leaf groups](../research/jellyfin.md). Assign TV series seasons in release order, separate films and retain preferred episode numbers. Review members spanning multiple regular seasons before combining them.

Apply these rules inside the planner. [Silo’s admin validator](../research/silo-host.md) accepts only TMDB or TVDB for explicit orders.

If needed, extend the plugin’s topology planner. Page through [mapped files with XRefs](../research/shoko-api.md), verify locations and sizes, and preserve every file-to-episode relationship. Persist one approved mapping from Shoko group, series and episode IDs to display coordinates and file IDs. Generate both symlinks and metadata responses from it. Include the actual show title, premiere year when known, explicit season and episode numbers, and Shoko IDs in generated paths. Resolve refreshes by stored provider ID. Report rejected matches, conflicting coordinates and unresolved split files. Two links to a double episode each play the entire video.

## 3. Prove updates and roll out

Repeat after refresh, restart, source relocation, an earlier series insertion and an interrupted crawl. Require stable Silo item IDs and playback targets for unchanged episodes. Preserve approved season assignments across insertions. Preview intentional regrouping before applying it. Keep the previous mapping and links on incomplete reads.

Run a full-library comparison by Shoko file and episode ID. Account for every exception before switching libraries. If upstream passes these checks, ship configuration and regression fixtures alone. Otherwise contribute the smallest tested change upstream and pin the patched build meanwhile.

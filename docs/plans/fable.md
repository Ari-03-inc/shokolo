# Shokolo plan (Fable)

## The constraint that decides everything

Silo binds a file to an episode from the season and episode numbers in its name. No RPC accepts a file assignment, and sidecars lose to the filename ([contracts](../research/silo-contracts.md), [host](../research/silo-host.md), [sidecars](../research/other-integrations.md)). A metadata provider alone would put correct Shoko titles on wrongly bound files. Fixing misidentified seasons therefore needs names Silo parses correctly, which means a generated symlink tree, as Shokofin and Relay do ([Jellyfin](../research/jellyfin.md), [Plex](../research/plex.md)).

## Extend or build

| Option | Verdict |
| --- | --- |
| RickDB, Baine | RickDB is metadata only and Baine is watch sync only, so neither can rebind files. RickDB also has AGPL provenance doubts and tests that no longer compile. Reference only. |
| crowquillx | Right shape (link tree plus token-gated search, SDK v0.40.0, MIT). Its season rule makes every group member a season in the group's current order, with fixed ranges that collide. That rule is the part Aritra needs to control. |
| New plugin | Preferred. Same shape, much smaller: no watch sync, themes or markers. Reuse crowquillx's reconciler ideas with attribution. |

Details in [existing plugins](../research/existing-silo-plugins.md). Milestone 1 can overturn this choice.

## Architecture

One Go plugin, three parts, one writer.

1. **Index.** Page `/ManagedFolder/{id}/File?include=XRefs` for each mapped managed folder, then fetch each series, group and episode once ([Shoko API](../research/shoko-api.md)). Keep every file to episode link. A failed or partial crawl keeps the previous index.
2. **Season assignments.** A persisted map from Shoko series ID to season number per group. Group order seeds it, new members append, nothing renumbers without an explicit edit. Specials go to season zero keyed by type and number.

   The mapping covers two separate questions. Group layout decides which season slots a Shoko series owns among the other series in its group. The preferred order decides how that one series splits across its slots. For the second, read `GET /api/v3/Series/{seriesID}/Ordering/preferred` (Shoko 6.0.1, [bridge notes](../research/library-bridge.md)). Each `Groups[]` entry carries `SeasonNumber`, `IsSpecial` and `Episodes[]` with `ShokoEpisodeID` and `EpisodeNumber`. A series whose preferred order has several regular seasons takes that many consecutive slots, and the mapping key becomes series ID plus preferred season number. `IsSpecial` groups go to season zero. An entry with a null `ShokoEpisodeID` has no local episode, so it gets no link. A file whose episode is missing from the preferred order falls back to AniDB numbering and is listed in the dry run. Changing the preferred order in Shoko renumbers episodes inside the slots that series already owns. Extra seasons append, and other series never move.
3. **Link tree.** `Title (Year)/Season 02/Title S02E01 [shoko tokens].mkv`, one link per file and episode pair, in a separate root outside Shoko's import folders. Originals are never written, moved or renamed. Unlink only links the plugin owns.

The metadata provider uses capability `shoko`, answers only for paths carrying its tokens, and returns seasons and episodes from the ledger. Silo's admin validator accepts explicit episode orders only from TMDB or TVDB ([host](../research/silo-host.md)), so Shoko orderings cannot be offered as selectable orders. The preferred order is baked into the link names and into the provider's default coordinates. The existing Silo library stays as is. The tree is added as a new library with Shokolo as its only remote provider.

## Milestones

1. **Gate.** Read-only dry run against the real Shoko: planned tree, collisions, unresolved files. Run crowquillx's planner on the same data. If a patched topology matches the expected output, fork instead.
2. Link tree and reconciler on a disposable Silo.
3. Metadata provider, with season-scoped images.
4. Change handling through `scan_source` plus periodic full reconcile.
5. Aritra reviews the dry-run report, then cutover on a new library.

## Risks

- A folder without a year was rejected in the probe, and a trusted TMDB ID the candidate does not confirm was too ([experiments](../research/experiments.md)). Unknown years go to a review list. No TMDB tags unless verified one to one.
- Two links to one file share a whole file with no offsets. Two releases of one episode share coordinates. Silo's handling of both is untested.
- Private Shoko image URLs fail Silo's download guard.
- Path mapping errors between mounts. Require a unique match and an openable target.
- A Shoko outage must never read as deletion.
- All host evidence is from isolated tests at 304235a, with no live server.

## Release tests

- Sequel after a film keeps its assigned season when an earlier entry is added.
- A series with a multi-season preferred order sits in consecutive seasons, and the next series in the group keeps its season when that order changes.
- Double episode, split release, duplicate release, and a special sharing a number with a regular episode each bind to the right Shoko episode. Check which video plays.
- Two folders with the same `Season 01/01.mkv` suffix resolve separately.
- Fresh scan, Identify, refresh and restart keep the same `shoko` ID.
- Interrupted crawl and Shoko offline leave the tree untouched.
- Checksums and mtimes of the source library are unchanged, and the old Silo library is unaltered.

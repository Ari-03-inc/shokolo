# Silo plugin contracts, read against Shoko

Researched 2026-12-14. Scope: what the Silo Server plugin contract allows and forbids, and how each
constraint lands on a Shoko integration. The Shoko API itself and specific integrations (Shokofin,
Shoko Relay) are covered in separate notes; Shoko facts here are only the ones the comparison needs.

## Sources and revisions

All Silo claims were read from source at these commits, not from the website summary.

| Source | Revision |
|---|---|
| [siloserver.org/docs/build-a-plugin](https://siloserver.org/docs/build-a-plugin) | page dated 2026-11-11 |
| [Silo-Server/silo-plugin-sdk](https://github.com/Silo-Server/silo-plugin-sdk/tree/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4) | `5b66b0c`, main after tag [v0.40.0](https://github.com/Silo-Server/silo-plugin-sdk/tree/e768ee6f7e1c563bd186a999dcfde7b21c26b617), Apache-2.0, `go 1.26.0` |
| [Silo-Server/silo-server](https://github.com/Silo-Server/silo-server/tree/304235a89dfe9569269264cf2790b166fd1b492c) | `304235a`, pins SDK `v0.40.0`, AGPL-3.0 |
| [Silo-Server/silo-plugin-metadata-tvdb](https://github.com/Silo-Server/silo-plugin-metadata-tvdb/tree/2a57991f3d5195f1fbcbfb6c2e6f053409bbbd63) | `2a57991` |
| [Silo-Server/silo-plugin-metadata-tmdb](https://github.com/Silo-Server/silo-plugin-metadata-tmdb/tree/fcbef9e0a2a63182f986354989937dc183e87e87) | `fcbef9e` |
| [Silo-Server/silo-plugins](https://github.com/Silo-Server/silo-plugins/tree/826917fd77725594747889dda1460b4f27d84323) (first-party catalog) | `826917f` |
| [Silo-Community/silo-plugins](https://github.com/Silo-Community/silo-plugins/tree/558c7f55b74a8a8ef1907ae44e15c69994a8a242) (community catalog) | `558c7f5` |
| [ShokoAnime/ShokoDocs](https://github.com/ShokoAnime/ShokoDocs/tree/72686ee08824024216b3c43eeaf9dafc236bf9b4) (docs.shokoanime.com) | `72686ee`, "Stable" docs for Shoko Server 6 |

Below, `sdk:` paths are in silo-plugin-sdk and `server:` paths in silo-server at the commits above.

## Strongest findings

1. **Silo controls file assignments.** The scanner turns paths into movies, series,
   seasons and episodes from folder and file names, and files link to episodes by the season and
   episode numbers in the name. No capability lets a plugin say "this file is episode X". Shoko's
   core value (ED2K hash to AniDB episode, independent of the name) has no direct entry point.
2. **A plugin can own a provider ID namespace.** The host stores a metadata plugin's IDs under its
   capability ID, so a `shoko` or `anidb` capability gets its own key, and Silo calls
   `GetMetadata`, `GetSeasons` and `GetEpisodes` on it once an item carries that ID.
3. **Search can see a representative path.** Only `GetMetadata` has a typed path field. The [host adapter](silo-host.md) also forwards an optional `_filepath` hint inside the initial search ID map. It cannot supply all file bindings.
4. **Episode numbering depends on the chosen layout.** Silo wants one provider to number a series by season
   and episode. Shoko's base is AniDB, where a season or cour can be a separate anime. A Shoko plugin
   can map a group to a show, keep each series separate or follow verified TMDB links.
5. **Watch state has its own capability.** `watch_sync_provider.v1` supports API-key connections per
   profile and carries arbitrary external IDs plus absolute episode numbers.
6. **Plugins are Go binaries with full server access and no sandbox.** That makes reaching Shoko
   over HTTP trivial, and it makes third-party distribution a trust question.

## Runtime and SDK constraints

- **Language and transport.** Plugins are native child processes started through HashiCorp
  go-plugin and served over gRPC; the SDK is Go only
  ([sdk: README.md](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/README.md),
  [sdk: go.mod](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/go.mod)).
  The protobuf contracts are public, so another language is possible in principle, but the
  `manifest` subcommand, handshake and broker binding would have to be reimplemented. Untested.
- **Build target.** The binary must match the server's OS and CPU; first-party plugins ship
  linux, darwin and freebsd builds
  ([build-a-plugin](https://siloserver.org/docs/build-a-plugin),
  [tvdb manifest.json](https://github.com/Silo-Server/silo-plugin-metadata-tvdb/blob/2a57991f3d5195f1fbcbfb6c2e6f053409bbbd63/manifest.json)).
  Shoko Server itself runs on Windows and Linux only, so the two may sit on different hosts.
- **No sandbox.** A plugin runs as the server's OS user with the same network and filesystem,
  including the media libraries. The environment is allowlisted (`PATH`, `HOME`, `TMPDIR`, `TZ`,
  locale, CA and proxy variables), so settings must come through the config schema. Installing
  runs the binary once to read its manifest
  ([server: docs/architecture/plugin-trust.md](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/plugin-trust.md)).
- **Idle stop.** A plugin starts on its first RPC and is stopped after 30 idle minutes. A plugin
  holding a Shoko SignalR connection or its own timers must set `stay_running` (SDK v0.33.0 and a
  host with silo-server#2502)
  ([server: plugin-idle-stop.md](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/plugin-idle-stop.md), sdk README).
- **CPU cap.** `GOMAXPROCS` is capped at 4 unless the plugin opts out; it only matters if the
  plugin hashes files itself (sdk README).
- **Versioning.** Pin a tagged SDK version. `v1` evolves additively, new RPCs arrive as separate
  services, and open string vocabularies must tolerate unknown values
  ([sdk: docs/compatibility.md](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/docs/compatibility.md)).
  Silo is pre-1.0 and the SDK moved from v0.9 to v0.40, so expect churn.
- **Distribution.** Manual upload works and is recorded as unsigned and unverified. The first-party
  catalog is Silo's own; community plugins need maintainer review to be listed
  ([docs/plugins](https://siloserver.org/docs/plugins),
  [community APPROVAL_POLICY.md](https://github.com/Silo-Community/silo-plugins/blob/558c7f55b74a8a8ef1907ae44e15c69994a8a242/APPROVAL_POLICY.md), not read in full).
- **Hard non-goals.** Silo will not delete, move or rename library files, and will not play
  `.strm` or remote URLs, in core or in a plugin
  ([server: docs/non-goals.md](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/non-goals.md)).
  Shoko's rename and move features must stay on the Shoko side, and Shoko cannot be used as a
  remote stream source.

## Files

- Silo classifies and links files from names: season folders, `S01E02` tokens, folder ID tags, and
  for unseasoned numbers a match against season 1 or the chosen absolute order
  ([server: docs/architecture/media-naming.md](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/media-naming.md)).
- Folder tags are recognised for `tmdb`, `tvdb` and `imdb` only
  ([server: internal/naming/folderid.go](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/naming/folderid.go)).
  There is no AniDB or AniList tag.
- Silo's file hash is the OpenSubtitles hash (`oshash`,
  [server: internal/scanner/oshash.go](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/scanner/oshash.go)).
  Shoko identifies files by ED2K hash plus size and also computes CRC32 by default
  ([Shoko: How Files Are Imported](https://docs.shokoanime.com/shoko-server/concepts/how-files-are-imported)).
  The hashes do not match, so the join key between the two systems is the file path.
- The host puts `oshash` and `_filepath` in its match hints, but both are ephemeral keys used by
  built-in local providers
  ([server: internal/metadata/service.go L1785-L1822](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L1785-L1822)).
  The [initial search path](silo-host.md) forwards these entries to the plugin when present.
- `GetMetadataRequest.file_path` is populated by the host
  ([sdk: metadata_provider.proto](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/proto/silo/plugin/v1/metadata_provider.proto),
  [server: internal/metadata/plugin_provider.go L253-L283](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/plugin_provider.go#L253-L283)).
  It is a representative path for the item, and Silo and Shoko may see different mount paths, so a
  path mapping setting is needed.
- `scan_source.v1` lets a plugin report changed paths; the host owns the poll timer, path rewrite
  rules and scan queueing
  ([sdk: scan_source.proto](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/proto/silo/plugin/v1/scan_source.proto),
  [sdk: docs/scan-source.md](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/docs/scan-source.md)).
  It is polled, so Shoko file events become a cursor the plugin answers from, not a push.

Shokofin solves the same problem in Jellyfin with a symlink tree named to Jellyfin's rules
([Shoko: The Virtual File System](https://docs.shokoanime.com/jellyfin/concepts/virtual-file-system)).
Silo can scan a generated tree of file symlinks. Only attach external ID tags when the corresponding series is verified. See [the existing implementation](existing-silo-plugins.md).

## Provider IDs

- Provider IDs are a free-form string map. A plugin's own ID is stored under its capability ID,
  and extra keys it returns in `provider_ids` are merged in
  ([server: internal/metadata/plugin_provider_ids.go](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/plugin_provider_ids.go)).
- The host's own identity logic prefers `tmdb`, `tvdb` and `imdb`: folder tags, match validation,
  air-date disambiguation, marker providers (`episode_numbering` is `tvdb` or `tmdb`) and
  `CheckMediaPresence` (`tmdb` only) all key on them
  (media-naming.md, compatibility.md,
  [sdk: docs/runtime-host.md](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/docs/runtime-host.md)).
- Silo's only AniDB awareness is a Kometa Anime-IDs list keyed by TVDB and IMDb, used to route
  media requests
  ([server: internal/animeids/animeids.go](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/animeids/animeids.go)).
- An enrichment-only provider declares `lookup_provider_ids` (for example `["tmdb","tvdb"]`) and
  is then called for items other providers matched. It fills empty fields and never changes
  identity, seasons or episodes
  ([server: docs/architecture/metadata-enrichment-providers.md](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/metadata-enrichment-providers.md)).

Shoko already links AniDB entries to TMDB shows, movies and episodes
([Shoko: Metadata Sources](https://docs.shokoanime.com/shoko-server/concepts/metadata-sources)).
Returning verified one-to-one TMDB IDs next to a `shoko` or `anidb` key keeps the rest of Silo (markers, requests,
watch sync) working. Returning only AniDB IDs would leave those features blind.

## Series and episodes

- A metadata plugin serves `Search`, `GetMetadata`, `GetSeasons`, `GetEpisodes`, `GetImages` and
  image URL resolution. `ItemType` is `movie` or `series`. Episodes carry season and episode
  numbers, an optional `absolute_number`, and their own provider IDs. Season 0 is Specials
  (metadata_provider.proto).
- Without an explicit order, Silo merges every provider's seasons and episodes by number. With
  one, a single structure provider numbers the series and others only fill fields through a
  bridge that matches on shared provider ID first, then air dates
  ([server: docs/architecture/episode-ordering.md](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/episode-ordering.md)).
- A plugin can offer several orders through the separate `EpisodeOrders` service (SDK v0.37.0,
  capability metadata `"episode_orders": true`), with open kinds such as `aired`, `absolute` and
  `alternate` (compatibility.md).
- `default_priority` per content level and `default_enabled: false` control where a new provider
  lands in a library's chain (
  [server: internal/metadata/capability_metadata.go](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/capability_metadata.go)).
  A specialist anime provider should ship disabled by default.

A Shoko group can be represented as one Silo show with a season per eligible Shoko series. Alternatively, keep individual series separate or use verified TMDB episode links. [The current admin validator](silo-host.md) only accepts TMDB or TVDB for an explicit order, so an SDK order declaration alone cannot select Shoko numbering.

## Authentication

- **Plugin to Shoko.** Shoko's v3 API takes an API key header, created in the Web UI or from
  `POST /api/v3/Auth/SignIn`; admin-only routes need an admin's key, and SignalR uses the same key
  ([Shoko: Use the API with Swagger](https://docs.shokoanime.com/api/use-the-api-with-swagger)).
  The key belongs in a `secret` field of the plugin's `global_config_schema`
  ([sdk: common.proto](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/proto/silo/plugin/v1/common.proto)).
  The SDK's `ConfigurationChecks` service gives a Check Connection button (sdk README).
- **Per-user Shoko accounts.** `watch_sync_provider.v1` has an `API_KEY` auth method. The host
  stores each profile's credentials encrypted and passes them per RPC; the plugin must not persist
  them. `ApplyEvents` is at-least-once and must be idempotent, and `completed` is the host's
  watched decision. `WatchSyncMedia` carries `external_ids`, `series_external_ids`, season, episode
  and `absolute_episode_number`
  ([sdk: watch_sync_provider.proto](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/proto/silo/plugin/v1/watch_sync_provider.proto), sdk README).
- **Shoko as sign-in.** `auth_provider.v1` password mode could sign Silo users in against Shoko
  accounts ([sdk: docs/auth-provider.md](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/docs/auth-provider.md), not read in full). Likely unnecessary.
- **Outside callers to Silo.** `/api/v2` takes an API key with its owner's permissions and an
  optional `X-Profile-Id` ([docs/api](https://siloserver.org/docs/api)). Plugin HTTP routes are
  declared in the manifest as public, authenticated or admin and proxied under
  `/api/v2/plugin-content`
  ([server: docs/architecture/plugin-content.md](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/plugin-content.md)).
  A Shoko webhook would therefore need a public route or a Silo API key.

## What the host exposes back to a plugin

`RuntimeHost` offers library listing, catalog rows, events, encrypted per-installation state (256
keys, 256 KiB each) and plugin-to-plugin HTTP (runtime-host.md). Catalog rows carry one
`external_provider` and `external_id` and no file paths
([sdk: runtime_host.proto](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/proto/silo/plugin/v1/runtime_host.proto)).
Host events cover catalog changes, scans, jobs and playback sessions, delivered at least once
([sdk: docs/events.md](https://github.com/Silo-Server/silo-plugin-sdk/blob/5b66b0c4e36d2913e3846560bf8e3ada3a5d88d4/docs/events.md)).
There is no API to enumerate Silo's files with paths through the plugin contract. In practice a
plugin could read the filesystem or database directly, since nothing confines it, but that is
outside the supported contract.

## Capability fit for Shoko

| Capability | Fit | Why |
|---|---|---|
| `metadata_provider.v1` (+ `EpisodeOrders`, `image_resolver.v1`) | Core | Own ID namespace, AniDB and TMDB data from Shoko, path-based lookup in `GetMetadata` |
| `watch_sync_provider.v1` | Strong | Per-profile API key, idempotent watched and progress sync |
| `scan_source.v1` | Useful | Shoko import or relocation events trigger targeted Silo scans |
| `scheduled_task.v1`, `event_consumer.v1` | Supporting | Periodic reconcile, react to catalog changes |
| `http_routes.v1` | Optional | Admin pages or a Shoko webhook target |
| `media_analyzer.v1`, `marker_provider.v1` | Weak | Markers are keyed by TVDB or TMDB numbering |

## Follow-up checks

[Host source](silo-host.md) resolves the search path and NFO questions. [Other Silo plugins](existing-silo-plugins.md) show how file symlinks and grouping work in practice. [Shoko API details](shoko-api.md) cover the differences between versions 5 and 6. The current host, catalog review requirements and deployed server versions should be checked again before release.

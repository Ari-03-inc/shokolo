# Silo’s plugin boundary for Shokolo

A Go metadata plugin can supply anime titles, seasons and episodes when Silo groups the files correctly and the numbering agrees. **A Shoko file match cannot force Silo to attach that file to a particular episode.** Start with a dedicated test library and Shokolo as the sole remote provider at all three levels. Test automatic matching separately from returning correct metadata.

This is a source review on 2026-12-14, without a live installation. The references pin [Silo Server main at 304235a][host], its [SDK v0.40.0 dependency][pin] ([Go 1.26.0][go]), [TVDB 1.6.2][tvdb] and [TMDB 1.2.32][tmdb]. Verify the deployed build before relying on implementation details.

## What a scan actually sends

| Stage | What Shokolo can use | What Silo controls |
| --- | --- | --- |
| [Initial match][initial] | [Search][search] receives query, type, year, language and a map of IDs. The map can include `_filepath` and `oshash` from [one representative file][worker]. A trusted external ID can [blank the title and year][suppress]. | Silo has already grouped files. The [SDK][proto] has no dedicated search path or list of paths. The hash is [OSHash][hash]. Treat both map entries as optional, transient hints. |
| [Candidate selection][selection] | Return a stable string `provider_id`, real titles and aliases, year and verified cross-references. | Silo scores the results. When any candidate has TMDB, TVDB or IMDb identity, the automatic title-based selection drops candidates carrying only custom IDs. Even an exact Shoko path lookup can lose. |
| [GetMetadata][detail] | Receives provider ID, ID map, type, language and a possibly empty `file_path`. | The adapter requires its own ID or a declared `lookup_provider_ids` match. The latter supports enrichment. [Refresh][refresh] can search using stored IDs without the initial path hint. |
| [GetSeasons and GetEpisodes][children] | Each gets the series ID, IDs, language and ordering. Episodes adds the season number. Return season zero for specials. | [Silo fetches episodes by season][fetch] and [links files itself][link]. No RPC supplies the individual file for each episode or accepts file assignments. |

Use a lowercase capability ID such as `shoko`. The [adapter][map] puts `provider_id` under that key and only reads nonempty strings from `provider_ids`. [Item storage][storage] can keep custom IDs and excludes `_filepath` and `oshash`. [Episode rows][rows] have dedicated IMDb, TMDB and TVDB fields. Keep the Shoko ID separate and omit uncertain or many-to-one cross-references.

The SDK offers optional episode orders, but the [admin validator][order] accepts only TVDB, TMDB or an empty provider. The [normal merge][merge] uses season and episode numbers. Return coordinates that match the files. Mixing providers with different numbering can attach the wrong descriptions. A [scan source][source] only reports changed paths to Autoscan.

## Local metadata and images

- The [NFO reader][nfo] recognizes TMDB, TVDB and IMDb IDs. A Shoko or AniDB `uniqueid` cannot seed this match. [Episode NFOs][nfose] defer to filename numbering, read only the first block of a multi-episode document and drop ambiguous episode IDs. A separately generated library with aligned filenames and sidecars is an option for incompatible source layouts.
- [GetImages][images] supports a season scope. Set the returned season number explicitly, including zero. Plugins cannot return local `file://` or `nfo+http(s)://` artwork. TVDB demonstrates [scheme resolution][resolver]. Resolvers return URLs, and [automatic artwork downloads][guard] require public destinations. A private Shoko URL will fail even if the plugin can reach Shoko. Prefer existing local artwork through Silo’s NFO provider or public artwork without credentials.

## Build and validation

1. Follow the [official guide][guide] and [TMDB bootstrap][bootstrap]. Embed a manifest with a unique plugin ID, API v1 and `metadata_provider.v1`. Declare priorities for series, season and episode. Supply the Shoko endpoint, secret key and path mappings via [runtime configuration][config]. Accept empty settings on first startup. [Plugins run unsandboxed][trust] as Silo’s OS user with its mounts and network, a filtered environment and execution during upload inspection.
2. Honor cancellation and [the default 30-second metadata deadline][timeout]. Model repeated requests on [TVDB’s bounded in-memory cache][cache]. Coalesce concurrent fetches, scope entries by server, identity, language and ordering, and skip caching failures. Avoid caching title-only matches across different paths.
3. Run `GOWORK=off go test ./...`, build for Silo’s OS and architecture, inspect the binary with `manifest`, then manually upload to a disposable server. The [generic connection test][probe] can skip a series-only provider. Implement a configuration check or verify a real scan.
4. Capture redacted RPC inputs for a dated series, a special, an ambiguous title and a mismatched filename. Compare a fresh scan, Identify, refresh and restart. Check stored IDs, actual playback links and artwork. Repeat with competing providers and Shoko unavailable. These are proposed tests, pending live verification.

[host]: https://github.com/Silo-Server/silo-server/tree/304235a89dfe9569269264cf2790b166fd1b492c
[pin]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/go.mod
[go]: https://github.com/Silo-Server/silo-plugin-sdk/blob/v0.40.0/go.mod
[tvdb]: https://github.com/Silo-Server/silo-plugin-metadata-tvdb/blob/2a57991f3d5195f1fbcbfb6c2e6f053409bbbd63/manifest.json
[tmdb]: https://github.com/Silo-Server/silo-plugin-metadata-tmdb/blob/fcbef9e0a2a63182f986354989937dc183e87e87/manifest.json
[worker]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/worker.go#L374-L399
[initial]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L1789-L1840
[search]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/plugin_provider.go#L202-L247
[suppress]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L12475-L12484
[proto]: https://github.com/Silo-Server/silo-plugin-sdk/blob/v0.40.0/proto/silo/plugin/v1/metadata_provider.proto
[hash]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/scanner/types.go#L56
[selection]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/match_candidates.go#L965-L1068
[detail]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/plugin_provider.go#L250-L282
[refresh]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L2151-L2191
[children]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/plugin_provider.go#L503-L595
[fetch]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L2667-L2739
[link]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L8392-L8554
[map]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/plugin_provider_ids.go#L9-L32
[storage]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/catalog/provider_id_repo.go#L187-L242
[rows]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L7675-L7693
[order]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/episode_order_admin.go#L59-L80
[merge]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/service.go#L2777-L2813
[source]: https://github.com/Silo-Server/silo-plugin-sdk/blob/v0.40.0/docs/scan-source.md
[nfo]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/nfo/ids.go#L53-L79
[nfose]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/nfo/series_depth.go#L278-L311
[images]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/plugin_provider.go#L411-L485
[resolver]: https://github.com/Silo-Server/silo-plugin-metadata-tvdb/blob/2a57991f3d5195f1fbcbfb6c2e6f053409bbbd63/main.go#L24-L54
[guard]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/outbound-address-guard.md#L103-L109
[guide]: https://siloserver.org/docs/build-a-plugin
[bootstrap]: https://github.com/Silo-Server/silo-plugin-metadata-tmdb/blob/fcbef9e0a2a63182f986354989937dc183e87e87/main.go#L392-L399
[config]: https://github.com/Silo-Server/silo-plugin-sdk/blob/v0.40.0/pkg/pluginsdk/runtime/serve_manifest.go#L26-L43
[trust]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/docs/architecture/plugin-trust.md#L1-L44
[timeout]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/pluginhost/handshake.go#L15
[cache]: https://github.com/Silo-Server/silo-plugin-metadata-tvdb/blob/2a57991f3d5195f1fbcbfb6c2e6f053409bbbd63/provider/cache.go#L63-L89
[probe]: https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/plugins/service_connection.go#L51-L100

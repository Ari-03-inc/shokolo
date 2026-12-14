# Shokolo

Shokolo extends [Crowquillx’s ShokoAnime VFS v0.9.0](https://github.com/crowquillx/silo-shoko-plugin/tree/596f21792aa5f50a314d7878df4ae9aba33f0f4a) to give films and TV their own Silo libraries. Crowquillx already reads Shoko’s file matches, generates playable links and supplies series metadata. The Shokolo changes are planned in [the implementation plan](plan.md).

[Movie and TV layout example](season-example.html) · [Host test results](research/experiments.md)

## What matters for a season that Silo gets wrong

1. **An incorrect description and an incorrect file assignment need different fixes.** When the file already plays in the right slot, a metadata provider can fill the missing details. When Silo puts the sequel’s first episode at S01E13, a new description for S02E01 cannot move that file. [Silo owns file assignments](research/silo-host.md).
2. **Shoko knows the video.** Read the links between file, series and episode IDs directly. Preserve Shoko’s chosen names, descriptions and preferred images. A title search can lose the distinction between a sequel, remake or alternate release. [Shoko API guide](research/shoko-api.md)
3. **A season is a display choice.** Shoko returns a group’s members by air date. If a film sits between two TV series, counting every entry puts the sequel in season 3. Keeping the film separate puts it in season 2. Shokolo will use the separate movie layout. See the [existing Silo integrations](research/existing-silo-plugins.md) for prior approaches.
4. **A separate directory of links can preserve the originals.** Silo sees conventional episode names. Each symlink opens the original video. The same mapping must determine the metadata and the names. This approach also appears in [Shokofin](research/jellyfin.md) and [Shoko Relay](research/plex.md).
5. **A plugin’s answer can still be rejected.** In the [isolated tests](research/experiments.md), a matching title and year with a Shoko group ID succeeded. Removing the folder year caused rejection in that example. Scheduled refresh passed the stored ID without the initial path hint.

## Research index

| Question | Notes |
| --- | --- |
| How do we build, configure and install a plugin? | [Go SDK and capabilities](research/silo-contracts.md) · [Host behavior](research/silo-host.md) |
| How do we read the anime library? | [Authentication, requests, pagination, IDs and events](research/shoko-api.md) · [Worked example and preferred order](research/library-bridge.md) |
| What already works in Silo? | [Three community plugins](research/existing-silo-plugins.md) · [Local experiments](research/experiments.md) |
| How do existing integrations work? | [Jellyfin](research/jellyfin.md) · [Plex](research/plex.md) · [Kodi](research/kodi.md) · [Emby, MediaPortal, sidecars and other clients](research/other-integrations.md) |
| What would each planner build? | [GPT-6.3 Astra](plans/astra.md) · [Claude Fable 5.2](plans/fable.md) · [Gemini 4 Neon](plans/neon.md) |

Reviewed 14 December 2026. Starting points were [Shoko’s integration directory](https://docs.shokoanime.com/getting-started/available-programs-plugins) and [Silo’s author guide](https://siloserver.org/docs/build-a-plugin). The linked notes identify specific source revisions and distinguish source review from tests. The linked research used source code and isolated tests. Live trial observations are tracked in the implementation plan.

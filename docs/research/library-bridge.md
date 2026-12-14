# From a Shoko file to a Silo season

This trace combines Gemini 4 Neon’s API research with the [Silo host tests](experiments.md). It targets Shoko 6.0.1 and Silo Server 304235a. Numbers and titles in the example are fictional. The RPC examples show the relevant fields only.

## Two kinds of grouping

A **Shoko library group** collects related series, potentially including several TV installments and a film. The [group endpoint](https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Server/API/v3/Controllers/TreeController.cs#L62-L91) returns series in air-date order. Position in this list can change.

A **group inside a Shoko ordering** describes a season within one series. [Shoko 6.0.1’s ordering controller](https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Server/API/v3/Controllers/SeriesOrderingController.cs#L49-L92) exposes two useful reads.

- `GET /api/v3/Series/17/Ordering` lists alternatives. Add `includeGroups=true` to include their episode lists.
- `GET /api/v3/Series/17/Ordering/preferred` returns the selected layout including its groups. [Shoko’s selection logic](https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Server/Services/MetadataOrderingService.cs#L1368-L1384) tries the chosen order, then the source default, then a fallback. A response alone does not prove the user created a custom order.

A shortened [preferred ordering](https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Server/API/v3/Models/Ordering/SeriesOrdering.cs#L24-L223) could contain this entry.

```json
{
  "Name": "Broadcast",
  "Groups": [{
    "Name": "The Return",
    "SeasonNumber": 1,
    "IsSpecial": false,
    "Episodes": [{"ShokoEpisodeID": 81, "EpisodeNumber": 1, "IsSpecial": false}]
  }]
}
```

Episode 81 belongs to the first season **inside series 17**. If group 42 combines the original show and this sequel, the same episode may occupy season 2 of the combined show. Save the correspondence between ordering group ID and display season. Preserve ordering group names and images when appropriate. Resolve episode links by local ID. A missing `ShokoEpisodeID` needs proof from another source or an unresolved entry. A placed special can occur in both a regular group and the specials group. Keep its canonical special entry once and retain its placement separately.

## One file from discovery to refresh

1. **Discover.** With a scoped API key in the `apikey` header, page through `GET /api/v3/ManagedFolder/1/File?include=XRefs&page=1&pageSize=100`. Suppose file 527 lists series 17 and episode 81. Check that its location belongs under the configured media mount. Inspect all file references, including split percentages. See the [API guide](shoko-api.md) for the response shape, permissions and missing links.
2. **Read the labels.** Fetch `/Series/17?includeDataFrom=AniDB`, its preferred order, `/Series/17/Episode?includeDataFrom=AniDB&page=1&pageSize=100` and `/Group/42`. Resolve the episode by ID. Series and episode names and preferred descriptions carry Shoko’s choices. Optional [tags and cast](https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Server/API/v3/Controllers/SeriesController.cs#L3326-L3466) can be added after identity is settled.
3. **Give Silo a readable path.** For the combined season-2 layout, create a file symlink under `Space Trio (2024)/Season 02/` with `S02E01` and stable IDs in its name. Validate that the link points to file 527. Keep links outside Shoko’s managed roots. If an existing Silo tree already agrees, a provider can also match against mapped originals without generating a second tree.
4. **Search.** The [SDK contract](https://github.com/Silo-Server/silo-plugin-sdk/blob/v0.40.0/proto/silo/plugin/v1/metadata_provider.proto#L45-L69) has no typed path field here. On initial match, the tested host sent one representative path in `provider_ids["_filepath"]`. A token in that path is evidence only when it matches the plugin’s own recorded entry. Return a real candidate with the show’s title and year. Silo decides whether to accept it.

```json
{
  "results": [{
    "provider_id": "group:42",
    "item_type": "series",
    "title": "Space Trio",
    "year": 2024,
    "provider_ids": {"shoko": "group:42"}
  }]
}
```

5. **Serve details.** The [adapter](silo-host.md) calls `GetMetadata` once it has a usable provider ID. This request has an optional path. `GetSeasons` supplies season 2’s name, synopsis and art from the sequel. `GetEpisodes` for season 2 returns episode 1’s details. The [host’s explicit-order validator](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/episode_order_admin.go#L59-L79) restricts provider selection to TVDB and TMDB. Serve the chosen Shoko layout as the default and make the paths agree with it.
6. **Refresh.** Resolve `group:42` without depending on a path. On a Shoko change, fetch updated data, compare it to published assignments and report changed link paths through [PollChanges](https://github.com/Silo-Server/silo-plugin-sdk/blob/v0.40.0/proto/silo/plugin/v1/scan_source.proto#L7-L63). A synopsis-only edit requires a metadata refresh even if every path stays the same.

## When a file is already in Silo

For an existing mapped path, [suffix lookup](shoko-api.md) can identify a file only after checking folder ID, relative path and size. OSHash and ED2K are different. With a trusted TMDB hint, Silo may blank the text query. [TMDB show lookup](https://github.com/ShokoAnime/ShokoServer/blob/fc4bbfa183280094060ed3a4d763098be5fccdfc/Shoko.Server/API/v3/Controllers/TmdbController.cs#L1821-L1848) can return several Shoko series. Never select the first simply because it came first. A title search is useful for review. A single representative match cannot prove the remaining files are in the right slots.

## Private artwork

The [current VFS plugin](https://github.com/crowquillx/silo-shoko-plugin/blob/596f21792aa5f50a314d7878df4ae9aba33f0f4a/main.go#L1651-L1707) returns the member series’ poster and falls back to the group poster. The optional [Season Posters companion](https://github.com/crowquillx/shoko-season-posters/blob/5f11da1a9b3314fc19b74398ca63c2aa4d32df00/src/Web/ShowPostersController.cs#L18-L43) supplies show and specials selections when installed. Neither solves Silo’s private-network image download restriction. One proposed local option is to write an actual image such as `Season 02/poster.jpg` into the generated directory and enable [Silo’s local artwork reader](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/nfo/series_depth.go#L23-L76). Verify cache refresh and image precedence on the target host. Do not expose Shoko or put credentials in image URLs.

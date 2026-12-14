# What Silo actually accepted

On 14 December 2026 I tested [Silo Server 304235a](https://github.com/Silo-Server/silo-server/tree/304235a89dfe9569269264cf2790b166fd1b492c) on Linux amd64. The tests use the real filename parser, matcher and metadata adapter with fake RPC responses and in-memory repositories. A separate test exercises the scanner on temporary symlinks. These are isolated host tests. They do not establish playback, database persistence, artwork handling, or compatibility with a particular installed server.

## Five synthetic matches

The [test](probes/metadata_test.go.txt) always returned one series candidate, *Space Trio* (2024), with a custom provider ID of `group:42`. Each path ended in `Season 02/Space Trio S02E01 [Shoko Group=42] [Shoko Episode=81].mkv`. Silo parsed season 2 episode 1 in all five cases. The last two cases inject a trusted TMDB hint directly into the match request. The numbers are synthetic.

| Show folder | Additional evidence | Result |
| --- | --- | --- |
| Space Trio (2024) | Shoko ID alone | Accepted |
| Space Trio | Shoko ID alone | Rejected |
| Unrelated (2024) | Shoko ID alone | Rejected |
| Space Trio (2024) | Trusted TMDB ID missing from candidate | Rejected |
| Unrelated (2024) | Candidate confirms trusted TMDB ID | Accepted |

All five initial searches received the representative path in `provider_ids["_filepath"]`. Both trusted-ID searches had an empty title query. On both accepted matches the adapter called details, seasons and episodes with the Shoko group ID. Scheduled refresh carried that ID without the path hint. This is why a generated path should preserve an accurate show title and premiere year, and why an unknown year needs a review path. The [selection logic](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/match_candidates.go#L965-L1068) considers other evidence too. A missing year alone does not predict every outcome.

The [scanner test](probes/scanner_test.go.txt) linked two distinct episode names to one file outside the generated folder. The scanner returned both logical paths. This verifies path enumeration only. Both links still point to the entire file and provide no playback offsets.

## Reproduce

From the Shokolo repo root, use a temporary checkout and the Go toolchain specified by Silo. The host's `silo_node` build tag avoids the native libvips dependency by disabling image processing. The selected tests do not process images.

```bash
set -eu
checkout=$(mktemp -d)
git clone --filter=blob:none --sparse https://github.com/Silo-Server/silo-server.git "$checkout"
git -C "$checkout" checkout --detach 304235a89dfe9569269264cf2790b166fd1b492c
git -C "$checkout" sparse-checkout set internal contracts migrations
for package in metadata scanner; do
  cp "docs/research/probes/${package}_test.go.txt" "$checkout/internal/$package/shokolo_probe_test.go"
done
cd "$checkout"
go test -tags silo_node -v ./internal/metadata ./internal/scanner \
  -run 'TestShokolo|TestCollectLogicalFilePaths_|TestPluginProviderAssetRequests|TestApplyAbsoluteLayout|TestUnseasonedAbsoluteNumbers'
```

## Builds and upstream tests

- Built [the SDK v0.40.0 example](https://github.com/Silo-Server/silo-plugin-sdk/tree/v0.40.0/examples/hello-scheduled-task) and inspected its manifest. Built [TVDB 1.6.2](https://github.com/Silo-Server/silo-plugin-metadata-tvdb/tree/2a57991f3d5195f1fbcbfb6c2e6f053409bbbd63), ran its tests and checked its manifest.
- Ran `go test ./...` against the [three plugin snapshots](existing-silo-plugins.md). The crowquillx and Baine suites passed. RickDB's binary built, but test compilation failed on stale TMDB references such as `tmdbLanguage` and mismatched method signatures. This distinguishes a failing test suite from a failed plugin build.
- No third-party plugin was installed. No live Shoko or Silo credentials, server or library were used.

## Rebuilding a group in the existing plugin

A [third probe](probes/group_test.go.txt) ran against the actual [v0.9.0 numbering functions](https://github.com/crowquillx/silo-shoko-plugin/blob/596f21792aa5f50a314d7878df4ae9aba33f0f4a/internal/topology/group.go#L18-L87). The order was initially TV, sequel. Rebuilding it as TV, film, sequel moved the same sequel from S02E01 to S03E01. A separate synthetic boundary case gave both Special 401 and Credit 1 the coordinate S00E401. These checks reproduce the behavior. They do not establish how often it occurs in a real collection.

Run from the Shokolo repository root.

```bash
set -eu
plugin=$(mktemp -d)
git clone https://github.com/crowquillx/silo-shoko-plugin.git "$plugin"
git -C "$plugin" checkout --detach 596f21792aa5f50a314d7878df4ae9aba33f0f4a
cp docs/research/probes/group_test.go.txt "$plugin/internal/topology/shokolo_probe_test.go"
cd "$plugin"
go test -v ./internal/topology -run TestShokoloSeasonStability
```

The host’s [two NFO conflict tests](https://github.com/Silo-Server/silo-server/blob/304235a89dfe9569269264cf2790b166fd1b492c/internal/metadata/nfo/series_depth_test.go#L49-L95) also passed. Season 02 beat the sidecar’s season 7, and S01E03 beat its sidecar’s season 4 episode 9. Reproduce with `go test -tags silo_node ./internal/metadata/nfo -run 'TestGetSeasons_NumberConflict|TestGetEpisodes_NumberConflict|TestSeasonArtwork'` in the host checkout.

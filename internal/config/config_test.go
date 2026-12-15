package config

import (
	"path/filepath"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestDecodeConnection(t *testing.T) {
	value, err := structpb.NewStruct(map[string]any{
		"base_url":           "http://shoko:8111",
		"api_key":            "secret",
		"state_dir":          "/var/lib/shokolo",
		"vfs_root":           "/srv/silo/shoko-vfs",
		"managed_folder_map": `{"1":"/media/anime"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := Decode([]*pluginv1.ConfigEntry{{Key: connectionKey, Value: value}})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.SyncSidecars || cfg.MergeSeasons || cfg.StructureMode != "tmdb" || cfg.TMDBOrdering != "shoko_preferred" || cfg.SeasonOrdering != "pinned_preferred" {
		t.Fatal("unexpected structure or sidecar defaults")
	}
	for _, field := range []string{"structure_mode", "season_ordering", "tmdb_ordering"} {
		value.Fields[field] = structpb.NewStringValue("invalid")
		if _, err := Decode([]*pluginv1.ConfigEntry{{Key: connectionKey, Value: value}}); err == nil {
			t.Fatal(field)
		}
		delete(value.Fields, field)
	}
	if cfg.StateDir != "/var/lib/shokolo" {
		t.Fatalf("state_dir = %q", cfg.StateDir)
	}
	for _, dir := range []string{"relative", "/srv/silo", "/srv/silo/shoko-vfs/state", "/media/anime", "/media/anime/state"} {
		cfg.StateDir = dir
		if cfg.Validate() == nil {
			t.Errorf("accepted invalid state_dir %q", dir)
		}
	}
	if cfg.ManagedFolderMap[1] != "/media/anime" {
		t.Fatalf("managed folder map = %#v", cfg.ManagedFolderMap)
	}
}

func TestDecodeRejectsOverlappingRoots(t *testing.T) {
	value, err := structpb.NewStruct(map[string]any{
		"base_url":           "http://shoko:8111",
		"api_key":            "secret",
		"vfs_root":           "/media/anime/vfs",
		"managed_folder_map": `{"1":"/media/anime"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decode([]*pluginv1.ConfigEntry{{Key: connectionKey, Value: value}}); err == nil {
		t.Fatal("overlapping roots were accepted")
	}
}

func TestDecodePublicImageURL(t *testing.T) {
	decode := func(imageURL string) (Connection, error) {
		value, err := structpb.NewStruct(map[string]any{
			"base_url":           "http://shoko:8111",
			"image_mode":         "public_url",
			"image_base_url":     imageURL,
			"api_key":            "secret",
			"vfs_root":           "/srv/silo/shoko-vfs",
			"managed_folder_map": `{"1":"/media/anime"}`,
		})
		if err != nil {
			t.Fatal(err)
		}
		return Decode([]*pluginv1.ConfigEntry{{Key: connectionKey, Value: value}})
	}

	if _, err := decode(""); err == nil {
		t.Fatal("the public URL mode was accepted without a URL")
	}
	cfg, err := decode(" https://shoko-images.example.com ")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ImageURLBase() != "https://shoko-images.example.com" {
		t.Fatalf("images use %q", cfg.ImageURLBase())
	}
	for _, bad := range []string{"shoko-images.example.com", "ftp://shoko", "https://user:pass@shoko", "https://shoko?x=1"} {
		if _, err := decode(bad); err == nil {
			t.Fatalf("image_base_url %q was accepted", bad)
		}
	}
}

func TestDecodeImageModes(t *testing.T) {
	decode := func(extra map[string]any) (Connection, error) {
		raw := map[string]any{
			"base_url":           "http://shoko:8111",
			"api_key":            "secret",
			"vfs_root":           "/srv/silo/shoko-vfs",
			"managed_folder_map": `{"1":"/media/anime"}`,
		}
		for key, value := range extra {
			raw[key] = value
		}
		value, err := structpb.NewStruct(raw)
		if err != nil {
			t.Fatal(err)
		}
		return Decode([]*pluginv1.ConfigEntry{{Key: connectionKey, Value: value}})
	}

	cfg, err := decode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ImageMode != ImageDirect || cfg.ImageURLBase() != "http://shoko:8111" {
		t.Fatalf("default mode = %q, images use %q", cfg.ImageMode, cfg.ImageURLBase())
	}
	s3 := map[string]any{
		"image_mode":           "s3",
		"s3_endpoint":          "https://s3.example.com",
		"s3_region":            "garage",
		"s3_bucket":            "shoko-images",
		"s3_access_key_id":     "key",
		"s3_secret_access_key": "secret",
	}
	cfg, err = decode(s3)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ImageMode != ImageS3 || cfg.ImageS3.Bucket != "shoko-images" || cfg.ImageS3.Region != "garage" {
		t.Fatalf("S3 config = %#v", cfg.ImageS3)
	}
	for name, change := range map[string]map[string]any{
		"missing bucket":  {"s3_bucket": ""},
		"missing secret":  {"s3_secret_access_key": ""},
		"endpoint path":   {"s3_endpoint": "https://s3.example.com/shoko-images"},
		"endpoint scheme": {"s3_endpoint": "s3.example.com"},
		"unknown mode":    {"image_mode": "ftp"},
	} {
		broken := map[string]any{}
		for key, value := range s3 {
			broken[key] = value
		}
		for key, value := range change {
			broken[key] = value
		}
		if _, err := decode(broken); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}

func TestDecodeLiveUpdatesAndSiloRefresh(t *testing.T) {
	decode := func(extra map[string]any) (Connection, error) {
		raw := map[string]any{
			"base_url":           "http://shoko:8111",
			"api_key":            "secret",
			"vfs_root":           "/srv/silo/shoko-vfs",
			"managed_folder_map": `{"1":"/media/anime"}`,
		}
		for key, value := range extra {
			raw[key] = value
		}
		return decodeRaw(raw)
	}
	cfg, err := decode(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.LiveUpdates || cfg.SiloBaseURL != "" || cfg.SiloAPIKey != "" || cfg.IntroDBAPIKey != "" || cfg.ShortSeasonTitles || !cfg.Animap {
		t.Fatalf("defaults = %#v", cfg)
	}
	cfg, err = decode(map[string]any{"live_updates": false, "silo_base_url": "http://silo:8080/", "silo_api_key": "sa_key", "introdb_api_key": " tidb_key ", "short_season_titles": true, "animap": false})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LiveUpdates || cfg.SiloBaseURL != "http://silo:8080" || cfg.SiloAPIKey != "sa_key" || cfg.IntroDBAPIKey != "tidb_key" || !cfg.ShortSeasonTitles || cfg.Animap {
		t.Fatalf("decoded = %#v", cfg)
	}
	for _, extra := range []map[string]any{
		{"silo_base_url": "http://silo:8080"},
		{"silo_api_key": "sa_key"},
		{"silo_base_url": "silo:8080", "silo_api_key": "sa_key"},
	} {
		if _, err := decode(extra); err == nil {
			t.Fatalf("accepted %v", extra)
		}
	}
}

func TestMetadataPreferences(t *testing.T) {
	const start = `{"base_url":"http://shoko:8111","api_key":"key","vfs_root":"/out","managed_folder_map":{"1":"/media"}`
	cfg, err := DecodeJSON([]byte(start + "}"))
	if err != nil || !cfg.EmitExternalEpisodeIDs {
		t.Fatal(err, cfg.EmitExternalEpisodeIDs)
	}
	cfg, err = DecodeJSON([]byte(start + `,"emit_external_episode_ids":false,"title_language":" ja ","overview_language":"en","include_tags":"Drama, User","exclude_tags":"Hidden"}`))
	if err != nil || cfg.EmitExternalEpisodeIDs || cfg.TitleLanguage != "ja" || cfg.OverviewLanguage != "en" || cfg.IncludeTags != "Drama, User" || cfg.ExcludeTags != "Hidden" {
		t.Fatal("configuration did not round trip", err)
	}
}

func TestLocalImagesAndThemeDefaults(t *testing.T) {
	raw := map[string]any{"base_url": "http://shoko", "api_key": "secret", "managed_folder_map": `{"1":"/media"}`, "vfs_root": "/vfs", "image_mode": "local"}
	cfg, err := decodeRaw(raw)
	if err != nil || cfg.ImageMode != ImageLocal || cfg.ThemeSync || cfg.ThemeWriteBack {
		t.Fatal(err)
	}
	raw["theme_sync"], raw["theme_write_back"] = true, true
	cfg, err = decodeRaw(raw)
	if err != nil || !cfg.ThemeSync || !cfg.ThemeWriteBack {
		t.Fatal(err)
	}
}

func TestDefaultVFSRootAndBaseURLNormalization(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg, err := decodeRaw(map[string]any{
		"base_url":           "http://192.168.4.101:8111/webui/dashboard",
		"api_key":            "secret",
		"managed_folder_map": `{"1":"/media/anime"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.VFSRoot != filepath.Join(home, "shokolo-vfs") {
		t.Fatalf("default vfs_root = %q, want %q", cfg.VFSRoot, filepath.Join(home, "shokolo-vfs"))
	}
	if cfg.BaseURL != "http://192.168.4.101:8111" {
		t.Fatalf("normalized base_url = %q", cfg.BaseURL)
	}
	for input, want := range map[string]string{
		"http://shoko:8111/swagger/index.html": "http://shoko:8111",
		"http://shoko:8111/api/v3/Series":      "http://shoko:8111",
		"https://example.com/shoko/webui/":     "https://example.com/shoko",
		"http://shoko:8111/":                   "http://shoko:8111",
	} {
		if got := normalizeShokoBaseURL(input); got != want {
			t.Fatalf("normalizeShokoBaseURL(%q) = %q, want %q", input, got, want)
		}
	}
}

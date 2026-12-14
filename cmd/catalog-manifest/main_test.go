package main

import (
	"encoding/json"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
)

func TestShokoloCatalogManifest(t *testing.T) {
	const version = "0.10.0-dev"
	data, err := encodeCatalogManifest("../../manifest.json", version)
	if err != nil {
		t.Fatal(err)
	}
	var m pluginv1.PluginManifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	if err := publicmanifest.Validate(&m); err != nil {
		t.Fatal(err)
	}
	if m.PluginId != "shokolo.shoko" || !m.StayRunning || m.Version != version {
		t.Fatalf("invalid catalog entry %s", &m)
	}
	want := map[string]string{
		"metadata_provider.v1":   "shokolo",
		"image_resolver.v1":      "shokolo",
		"scheduled_task.v1":      "reconcile",
		"scan_source.v1":         "shokolo",
		"marker_provider.v1":     "shokolo_theintrodb",
		"watch_sync_provider.v1": "shokolo",
		"http_routes.v1":         "shokolo",
	}
	if len(m.HttpRoutes) != 5 {
		t.Fatal(m.HttpRoutes)
	}
	for _, route := range m.HttpRoutes {
		if route.Access != "admin" {
			t.Fatal(route)
		}
	}
	for _, c := range m.Capabilities {
		if id, ok := want[c.Type]; !ok || c.Id != id {
			t.Errorf("unexpected capability %s/%s", c.Type, c.Id)
		}
		delete(want, c.Type)
		switch c.Type {
		case "metadata_provider.v1":
			if c.Metadata.AsMap()["default_enabled"] != false {
				t.Error("metadata must be explicitly disabled by default")
			}
		case "image_resolver.v1":
			schemes := c.Metadata.GetFields()["schemes"].GetListValue().GetValues()
			if len(schemes) != 1 || schemes[0].GetStringValue() != "shokolo" {
				t.Errorf("schemes = %v", schemes)
			}
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing capabilities %v", want)
	}
}

package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func main() {
	path := flag.String("manifest", "", "path to the plugin manifest")
	version := flag.String("version", "", "catalog version")
	flag.Parse()
	if flag.NArg() == 2 && flag.NFlag() == 0 {
		*path, *version = flag.Arg(0), flag.Arg(1)
	} else if flag.NArg() != 0 || *path == "" || *version == "" {
		fmt.Fprintln(os.Stderr, "usage: catalog-manifest -manifest <file> -version <version>")
		os.Exit(2)
	}
	encoded, err := encodeCatalogManifest(*path, *version)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if _, err := os.Stdout.Write(encoded); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func encodeCatalogManifest(path, version string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read plugin manifest: %w", err)
	}
	// The SDK loader discards unknown fields. Decode strictly so a typo
	// cannot silently disable a capability when publishing the catalog.
	manifest := new(pluginv1.PluginManifest)
	if err := protojson.Unmarshal(raw, manifest); err != nil {
		return nil, fmt.Errorf("load plugin manifest: %w", err)
	}
	manifest.Version = version
	manifest.Checksum = ""
	if err := publicmanifest.ValidateCatalogPresentation(manifest, "https://github.com/Ari-03-inc/shokolo"); err != nil {
		return nil, fmt.Errorf("validate plugin manifest: %w", err)
	}

	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode catalog manifest: %w", err)
	}
	encoded = append(encoded, '\n')

	var roundTrip pluginv1.PluginManifest
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		return nil, fmt.Errorf("verify catalog manifest encoding: %w", err)
	}
	if !proto.Equal(manifest, &roundTrip) {
		return nil, fmt.Errorf("catalog manifest did not preserve all manifest fields")
	}
	return encoded, nil
}

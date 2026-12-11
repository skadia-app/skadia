package main

import (
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/config"
	"github.com/skadia-app/skadia/services/api/internal/offlinemap"
)

func TestOfflineMapStoreConfig(t *testing.T) {
	local := offlineMapStoreConfig(&config.Config{OfflineMapStore: "auto", StorageMode: "local", OfflineMapDir: "/data/offline-map"})
	if local.Kind != offlinemap.StoreKindLocal || local.Dir != "/data/offline-map" {
		t.Fatalf("auto on local storage = %+v", local)
	}
	if store, err := offlinemap.NewStore(local); err != nil || store.Kind() != offlinemap.StoreKindLocal {
		t.Fatalf("local store: %v %v", store, err)
	}

	cfg := &config.Config{
		OfflineMapStore:    "s3",
		OfflineMapDir:      "/data/offline-map",
		S3Endpoint:         "http://garage:3900",
		S3AccessKey:        "access",
		S3SecretKey:        "secret",
		S3Region:           "garage",
		S3ForcePathStyle:   true,
		S3BucketOfflineMap: "skadia-offline-map",
	}
	got := offlineMapStoreConfig(cfg)
	want := offlinemap.StoreConfig{
		Kind: offlinemap.StoreKindS3,
		Dir:  "/data/offline-map",
		S3: offlinemap.S3Config{
			Endpoint:       "http://garage:3900",
			AccessKey:      "access",
			SecretKey:      "secret",
			Region:         "garage",
			ForcePathStyle: true,
			Bucket:         "skadia-offline-map",
		},
	}
	if got != want {
		t.Fatalf("s3 = %+v, want %+v", got, want)
	}
	if store, err := offlinemap.NewStore(got); err != nil || store.Kind() != offlinemap.StoreKindS3 {
		t.Fatalf("s3 store: %v %v", store, err)
	}
}

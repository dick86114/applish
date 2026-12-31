package publish

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/manifest"
)

func TestStorageUsageAPI(t *testing.T) {
	env := adminEnv(t, nil)
	cookie := env.mustLogin(t)
	fixedNow := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return fixedNow })
	setRetention(t, env, 5, 0, false)

	dataD := []byte("payload-0.9.0")
	dataA := []byte("payload-1.0.0")
	dataB := []byte("payload-1.0.1-longer")
	dataC := []byte("payload-android-2.0.0")
	m09 := macManifest("0.9.0", assetFor("arm64", "MyToken-0.9.0.dmg", dataD))
	mustPublish(t, env, m09, dataD)
	m10 := macManifest("1.0.0", assetFor("arm64", "MyToken-1.0.0.dmg", dataA))
	mustPublish(t, env, m10, dataA)
	mBeta := macManifest("1.0.0", assetFor("arm64", "MyToken-1.0.0.dmg", dataA))
	mBeta.Channel = "beta"
	mustPublish(t, env, mBeta, dataA)
	m11 := macManifest("1.0.1", assetFor("arm64", "MyToken-1.0.1.dmg", dataB))
	mustPublish(t, env, m11, dataB)
	and := androidManifest("2.0.0", 200, "MyToken-2.0.0.apk", dataC)
	mustPublish(t, env, and, dataC)

	res := env.apiJSON(t, http.MethodGet, "/api/v1/admin/products/mytoken/storage", nil, []*http.Cookie{cookie})
	if res.status != 200 {
		t.Fatalf("GET storage status=%d body=%s", res.status, res.body)
	}
	if res.header.Get("Cache-Control") != "no-store" {
		t.Errorf("storage Cache-Control = %q", res.header.Get("Cache-Control"))
	}
	var usage StorageUsage
	if err := json.Unmarshal(res.body, &usage); err != nil {
		t.Fatalf("decode storage: %v", err)
	}
	// Stable and beta each store their own physical copy of 1.0.0 (channel
	// isolation); every copy is counted.
	wantTotal := int64(len(dataD) + 2*len(dataA) + len(dataB) + len(dataC))
	if usage.Product != "mytoken" || usage.TotalBytes != wantTotal || usage.FilesBytes != wantTotal {
		t.Errorf("storage totals = %+v, want %d", usage, wantTotal)
	}
	if usage.Disk == nil || usage.Disk.TotalBytes <= 0 || usage.Disk.FreeBytes < 0 || usage.Disk.FreeBytes > usage.Disk.TotalBytes {
		t.Errorf("disk = %+v", usage.Disk)
	}
	if len(usage.Platforms) != 2 || usage.Platforms[0].Platform != "mac" || usage.Platforms[1].Platform != "android" {
		t.Fatalf("platforms = %+v", usage.Platforms)
	}
	mac := usage.Platforms[0]
	if mac.TotalBytes != int64(len(dataD)+2*len(dataA)+len(dataB)) {
		t.Errorf("mac totalBytes = %d, want %d (per-channel 1.0.0 copies counted separately)", mac.TotalBytes, len(dataD)+2*len(dataA)+len(dataB))
	}
	if len(mac.Versions) != 3 || mac.Versions[0].Version != "1.0.1" || mac.Versions[1].Version != "1.0.0" || mac.Versions[2].Version != "0.9.0" {
		t.Fatalf("mac versions = %+v", mac.Versions)
	}
	v11 := mac.Versions[0]
	if v11.Bytes != int64(len(dataB)) || len(v11.Files) != 1 || v11.Files[0].Filename != "MyToken-1.0.1.dmg" || v11.Files[0].Size != int64(len(dataB)) {
		t.Errorf("1.0.1 storage = %+v", v11)
	}
	if len(v11.Channels) != 1 || v11.Channels[0] != (ChannelStorage{Channel: "stable", IsLatest: true, InHistory: true}) ||
		!v11.IsLatestAnyChannel || v11.Deletable {
		t.Errorf("1.0.1 channel flags = %+v", v11)
	}
	v10 := mac.Versions[1]
	if v10.Bytes != int64(2*len(dataA)) {
		t.Errorf("version 1.0.0 bytes = %d, want %d (stable + beta channel copies)", v10.Bytes, 2*len(dataA))
	}
	if len(v10.Files) != 2 ||
		v10.Files[0].Channel != "stable" || v10.Files[1].Channel != "beta" ||
		v10.Files[0].Size != int64(len(dataA)) || v10.Files[1].Size != int64(len(dataA)) {
		t.Errorf("version 1.0.0 files = %+v", v10.Files)
	}
	if len(v10.Channels) != 2 ||
		v10.Channels[0] != (ChannelStorage{Channel: "stable", IsLatest: false, InHistory: true}) ||
		v10.Channels[1] != (ChannelStorage{Channel: "beta", IsLatest: true, InHistory: true}) {
		t.Errorf("shared version channels = %+v", v10.Channels)
	}
	if !v10.IsLatestAnyChannel || v10.Deletable {
		t.Errorf("1.0.0 latest/deletable = %v/%v, want true/false (beta latest)", v10.IsLatestAnyChannel, v10.Deletable)
	}
	v09 := mac.Versions[2]
	if v09.Bytes != int64(len(dataD)) || v09.IsLatestAnyChannel || !v09.Deletable {
		t.Errorf("0.9.0 flags = %+v", v09)
	}
	if len(v09.Channels) != 1 || v09.Channels[0] != (ChannelStorage{Channel: "stable", IsLatest: false, InHistory: true}) {
		t.Errorf("0.9.0 channels = %+v", v09.Channels)
	}
	android := usage.Platforms[1]
	if android.TotalBytes != int64(len(dataC)) || len(android.Versions) != 1 {
		t.Fatalf("android storage = %+v", android)
	}
	av := android.Versions[0]
	if av.Version != "2.0.0" || av.VersionCode != 200 || av.Bytes != int64(len(dataC)) || !av.IsLatestAnyChannel || av.Deletable {
		t.Errorf("android version = %+v", av)
	}

	// Missing files (and a missing version directory) are tolerated: the
	// storage response stays 200 and reports the remaining bytes.
	b11 := filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", "stable", "1.0.1", "MyToken-1.0.1.dmg")
	if err := os.Remove(b11); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", "stable", "0.9.0")); err != nil {
		t.Fatal(err)
	}
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/products/mytoken/storage", nil, []*http.Cookie{cookie})
	if res.status != 200 {
		t.Fatalf("storage with missing files status=%d body=%s", res.status, res.body)
	}
	var afterMissing StorageUsage
	if err := json.Unmarshal(res.body, &afterMissing); err != nil {
		t.Fatal(err)
	}
	wantAfter := int64(2*len(dataA) + len(dataC))
	if afterMissing.TotalBytes != wantAfter || afterMissing.FilesBytes != wantAfter {
		t.Errorf("totals after missing files = %d/%d, want %d", afterMissing.TotalBytes, afterMissing.FilesBytes, wantAfter)
	}
	afterMac := afterMissing.Platforms[0]
	if afterMac.TotalBytes != int64(2*len(dataA)) || len(afterMac.Versions) != 3 {
		t.Errorf("mac after missing files = %+v", afterMac)
	}
	for _, v := range afterMac.Versions {
		if v.Version == "1.0.1" || v.Version == "0.9.0" {
			if v.Bytes != 0 || len(v.Files) != 0 {
				t.Errorf("missing version %s storage = bytes=%d files=%#v", v.Version, v.Bytes, v.Files)
			}
		}
	}

	// Empty product returns an empty platforms array (not null) and a disk block.
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/products/other/storage", nil, []*http.Cookie{cookie})
	if res.status != 200 {
		t.Fatalf("other storage status=%d body=%s", res.status, res.body)
	}
	if strings.Contains(string(res.body), `"platforms":null`) || strings.Contains(string(res.body), `"platforms": null`) {
		t.Errorf("empty platforms encoded as null: %s", res.body)
	}
	var empty StorageUsage
	_ = json.Unmarshal(res.body, &empty)
	if empty.Product != "other" || empty.TotalBytes != 0 || len(empty.Platforms) != 0 || empty.Disk == nil {
		t.Errorf("other storage = %+v", empty)
	}

	// Unknown/invalid products and wrong method.
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/products/nope/storage", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusNotFound, "product_not_found")
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/products/Bad/storage", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusBadRequest, "invalid_product")
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/products/mytoken/storage", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusMethodNotAllowed, "method_not_allowed")
	if allow := res.header.Get("Allow"); allow != "GET" {
		t.Errorf("storage Allow = %q", allow)
	}
}

func TestSweepOrphansAndDryRun(t *testing.T) {
	env := adminEnv(t, nil)
	cookie := env.mustLogin(t)
	fixedNow := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return fixedNow })
	setRetention(t, env, 5, 0, false)

	data1 := []byte("sweep valid 1.0.0")
	m1 := macManifest("1.0.0", assetFor("arm64", "MyToken-1.0.0.dmg", data1))
	mustPublish(t, env, m1, data1)
	data2 := []byte("sweep valid 1.0.1")
	m2 := macManifest("1.0.1", assetFor("arm64", "MyToken-1.0.1.dmg", data2))
	mustPublish(t, env, m2, data2)
	data3 := []byte("sweep valid android 2.0.0")
	and := androidManifest("2.0.0", 200, "MyToken-2.0.0.apk", data3)
	mustPublish(t, env, and, data3)

	filesRoot := filepath.Join(env.cfg.DataDir, "files", "mytoken")
	writeOrphan := func(platform, channel, version, filename string, size int) int64 {
		dir := filepath.Join(filesRoot, platform, channel, version)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filename), []byte(strings.Repeat("z", size)), 0o644); err != nil {
			t.Fatal(err)
		}
		return int64(size)
	}
	orphanMac := writeOrphan("mac", "stable", "9.9.9", "Orphan-9.9.9.dmg", 17)
	orphanAndroid := writeOrphan("android", "stable", "8.8.8", "Orphan-8.8.8.apk", 23)
	corruptOrphan := writeOrphan("mac", "stable", "7.7.7", "Corrupt-7.7.7.dmg", 11)

	// Legacy-layout directories (<platform>/<version>/) are never swept: both
	// an orphan legacy directory and old-layout files of a valid version stay
	// on disk for historical link compatibility.
	legacyOrphanDir := filepath.Join(filesRoot, "mac", "9.9.8")
	if err := os.MkdirAll(legacyOrphanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyOrphanDir, "Legacy-9.9.8.dmg"), []byte("legacy-orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacyValidDir := filepath.Join(filesRoot, "mac", "1.0.0")
	if err := os.MkdirAll(legacyValidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyValidDir, "Legacy-1.0.0.dmg"), []byte("legacy-valid"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A corrupt version manifest is not a valid manifest: the directory is an
	// orphan candidate.
	stableVersions := filepath.Join(env.cfg.DataDir, "manifests", "mytoken", "mac", "stable", "versions")
	if err := os.WriteFile(filepath.Join(stableVersions, "7.7.7.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A channel version directory referenced by that channel's latest.json
	// (even without a version manifest) must be kept.
	latestOnlyDir := filepath.Join(filesRoot, "mac", "preview", "6.6.6")
	if err := os.MkdirAll(latestOnlyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(latestOnlyDir, "Keep-6.6.6.dmg"), []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	previewDir := filepath.Join(env.cfg.DataDir, "manifests", "mytoken", "mac", "preview")
	if err := os.MkdirAll(previewDir, 0o755); err != nil {
		t.Fatal(err)
	}
	latestOnly := diskManifest("mytoken", "mac", "preview", "6.6.6", 0, "latest only")
	latestOnlyData, err := manifest.Marshal(latestOnly)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(previewDir, "latest.json"), latestOnlyData, 0o644); err != nil {
		t.Fatal(err)
	}

	// Symbolic links must never be followed or deleted: a symlinked version
	// directory and a symlink embedded inside an orphan directory are both
	// skipped.
	outsideDir := t.TempDir()
	sentinel := filepath.Join(outsideDir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("do-not-touch"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(filesRoot, "mac", "stable", "5.5.5")); err != nil {
		t.Fatal(err)
	}
	symlinkInside := filepath.Join(filesRoot, "mac", "stable", "4.4.4")
	if err := os.MkdirAll(symlinkInside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symlinkInside, "real.dmg"), []byte("real"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, filepath.Join(symlinkInside, "link.dmg")); err != nil {
		t.Fatal(err)
	}

	// dryRun lists candidates and changes nothing.
	res := env.apiJSON(t, http.MethodPost, "/api/v1/admin/products/mytoken/sweep", map[string]any{"dryRun": true}, []*http.Cookie{cookie})
	if res.status != 200 {
		t.Fatalf("sweep dryRun status=%d body=%s", res.status, res.body)
	}
	if res.header.Get("Cache-Control") != "no-store" {
		t.Errorf("sweep Cache-Control = %q", res.header.Get("Cache-Control"))
	}
	var preview SweepResult
	if err := json.Unmarshal(res.body, &preview); err != nil {
		t.Fatalf("decode sweep preview: %v", err)
	}
	if !preview.DryRun || len(preview.Deleted) != 0 || preview.FreedBytes != 0 {
		t.Errorf("sweep preview header = %+v", preview)
	}
	gotCandidates := map[string]SweepCandidate{}
	for _, c := range preview.Candidates {
		gotCandidates[c.Platform+"/"+c.Channel+"/"+c.Version] = c
	}
	if len(preview.Candidates) != 3 {
		t.Fatalf("sweep candidates = %+v", preview.Candidates)
	}
	if gotCandidates["mac/stable/9.9.9"].Bytes != orphanMac || gotCandidates["mac/stable/9.9.9"].Channel != "stable" ||
		gotCandidates["android/stable/8.8.8"].Bytes != orphanAndroid ||
		gotCandidates["mac/stable/7.7.7"].Bytes != corruptOrphan {
		t.Errorf("sweep candidate bytes = %+v", gotCandidates)
	}
	if _, exists := gotCandidates["mac//9.9.8"]; exists {
		t.Error("legacy-layout orphan directory was listed as a sweep candidate")
	}
	if _, err := os.Stat(filepath.Join(filesRoot, "mac", "stable", "9.9.9")); err != nil {
		t.Errorf("dryRun deleted orphan: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filesRoot, "android", "stable", "8.8.8")); err != nil {
		t.Errorf("dryRun deleted android orphan: %v", err)
	}

	// Execute sweep: channel-layout orphans are deleted, valid versions and
	// latest-only channel dirs remain, legacy-layout dirs and symlink targets
	// are untouched.
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/products/mytoken/sweep", map[string]any{"dryRun": false}, []*http.Cookie{cookie})
	if res.status != 200 {
		t.Fatalf("sweep execute status=%d body=%s", res.status, res.body)
	}
	var executed SweepResult
	if err := json.Unmarshal(res.body, &executed); err != nil {
		t.Fatal(err)
	}
	if executed.DryRun || len(executed.Deleted) != 3 || executed.FreedBytes != orphanMac+orphanAndroid+corruptOrphan {
		t.Errorf("sweep executed = %+v", executed)
	}
	for _, rel := range [][]string{
		{"mac", "stable", "9.9.9"}, {"android", "stable", "8.8.8"}, {"mac", "stable", "7.7.7"},
	} {
		if _, err := os.Stat(filepath.Join(filesRoot, rel[0], rel[1], rel[2])); !os.IsNotExist(err) {
			t.Errorf("orphan %v not deleted: err=%v", rel, err)
		}
	}
	for _, rel := range [][]string{
		{"mac", "stable", "1.0.0"}, {"mac", "stable", "1.0.1"}, {"android", "stable", "2.0.0"},
		{"mac", "preview", "6.6.6"}, {"mac", "9.9.8"}, {"mac", "1.0.0"},
	} {
		if _, err := os.Stat(filepath.Join(append([]string{filesRoot}, rel...)...)); err != nil {
			t.Errorf("valid/kept/legacy directory %v was removed: %v", rel, err)
		}
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "do-not-touch" {
		t.Errorf("symlink target modified: data=%q err=%v", data, err)
	}
	if _, err := os.Lstat(filepath.Join(filesRoot, "mac", "stable", "5.5.5")); err != nil {
		t.Errorf("symlinked version directory was removed/changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filesRoot, "mac", "stable", "4.4.4", "real.dmg")); err != nil {
		t.Errorf("directory containing a symlink was partially removed: %v", err)
	}
	if latest := env.latest("mytoken", "mac", "stable"); latest.Version != "1.0.1" {
		t.Errorf("sweep changed latest: %q", latest.Version)
	}
	h, _ := env.history("mytoken", "mac", "stable")
	if len(h.Releases) != 2 || h.Releases[0].Version != "1.0.1" {
		t.Errorf("sweep changed stable history: %+v", h.Releases)
	}
	logs := env.logs.String()
	if !strings.Contains(logs, "sweep completed") || !strings.Contains(logs, "freedBytes") {
		t.Errorf("sweep logs missing summary:\n%s", logs)
	}

	// Second sweep ({} defaults to dryRun=true preview) finds nothing more;
	// symlinked entries stay skipped.
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/products/mytoken/sweep", map[string]any{}, []*http.Cookie{cookie})
	if res.status != 200 {
		t.Fatalf("second sweep status=%d body=%s", res.status, res.body)
	}
	var again SweepResult
	_ = json.Unmarshal(res.body, &again)
	if !again.DryRun || len(again.Candidates) != 0 || len(again.Deleted) != 0 || again.FreedBytes != 0 {
		t.Errorf("second sweep = %+v", again)
	}

	// Errors and method checks.
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/products/nope/sweep", map[string]any{}, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusNotFound, "product_not_found")
	res = env.apiJSON(t, http.MethodGet, "/api/v1/admin/products/mytoken/sweep", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusMethodNotAllowed, "method_not_allowed")
	res = env.apiReq(t, http.MethodPost, "/api/v1/admin/products/mytoken/sweep", strings.NewReader(`{"dryRun":`), "application/json", []*http.Cookie{cookie}, nil)
	expectError(t, res.status, res.body, http.StatusBadRequest, "invalid_request")
}

func TestDeleteVersionPathSafety(t *testing.T) {
	env := adminEnv(t, nil)
	cookie := env.mustLogin(t)
	fixedNow := time.Date(2026, 12, 24, 6, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return fixedNow })
	setRetention(t, env, 5, 0, false)

	data09 := []byte("safe 0.9.0")
	m09 := macManifest("0.9.0", assetFor("arm64", "MyToken-0.9.0.dmg", data09))
	mustPublish(t, env, m09, data09)
	data10 := []byte("safe 1.0.0")
	m10 := macManifest("1.0.0", assetFor("arm64", "MyToken-1.0.0.dmg", data10))
	mustPublish(t, env, m10, data10)
	data11 := []byte("safe 1.0.1")
	m11 := macManifest("1.0.1", assetFor("arm64", "MyToken-1.0.1.dmg", data11))
	mustPublish(t, env, m11, data11)
	data12 := []byte("safe 1.0.2")
	m12 := macManifest("1.0.2", assetFor("arm64", "MyToken-1.0.2.dmg", data12))
	mustPublish(t, env, m12, data12)

	filesRoot := filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", "stable")
	// A legacy shared directory that must never be removed or inspected by delete.
	legacySharedDir := filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", "1.0.0")
	if err := os.MkdirAll(legacySharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacySentinel := filepath.Join(legacySharedDir, "Legacy-1.0.0.dmg")
	if err := os.WriteFile(legacySentinel, []byte("legacy-shared"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifestsRoot := filepath.Join(env.cfg.DataDir, "manifests", "mytoken", "mac", "stable", "versions")

	// A: the version directory itself is a symlink pointing outside the data dir.
	outsideDir := t.TempDir()
	sentinel := filepath.Join(outsideDir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir11 := filepath.Join(filesRoot, "1.0.1")
	if err := os.RemoveAll(dir11); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, dir11); err != nil {
		t.Fatal(err)
	}
	res := env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/1.0.1", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusConflict, "unsafe_path")
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "outside-secret" {
		t.Errorf("symlink target modified by rejected delete: %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(manifestsRoot, "1.0.1.json")); err != nil {
		t.Errorf("rejected delete removed the version manifest (partial delete): %v", err)
	}

	// B: a symlink inside the version directory pointing outside.
	outsideFile := filepath.Join(t.TempDir(), "outside-file.txt")
	if err := os.WriteFile(outsideFile, []byte("outside-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(filesRoot, "1.0.0", "evil.dmg")); err != nil {
		t.Fatal(err)
	}
	res = env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/1.0.0", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusConflict, "unsafe_path")
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != "outside-file" {
		t.Errorf("outside file modified by rejected delete: %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(filesRoot, "1.0.0", "MyToken-1.0.0.dmg")); err != nil {
		t.Errorf("rejected delete removed real installer (partial delete): %v", err)
	}
	if _, err := os.Stat(filepath.Join(manifestsRoot, "1.0.0.json")); err != nil {
		t.Errorf("rejected delete removed version manifest (partial delete): %v", err)
	}

	// C: the version manifest is a symlink pointing outside.
	v09 := filepath.Join(manifestsRoot, "0.9.0.json")
	if err := os.Remove(v09); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, v09); err != nil {
		t.Fatal(err)
	}
	res = env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/0.9.0", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusConflict, "unsafe_path")
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != "outside-file" {
		t.Errorf("manifest symlink target modified: %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(filesRoot, "0.9.0", "MyToken-0.9.0.dmg")); err != nil {
		t.Errorf("rejected delete removed installer directory: %v", err)
	}

	// D: path traversal / invalid segments are rejected by validation.
	_, err := env.svc.DeleteRelease("mytoken", "mac", "../evil", testBaseURL)
	var apiErrVal *APIError
	if !errors.As(err, &apiErrVal) || apiErrVal.Code != "invalid_version" {
		t.Errorf("DeleteRelease traversal version err = %v", err)
	}
	_, err = env.svc.DeleteRelease("mytoken", "windows", "1.0.2", testBaseURL)
	if !errors.As(err, &apiErrVal) || apiErrVal.Code != "invalid_platform" {
		t.Errorf("DeleteRelease bad platform err = %v", err)
	}
	_, err = env.svc.DeleteRelease("../mytoken", "mac", "1.0.2", testBaseURL)
	if !errors.As(err, &apiErrVal) || apiErrVal.Code != "invalid_product" {
		t.Errorf("DeleteRelease bad product err = %v", err)
	}

	// E: retention cleanup uses the same safety checks. Set keepVersions=1 so
	// 1.0.1 (symlinked dir) and 1.0.0 (symlink inside) are candidates; dryRun
	// works, execution aborts with unsafe_path without touching targets or
	// deleting anything.
	setRetention(t, env, 1, 0, false)
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/products/mytoken/cleanup", map[string]any{"dryRun": true}, []*http.Cookie{cookie})
	if res.status != 200 {
		t.Fatalf("cleanup dryRun with symlink status=%d body=%s", res.status, res.body)
	}
	res = env.apiJSON(t, http.MethodPost, "/api/v1/admin/products/mytoken/cleanup", map[string]any{"dryRun": false}, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusConflict, "unsafe_path")
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "outside-secret" {
		t.Errorf("cleanup modified symlink target: %q err=%v", got, err)
	}
	if got, err := os.ReadFile(outsideFile); err != nil || string(got) != "outside-file" {
		t.Errorf("cleanup modified outside file: %q err=%v", got, err)
	}
	for _, version := range []string{"1.0.1", "1.0.0", "1.0.2"} {
		if _, err := os.Stat(filepath.Join(manifestsRoot, version+".json")); err != nil {
			t.Errorf("cleanup partially deleted manifest %s on safety error: %v", version, err)
		}
	}
	if _, err := os.Stat(filepath.Join(filesRoot, "1.0.2", "MyToken-1.0.2.dmg")); err != nil {
		t.Errorf("cleanup partially deleted latest files: %v", err)
	}
	if data, err := os.ReadFile(legacySentinel); err != nil || string(data) != "legacy-shared" {
		t.Errorf("legacy shared directory was touched by delete/cleanup: %q err=%v", data, err)
	}
}

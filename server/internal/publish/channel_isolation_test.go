package publish

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dick86114/applish/server/internal/manifest"
)

func legacyAssetManifest(channel, version, filename, url string, data []byte) manifest.Manifest {
	return manifest.Manifest{
		SchemaVersion: manifest.SchemaVersion,
		Product:       "mytoken",
		Platform:      "mac",
		Channel:       channel,
		Version:       version,
		PublishedAt:   "2026-01-01T00:00:00Z",
		Notes:         "legacy release " + version,
		Assets: []manifest.Asset{{
			Arch:     "arm64",
			Filename: filename,
			URL:      url,
			SHA256:   sha256Hex(data),
			Size:     int64(len(data)),
		}},
	}
}

// seedLegacyRelease writes a legacy-layout shared file and manifest:
// files/<product>/<platform>/<version>/<filename> and asset URL
// manifest.FilePath (no channel segment).
func seedLegacyRelease(t *testing.T, env *testEnv, channel, version, filename string, data []byte, latest bool) manifest.Manifest {
	t.Helper()
	legacyPath := filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", version, filename)
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	m := legacyAssetManifest(channel, version, filename,
		testBaseURL+manifest.FilePath("mytoken", "mac", version, filename), data)
	raw := writeSeedManifest(t, env.cfg.DataDir, "mytoken", "mac", channel, version, m)
	if latest {
		seedLatest(t, env.cfg.DataDir, "mytoken", "mac", channel, raw)
	}
	return m
}

func TestChannelIsolatedSameVersionCoexist(t *testing.T) {
	env := newTestEnv(t, nil)
	setRetention(t, env, 5, 30, false)

	filename := "MyToken-6.7.1-arm64.dmg"
	dataStable := []byte("stable 6.7.1 payload")
	dataPreview := []byte("preview 6.7.1 payload")
	dataPreview2 := []byte("preview 6.7.1 replaced payload")
	dataPreview3 := []byte("preview 6.7.1 historical payload")

	// Publish stable 6.7.1 then preview 6.7.1 with the same filename and
	// different content; both must succeed and land in channel directories.
	mStable := macManifest("6.7.1", assetFor("arm64", filename, dataStable))
	status, _, body := publishFiles(t, env, testTokenMyToken, mStable, dataStable)
	if status != http.StatusCreated {
		t.Fatalf("publish stable 6.7.1 status=%d body=%s", status, body)
	}
	wantStableURL := testBaseURL + "/files/mytoken/mac/stable/6.7.1/" + filename
	if got := decodePublishResponse(t, body).Assets[0].URL; got != wantStableURL {
		t.Fatalf("stable publish URL = %q, want %q", got, wantStableURL)
	}

	mPreview := macManifest("6.7.1", assetFor("arm64", filename, dataPreview))
	mPreview.Channel = "preview"
	status, _, body = publishFiles(t, env, testTokenMyToken, mPreview, dataPreview)
	if status != http.StatusCreated {
		t.Fatalf("publish preview 6.7.1 status=%d body=%s", status, body)
	}
	wantPreviewURL := testBaseURL + "/files/mytoken/mac/preview/6.7.1/" + filename
	if got := decodePublishResponse(t, body).Assets[0].URL; got != wantPreviewURL {
		t.Fatalf("preview publish URL = %q, want %q", got, wantPreviewURL)
	}

	// Each channel manifest points at its own channel URL; latest matches.
	if vm := env.versionManifest("mytoken", "mac", "stable", "6.7.1"); vm.Assets[0].URL != wantStableURL {
		t.Errorf("stable version manifest URL = %q", vm.Assets[0].URL)
	}
	if lm := env.latest("mytoken", "mac", "stable"); lm.Version != "6.7.1" || lm.Assets[0].URL != wantStableURL {
		t.Errorf("stable latest = %+v", lm)
	}
	if vm := env.versionManifest("mytoken", "mac", "preview", "6.7.1"); vm.Assets[0].URL != wantPreviewURL {
		t.Errorf("preview version manifest URL = %q", vm.Assets[0].URL)
	}
	if lm := env.latest("mytoken", "mac", "preview"); lm.Version != "6.7.1" || lm.Assets[0].URL != wantPreviewURL {
		t.Errorf("preview latest = %+v", lm)
	}

	// Files are isolated on disk under their channel directories.
	if got := env.readFile("files", "mytoken", "mac", "stable", "6.7.1", filename); !bytes.Equal(got, dataStable) {
		t.Errorf("stable disk file = %q", got)
	}
	if got := env.readFile("files", "mytoken", "mac", "preview", "6.7.1", filename); !bytes.Equal(got, dataPreview) {
		t.Errorf("preview disk file = %q", got)
	}

	// Both URLs serve their own bytes; the legacy shared URL was not written.
	for _, tc := range []struct {
		path string
		data []byte
	}{
		{"/files/mytoken/mac/stable/6.7.1/" + filename, dataStable},
		{"/files/mytoken/mac/preview/6.7.1/" + filename, dataPreview},
	} {
		if status, _, got := env.get(tc.path); status != http.StatusOK || !bytes.Equal(got, tc.data) {
			t.Errorf("GET %s status=%d body=%q", tc.path, status, got)
		}
	}
	if status, _, _ := env.get("/files/mytoken/mac/6.7.1/" + filename); status != http.StatusNotFound {
		t.Errorf("legacy URL after new publish status=%d, want 404", status)
	}

	// Landing page keeps only the stable channel.
	html := env.landingHTML("mytoken")
	if !strings.Contains(html, "/files/mytoken/mac/stable/6.7.1/") {
		t.Errorf("landing does not reference stable 6.7.1")
	}
	if strings.Contains(html, "/files/mytoken/mac/preview/") {
		t.Errorf("landing leaked preview channel URL")
	}

	// Same-channel same-content republish is idempotent (200).
	if status, _, body := publishFiles(t, env, testTokenMyToken, mStable, dataStable); status != http.StatusOK {
		t.Errorf("idempotent stable republish status=%d body=%s", status, body)
	}
	if status, _, body := publishFiles(t, env, testTokenMyToken, mPreview, dataPreview); status != http.StatusOK {
		t.Errorf("idempotent preview republish status=%d body=%s", status, body)
	}

	// Same channel, same version, different content without allowReplace is
	// still a 409 version_conflict.
	mPreview2 := macManifest("6.7.1", assetFor("arm64", filename, dataPreview2))
	mPreview2.Channel = "preview"
	stableManifestBefore := env.readFile("manifests", "mytoken", "mac", "stable", "versions", "6.7.1.json")
	status, _, body = publishFiles(t, env, testTokenMyToken, mPreview2, dataPreview2)
	expectError(t, status, body, http.StatusConflict, "version_conflict")
	if got := env.readFile("files", "mytoken", "mac", "preview", "6.7.1", filename); !bytes.Equal(got, dataPreview) {
		t.Errorf("rejected conflict changed preview file: %q", got)
	}
	if got := env.readFile("files", "mytoken", "mac", "stable", "6.7.1", filename); !bytes.Equal(got, dataStable) {
		t.Errorf("preview conflict changed stable file: %q", got)
	}
	if !bytes.Equal(stableManifestBefore, env.readFile("manifests", "mytoken", "mac", "stable", "versions", "6.7.1.json")) {
		t.Error("preview conflict changed stable manifest")
	}

	// allowReplace replaces only the preview channel copy and manifest.
	status, _, body = sendPublish(t, env, multipartOpts{
		token: testTokenMyToken, manifest: mPreview2,
		files:  []testFilePart{{field: "asset-0", filename: filename, data: dataPreview2}},
		fields: map[string]string{"allowReplace": "true"},
	})
	if status != http.StatusCreated {
		t.Fatalf("preview allowReplace status=%d body=%s", status, body)
	}
	if got := env.readFile("files", "mytoken", "mac", "preview", "6.7.1", filename); !bytes.Equal(got, dataPreview2) {
		t.Errorf("allowReplace preview file = %q", got)
	}
	if got := env.readFile("files", "mytoken", "mac", "stable", "6.7.1", filename); !bytes.Equal(got, dataStable) {
		t.Errorf("preview allowReplace changed stable file: %q", got)
	}
	if !bytes.Equal(stableManifestBefore, env.readFile("manifests", "mytoken", "mac", "stable", "versions", "6.7.1.json")) {
		t.Error("preview allowReplace changed stable manifest")
	}
	if vm := env.versionManifest("mytoken", "mac", "preview", "6.7.1"); vm.Assets[0].SHA256 != sha256Hex(dataPreview2) || vm.Assets[0].URL != wantPreviewURL {
		t.Errorf("preview manifest after replace = %+v", vm.Assets[0])
	}
	if status, _, got := env.get("/files/mytoken/mac/stable/6.7.1/" + filename); status != http.StatusOK || !bytes.Equal(got, dataStable) {
		t.Errorf("stable URL after preview replace status=%d", status)
	}

	// Same-channel historical allowReplace protection is preserved: preview
	// 6.7.1 is its channel's latest, so a historical overwrite is rejected.
	mPreview3 := macManifest("6.7.1", assetFor("arm64", filename, dataPreview3))
	mPreview3.Channel = "preview"
	mPreview3.AllowReplace = true
	mPreview3.Historical = true
	status, _, body = publishFiles(t, env, testTokenMyToken, mPreview3, dataPreview3)
	expectError(t, status, body, http.StatusConflict, "latest_version_conflict")
	if got := env.readFile("files", "mytoken", "mac", "preview", "6.7.1", filename); !bytes.Equal(got, dataPreview2) {
		t.Errorf("rejected historical replace changed preview file: %q", got)
	}
	if status, _, body := publishFiles(t, env, testTokenMyToken, mStable, dataStable); status != http.StatusOK {
		t.Errorf("stable after rejected preview historical status=%d body=%s", status, body)
	}
	env.assertTmpEmpty()
}

func TestLegacyFixtureCompatibility(t *testing.T) {
	env := newTestEnv(t, nil)
	setRetention(t, env, 5, 30, false)

	filename := "MyToken-1.0.0-arm64.dmg"
	dataLegacy := []byte("legacy shared stable 1.0.0")
	seedLegacyRelease(t, env, "stable", "1.0.0", filename, dataLegacy, true)

	legacyPath := "/files/mytoken/mac/1.0.0/" + filename
	legacyManifestBefore := append([]byte(nil), env.readFile("manifests", "mytoken", "mac", "stable", "versions", "1.0.0.json")...)
	legacyLatestBefore := append([]byte(nil), env.readFile("manifests", "mytoken", "mac", "stable", "latest.json")...)
	if status, _, body := env.get(legacyPath); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Fatalf("legacy URL status=%d body=%q", status, body)
	}

	// A new publish on another channel with the same version and filename but
	// different content coexists and leaves the legacy file and manifests
	// untouched.
	dataPreview := []byte("preview 1.0.0 payload")
	mPreview := macManifest("1.0.0", assetFor("arm64", filename, dataPreview))
	mPreview.Channel = "preview"
	if status, _, body := publishFiles(t, env, testTokenMyToken, mPreview, dataPreview); status != http.StatusCreated {
		t.Fatalf("publish preview 1.0.0 status=%d body=%s", status, body)
	}
	if got := env.readFile("files", "mytoken", "mac", "1.0.0", filename); !bytes.Equal(got, dataLegacy) {
		t.Errorf("legacy file changed after preview publish: %q", got)
	}
	if !bytes.Equal(legacyManifestBefore, env.readFile("manifests", "mytoken", "mac", "stable", "versions", "1.0.0.json")) {
		t.Error("legacy version manifest changed after preview publish")
	}
	if !bytes.Equal(legacyLatestBefore, env.readFile("manifests", "mytoken", "mac", "stable", "latest.json")) {
		t.Error("legacy latest.json changed after preview publish")
	}
	if status, _, body := env.get(legacyPath); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Errorf("legacy URL after preview publish status=%d", status)
	}
	if status, _, body := env.get("/files/mytoken/mac/preview/1.0.0/" + filename); status != http.StatusOK || !bytes.Equal(body, dataPreview) {
		t.Errorf("preview URL status=%d", status)
	}
	if got := env.versionManifest("mytoken", "mac", "preview", "1.0.0"); got.Assets[0].URL != testBaseURL+"/files/mytoken/mac/preview/1.0.0/"+filename {
		t.Errorf("preview manifest URL = %q", got.Assets[0].URL)
	}
	if _, err := os.Stat(filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", "stable")); !os.IsNotExist(err) {
		t.Errorf("preview publish created stable channel dir: err=%v", err)
	}

	// Same-channel idempotent republish of a legacy release migrates the
	// manifest to the channel-isolated URL, writes the channel file and keeps
	// the legacy file intact as a read-only old URL.
	mStable := macManifest("1.0.0", assetFor("arm64", filename, dataLegacy))
	mStable.Notes = "legacy release 1.0.0"
	status, _, body := publishFiles(t, env, testTokenMyToken, mStable, dataLegacy)
	if status != http.StatusOK {
		t.Fatalf("republish legacy same content status=%d body=%s", status, body)
	}
	stableChannelURL := "/files/mytoken/mac/stable/1.0.0/" + filename
	if got := env.versionManifest("mytoken", "mac", "stable", "1.0.0"); got.Assets[0].URL != testBaseURL+stableChannelURL {
		t.Errorf("republished legacy manifest URL = %q, want channel path", got.Assets[0].URL)
	}
	if got := env.readFile("files", "mytoken", "mac", "stable", "1.0.0", filename); !bytes.Equal(got, dataLegacy) {
		t.Errorf("channel file after legacy republish = %q", got)
	}
	if got := env.readFile("files", "mytoken", "mac", "1.0.0", filename); !bytes.Equal(got, dataLegacy) {
		t.Errorf("legacy file changed after republish: %q", got)
	}
	if status, _, body := env.get(legacyPath); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Errorf("legacy URL after republish status=%d", status)
	}
	if status, _, body := env.get(stableChannelURL); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Errorf("stable channel URL status=%d", status)
	}

	// Legacy same-channel different content still requires allowReplace; an
	// explicit replace writes only the channel path and leaves the legacy file.
	dataReplaced := []byte("stable 1.0.0 replaced")
	mReplaced := macManifest("1.0.0", assetFor("arm64", filename, dataReplaced))
	mReplaced.Notes = "legacy release 1.0.0"
	status, _, body = publishFiles(t, env, testTokenMyToken, mReplaced, dataReplaced)
	expectError(t, status, body, http.StatusConflict, "version_conflict")
	if got := env.readFile("files", "mytoken", "mac", "1.0.0", filename); !bytes.Equal(got, dataLegacy) {
		t.Errorf("rejected replace changed legacy file: %q", got)
	}
	status, _, body = sendPublish(t, env, multipartOpts{
		token: testTokenMyToken, manifest: mReplaced,
		files:  []testFilePart{{field: "asset-0", filename: filename, data: dataReplaced}},
		fields: map[string]string{"allowReplace": "true"},
	})
	if status != http.StatusCreated {
		t.Fatalf("replace republished legacy status=%d body=%s", status, body)
	}
	if got := env.readFile("files", "mytoken", "mac", "stable", "1.0.0", filename); !bytes.Equal(got, dataReplaced) {
		t.Errorf("channel file after replace = %q", got)
	}
	if got := env.readFile("files", "mytoken", "mac", "1.0.0", filename); !bytes.Equal(got, dataLegacy) {
		t.Errorf("legacy file changed after replace: %q", got)
	}
	if status, _, body := env.get(legacyPath); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Errorf("legacy URL after replace status=%d", status)
	}
	if vm := env.versionManifest("mytoken", "mac", "stable", "1.0.0"); vm.Assets[0].SHA256 != sha256Hex(dataReplaced) || vm.Assets[0].URL != testBaseURL+stableChannelURL {
		t.Errorf("stable manifest after replace = %+v", vm.Assets[0])
	}

	// Historical allowReplace on a non-latest legacy version is allowed and
	// leaves the latest manifest pointing at the current stable release.
	dataHistOld := []byte("legacy historical 1.1.0")
	dataHistNew := []byte("legacy historical 1.1.0 replaced")
	seedLegacyRelease(t, env, "stable", "1.1.0", filename, dataHistOld, false)
	latestBefore := append([]byte(nil), env.readFile("manifests", "mytoken", "mac", "stable", "latest.json")...)
	mHist := macManifest("1.1.0", assetFor("arm64", filename, dataHistNew))
	mHist.Notes = "legacy release 1.1.0"
	mHist.AllowReplace = true
	mHist.Historical = true
	status, _, body = publishFiles(t, env, testTokenMyToken, mHist, dataHistNew)
	if status != http.StatusCreated {
		t.Fatalf("historical allowReplace legacy non-latest status=%d body=%s", status, body)
	}
	if !bytes.Equal(latestBefore, env.readFile("manifests", "mytoken", "mac", "stable", "latest.json")) {
		t.Error("historical legacy replace changed stable latest.json")
	}
	if got := env.readFile("files", "mytoken", "mac", "1.1.0", filename); !bytes.Equal(got, dataHistOld) {
		t.Errorf("legacy historical shared file changed: %q", got)
	}
	if got := env.readFile("files", "mytoken", "mac", "stable", "1.1.0", filename); !bytes.Equal(got, dataHistNew) {
		t.Errorf("channel historical file = %q", got)
	}
	if vm := env.versionManifest("mytoken", "mac", "stable", "1.1.0"); vm.Assets[0].SHA256 != sha256Hex(dataHistNew) || vm.Assets[0].URL != testBaseURL+"/files/mytoken/mac/stable/1.1.0/"+filename {
		t.Errorf("historical manifest = %+v", vm.Assets[0])
	}
	env.assertTmpEmpty()
}

func TestLegacyRenameCompatibility(t *testing.T) {
	env := adminEnv(t, nil)
	cookie := env.mustLogin(t)
	setRetention(t, env, 5, 30, false)

	filename := "App-1.0.0.dmg"
	newName := "App-1.0.0-renamed.dmg"
	data := []byte("shared legacy 1.0.0")
	legacyOldURL := testBaseURL + manifest.FilePath("mytoken", "mac", "1.0.0", filename)
	legacyNewURL := testBaseURL + manifest.FilePath("mytoken", "mac", "1.0.0", newName)
	legacyFile := filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", "1.0.0", filename)
	if err := os.MkdirAll(filepath.Dir(legacyFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyFile, data, 0o644); err != nil {
		t.Fatal(err)
	}
	// stable and beta share the legacy layout and the same legacy URL; preview
	// is channel-isolated with its own copy and URL.
	for _, ch := range []string{"stable", "beta"} {
		raw := writeSeedManifest(t, env.cfg.DataDir, "mytoken", "mac", ch, "1.0.0",
			legacyAssetManifest(ch, "1.0.0", filename, legacyOldURL, data))
		seedLatest(t, env.cfg.DataDir, "mytoken", "mac", ch, raw)
	}
	mPreview := macManifest("1.0.0", assetFor("arm64", filename, data))
	mPreview.Channel = "preview"
	mustPublish(t, env, mPreview, data)
	previewManifestBefore := env.readFile("manifests", "mytoken", "mac", "preview", "versions", "1.0.0.json")
	previewLatestBefore := env.readFile("manifests", "mytoken", "mac", "preview", "latest.json")

	res := env.apiJSON(t, http.MethodPatch, "/api/v1/admin/products/mytoken/releases/mac/stable/1.0.0", map[string]any{
		"assets": []map[string]any{{"arch": "arm64", "filename": newName}},
	}, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("legacy rename status=%d body=%s", res.status, res.body)
	}

	// stable manifest and latest use the legacy URL with the new filename.
	stableVM := env.versionManifest("mytoken", "mac", "stable", "1.0.0")
	if stableVM.Assets[0].Filename != newName || stableVM.Assets[0].URL != legacyNewURL {
		t.Errorf("stable renamed asset = %+v", stableVM.Assets[0])
	}
	stableLatest := env.latest("mytoken", "mac", "stable")
	if stableLatest.Assets[0].Filename != newName || stableLatest.Assets[0].URL != legacyNewURL {
		t.Errorf("stable latest renamed asset = %+v", stableLatest.Assets[0])
	}
	// beta shares the legacy layout, so its legacy-path manifest is updated to
	// the new legacy URL.
	betaVM := env.versionManifest("mytoken", "mac", "beta", "1.0.0")
	if betaVM.Assets[0].Filename != newName || betaVM.Assets[0].URL != legacyNewURL {
		t.Errorf("beta legacy followup asset = %+v", betaVM.Assets[0])
	}
	if betaLatest := env.latest("mytoken", "mac", "beta"); betaLatest.Assets[0].URL != legacyNewURL {
		t.Errorf("beta latest legacy followup asset = %+v", betaLatest.Assets[0])
	}
	// preview is channel-isolated: manifests and files stay untouched.
	if !bytes.Equal(previewManifestBefore, env.readFile("manifests", "mytoken", "mac", "preview", "versions", "1.0.0.json")) {
		t.Error("legacy rename rewrote preview version manifest")
	}
	if !bytes.Equal(previewLatestBefore, env.readFile("manifests", "mytoken", "mac", "preview", "latest.json")) {
		t.Error("legacy rename rewrote preview latest.json")
	}
	if got := env.readFile("files", "mytoken", "mac", "preview", "1.0.0", filename); !bytes.Equal(got, data) {
		t.Errorf("legacy rename touched preview file: %q", got)
	}
	// Legacy old and new filenames are both reachable; old file stays intact.
	for _, path := range []string{
		"/files/mytoken/mac/1.0.0/" + filename,
		"/files/mytoken/mac/1.0.0/" + newName,
		"/files/mytoken/mac/preview/1.0.0/" + filename,
	} {
		if status, _, body := env.get(path); status != http.StatusOK || !bytes.Equal(body, data) {
			t.Errorf("GET %s status=%d body=%q", path, status, body)
		}
	}
	env.assertTmpEmpty()
}

func TestChannelDeleteIsolationAndLegacySafety(t *testing.T) {
	env := adminEnv(t, nil)
	cookie := env.mustLogin(t)
	setRetention(t, env, 5, 30, false)

	filename := "MyToken-6.7.1-arm64.dmg"
	dataStable := []byte("stable delete isolation 6.7.1")
	dataPreview := []byte("preview delete isolation 6.7.1")
	dataPreviewNext := []byte("preview delete isolation 6.7.2")
	mStable := macManifest("6.7.1", assetFor("arm64", filename, dataStable))
	mustPublish(t, env, mStable, dataStable)
	mPreview := macManifest("6.7.1", assetFor("arm64", filename, dataPreview))
	mPreview.Channel = "preview"
	mustPublish(t, env, mPreview, dataPreview)
	mPreviewNext := macManifest("6.7.2", assetFor("arm64", filename, dataPreviewNext))
	mPreviewNext.Channel = "preview"
	mustPublish(t, env, mPreviewNext, dataPreviewNext)

	stableManifestBefore := append([]byte(nil), env.readFile("manifests", "mytoken", "mac", "stable", "versions", "6.7.1.json")...)
	stableLatestBefore := append([]byte(nil), env.readFile("manifests", "mytoken", "mac", "stable", "latest.json")...)

	// DELETE 5-segment (per-channel) removes only preview 6.7.1.
	res := env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/preview/6.7.1", nil, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("DELETE preview 6.7.1 status=%d body=%s", res.status, res.body)
	}
	var del DeleteReleaseResult
	if err := json.Unmarshal(res.body, &del); err != nil {
		t.Fatalf("decode delete result: %v", err)
	}
	if !del.Deleted || del.Platform != "mac" || del.Channel != "preview" || del.Version != "6.7.1" || del.FreedBytes == 0 {
		t.Errorf("delete result = %+v", del)
	}
	if _, err := os.Stat(filepath.Join(env.cfg.DataDir, "manifests", "mytoken", "mac", "preview", "versions", "6.7.1.json")); !os.IsNotExist(err) {
		t.Errorf("preview version manifest still exists: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(env.cfg.DataDir, "files", "mytoken", "mac", "preview", "6.7.1")); !os.IsNotExist(err) {
		t.Errorf("preview version dir still exists: err=%v", err)
	}
	if status, _, _ := env.get("/files/mytoken/mac/preview/6.7.1/" + filename); status != http.StatusNotFound {
		t.Errorf("deleted preview URL status=%d, want 404", status)
	}
	// Stable 6.7.1 manifest, latest and file are untouched.
	if !bytes.Equal(stableManifestBefore, env.readFile("manifests", "mytoken", "mac", "stable", "versions", "6.7.1.json")) {
		t.Error("preview delete changed stable version manifest")
	}
	if !bytes.Equal(stableLatestBefore, env.readFile("manifests", "mytoken", "mac", "stable", "latest.json")) {
		t.Error("preview delete changed stable latest.json")
	}
	if status, _, body := env.get("/files/mytoken/mac/stable/6.7.1/" + filename); status != http.StatusOK || !bytes.Equal(body, dataStable) {
		t.Errorf("stable URL after preview delete status=%d body=%q", status, body)
	}
	// Preview latest 6.7.2 and its file stay.
	if lm := env.latest("mytoken", "mac", "preview"); lm.Version != "6.7.2" {
		t.Errorf("preview latest after delete = %+v", lm)
	}
	if status, _, body := env.get("/files/mytoken/mac/preview/6.7.2/" + filename); status != http.StatusOK || !bytes.Equal(body, dataPreviewNext) {
		t.Errorf("preview latest URL after delete status=%d body=%q", status, body)
	}

	// Missing version on per-channel delete is 404; channel latest and stable
	// latest are protected with 409 version_is_latest naming the channel.
	res = env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/preview/6.7.1", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusNotFound, "version_not_found")
	res = env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/preview/6.7.2", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusConflict, "version_is_latest")
	if e := decodeError(t, res.body); !strings.Contains(e.Message, "preview") {
		t.Errorf("latest error message = %q, want preview mention", e.Message)
	}
	res = env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/stable/6.7.1", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusConflict, "version_is_latest")
	if e := decodeError(t, res.body); !strings.Contains(e.Message, "stable") || strings.Contains(e.Message, "preview") {
		t.Errorf("stable latest error message = %q", e.Message)
	}
	// Invalid channel is rejected before lookup.
	res = env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/Bad/6.7.1", nil, []*http.Cookie{cookie})
	expectError(t, res.status, res.body, http.StatusBadRequest, "invalid_channel")

	// A non-latest channel version can be removed with the 4-segment
	// all-channel delete, which frees each channel's copy for that version.
	dataPreviewAfter := []byte("preview delete isolation 6.7.3")
	mPreviewAfter := macManifest("6.7.3", assetFor("arm64", filename, dataPreviewAfter))
	mPreviewAfter.Channel = "preview"
	mustPublish(t, env, mPreviewAfter, dataPreviewAfter)
	res = env.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/6.7.2", nil, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("4-seg DELETE 6.7.2 status=%d body=%s", res.status, res.body)
	}
	if err := json.Unmarshal(res.body, &del); err != nil {
		t.Fatalf("decode all-channel delete: %v", err)
	}
	if !del.Deleted || del.Version != "6.7.2" || del.FreedBytes != int64(len(dataPreviewNext)) {
		t.Errorf("all-channel delete 6.7.2 result = %+v, want freed=%d", del, len(dataPreviewNext))
	}
	if status, _, _ := env.get("/files/mytoken/mac/preview/6.7.2/" + filename); status != http.StatusNotFound {
		t.Errorf("deleted preview 6.7.2 URL status=%d, want 404", status)
	}
	if lm := env.latest("mytoken", "mac", "preview"); lm.Version != "6.7.3" {
		t.Errorf("preview latest after all-channel delete = %+v", lm)
	}
	if status, _, body := env.get("/files/mytoken/mac/preview/6.7.3/" + filename); status != http.StatusOK || !bytes.Equal(body, dataPreviewAfter) {
		t.Errorf("preview 6.7.3 URL status=%d", status)
	}

	// Legacy shared directory is never deleted: seed a legacy non-latest
	// release, delete it by manifest (4-seg and per-channel), and confirm only
	// manifests are removed while the shared file stays 200 with freedBytes 0.
	env2 := adminEnv(t, nil)
	cookie2 := env2.mustLogin(t)
	setRetention(t, env2, 5, 30, false)
	legacyFilename := "MyToken-1.0.0-arm64.dmg"
	dataLegacy := []byte("legacy shared delete safety")
	seedLegacyRelease(t, env2, "stable", "1.0.0", legacyFilename, dataLegacy, false)
	seedLegacyRelease(t, env2, "stable", "2.0.0", legacyFilename, dataLegacy, true)
	seedLegacyRelease(t, env2, "stable", "1.1.0", legacyFilename, dataLegacy, false)
	legacyShared := filepath.Join(env2.cfg.DataDir, "files", "mytoken", "mac", "1.0.0", legacyFilename)
	res = env2.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/1.0.0", nil, []*http.Cookie{cookie2})
	if res.status != http.StatusOK {
		t.Fatalf("4-seg delete legacy status=%d body=%s", res.status, res.body)
	}
	del = DeleteReleaseResult{}
	if err := json.Unmarshal(res.body, &del); err != nil {
		t.Fatalf("decode legacy delete: %v", err)
	}
	if !del.Deleted || del.FreedBytes != 0 || del.Channel != "" {
		t.Errorf("legacy all-channel delete result = %+v", del)
	}
	if data, err := os.ReadFile(legacyShared); err != nil || !bytes.Equal(data, dataLegacy) {
		t.Errorf("legacy shared file after 4-seg delete: %q err=%v", data, err)
	}
	if status, _, body := env2.get("/files/mytoken/mac/1.0.0/" + legacyFilename); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Errorf("legacy URL after 4-seg delete status=%d", status)
	}
	res = env2.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/stable/1.1.0", nil, []*http.Cookie{cookie2})
	if res.status != http.StatusOK {
		t.Fatalf("5-seg delete legacy status=%d body=%s", res.status, res.body)
	}
	del = DeleteReleaseResult{}
	if err := json.Unmarshal(res.body, &del); err != nil {
		t.Fatalf("decode legacy channel delete: %v", err)
	}
	if !del.Deleted || del.FreedBytes != 0 || del.Channel != "stable" {
		t.Errorf("legacy channel delete result = %+v", del)
	}
	if status, _, body := env2.get("/files/mytoken/mac/1.1.0/" + legacyFilename); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Errorf("legacy URL after 5-seg delete status=%d", status)
	}
	if status, _, _ := env2.get("/files/mytoken/mac/stable/1.1.0/" + legacyFilename); status != http.StatusNotFound {
		t.Errorf("channel URL for legacy version status=%d, want 404", status)
	}
	// The legacy latest release remains protected and intact.
	res = env2.apiJSON(t, http.MethodDelete, "/api/v1/admin/products/mytoken/releases/mac/2.0.0", nil, []*http.Cookie{cookie2})
	expectError(t, res.status, res.body, http.StatusConflict, "version_is_latest")
	if status, _, body := env2.get("/files/mytoken/mac/2.0.0/" + legacyFilename); status != http.StatusOK || !bytes.Equal(body, dataLegacy) {
		t.Errorf("legacy latest URL status=%d", status)
	}
	env.assertTmpEmpty()
}

func TestStorageUsageLegacyAndChannelLayouts(t *testing.T) {
	env := adminEnv(t, nil)
	cookie := env.mustLogin(t)
	setRetention(t, env, 5, 30, false)

	dataLegacy := []byte("legacy storage fixture")
	filename := "MyToken-1.0.0-arm64.dmg"
	seedLegacyRelease(t, env, "stable", "1.0.0", filename, dataLegacy, true)
	dataPreview := []byte("preview storage payload")
	mPreview := macManifest("1.1.0", assetFor("arm64", filename, dataPreview))
	mPreview.Channel = "preview"
	mustPublish(t, env, mPreview, dataPreview)

	res := env.apiJSON(t, http.MethodGet, "/api/v1/admin/products/mytoken/storage", nil, []*http.Cookie{cookie})
	if res.status != http.StatusOK {
		t.Fatalf("GET storage status=%d body=%s", res.status, res.body)
	}
	var usage StorageUsage
	if err := json.Unmarshal(res.body, &usage); err != nil {
		t.Fatalf("decode storage: %v", err)
	}
	wantTotal := int64(len(dataLegacy) + len(dataPreview))
	if usage.TotalBytes != wantTotal || usage.FilesBytes != wantTotal {
		t.Errorf("storage totals = %+v, want %d", usage, wantTotal)
	}
	if len(usage.Platforms) != 1 || usage.Platforms[0].Platform != "mac" {
		t.Fatalf("platforms = %+v", usage.Platforms)
	}
	mac := usage.Platforms[0]
	if mac.TotalBytes != wantTotal || len(mac.Versions) != 2 {
		t.Fatalf("mac storage = %+v", mac)
	}
	var vLegacy, vPreview *VersionStorage
	for i := range mac.Versions {
		switch mac.Versions[i].Version {
		case "1.0.0":
			vLegacy = &mac.Versions[i]
		case "1.1.0":
			vPreview = &mac.Versions[i]
		}
	}
	if vLegacy == nil || vPreview == nil {
		t.Fatalf("versions = %+v", mac.Versions)
	}
	if vLegacy.Bytes != int64(len(dataLegacy)) || len(vLegacy.Files) != 1 ||
		vLegacy.Files[0].Filename != filename || vLegacy.Files[0].Size != int64(len(dataLegacy)) ||
		vLegacy.Files[0].Channel != "" {
		t.Errorf("legacy version storage = %+v", *vLegacy)
	}
	if vPreview.Bytes != int64(len(dataPreview)) || len(vPreview.Files) != 1 ||
		vPreview.Files[0].Channel != "preview" || vPreview.Files[0].Size != int64(len(dataPreview)) {
		t.Errorf("preview version storage = %+v", *vPreview)
	}
	if len(vLegacy.Channels) != 1 || vLegacy.Channels[0].Channel != "stable" ||
		len(vPreview.Channels) != 1 || vPreview.Channels[0].Channel != "preview" {
		t.Errorf("channels legacy=%+v preview=%+v", vLegacy.Channels, vPreview.Channels)
	}
}

func TestDownloadCountingLegacyAndChannelPaths(t *testing.T) {
	env := adminEnv(t, nil)
	now := time.Date(2026, 6, 10, 4, 0, 0, 0, time.UTC)
	env.svc.setNow(func() time.Time { return now })
	setRetention(t, env, 5, 30, false)

	filename := "MyToken-1.0.0.dmg"
	data := []byte("download counting legacy payload")
	seedLegacyRelease(t, env, "stable", "1.0.0", filename, data, true)

	dailyDownloads := func() map[string]int64 {
		t.Helper()
		docs := env.svc.loadAnalyticsDailyFiles("mytoken")
		doc := docs["2026-06-10"]
		if doc == nil {
			return map[string]int64{}
		}
		out := map[string]int64{}
		for k, v := range doc.Downloads {
			out[k] = v
		}
		return out
	}
	key := "mac/1.0.0/" + filename + "/app"

	// Legacy 4-segment URL (/files/<product>/<platform>/<version>/<file>) is
	// still counted.
	legacyPath := "/files/mytoken/mac/1.0.0/" + filename
	res := doReq(t, http.MethodGet, env.server.URL+legacyPath, nil, map[string]string{
		"X-Real-IP": "203.0.113.10", "User-Agent": "App/1.0",
	}, nil, true)
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("legacy GET status=%d body=%q", res.status, res.body)
	}
	if got := dailyDownloads(); got[key] != 1 || len(got) != 1 {
		t.Fatalf("downloads after legacy GET = %+v", got)
	}

	// Publish preview 1.0.0 with the same filename/content in its own channel
	// directory; the new 5-segment URL counts under the same key.
	mPreview := macManifest("1.0.0", assetFor("arm64", filename, data))
	mPreview.Channel = "preview"
	mustPublish(t, env, mPreview, data)
	channelPath := "/files/mytoken/mac/preview/1.0.0/" + filename
	res = doReq(t, http.MethodGet, env.server.URL+channelPath, nil, map[string]string{
		"X-Real-IP": "203.0.113.11", "User-Agent": "App/1.0",
	}, nil, true)
	if res.status != http.StatusOK || !bytes.Equal(res.body, data) {
		t.Fatalf("channel GET status=%d body=%q", res.status, res.body)
	}
	if got := dailyDownloads(); got[key] != 2 || len(got) != 1 {
		t.Fatalf("downloads after channel GET = %+v", got)
	}

	// Same fingerprint dedupes across legacy and channel URLs.
	res = doReq(t, http.MethodGet, env.server.URL+legacyPath, nil, map[string]string{
		"X-Real-IP": "203.0.113.10", "User-Agent": "App/1.0",
	}, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("repeat legacy GET status=%d", res.status)
	}
	if got := dailyDownloads(); got[key] != 2 || len(got) != 1 {
		t.Fatalf("downloads after dedupe repeat = %+v", got)
	}

	// A fresh channel-isolated publish with a distinct version is counted.
	dataNew := []byte("stable 6.7.1 download payload")
	newFilename := "MyToken-6.7.1-arm64.dmg"
	mNew := macManifest("6.7.1", assetFor("arm64", newFilename, dataNew))
	mustPublish(t, env, mNew, dataNew)
	res = doReq(t, http.MethodGet, env.server.URL+"/files/mytoken/mac/stable/6.7.1/"+newFilename, nil, map[string]string{
		"X-Real-IP": "203.0.113.12", "User-Agent": "App/1.0",
	}, nil, true)
	if res.status != http.StatusOK {
		t.Fatalf("new publish GET status=%d", res.status)
	}
	if got := dailyDownloads(); got["mac/6.7.1/"+newFilename+"/app"] != 1 || got[key] != 2 {
		t.Fatalf("downloads after new publish GET = %+v", got)
	}
}

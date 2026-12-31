package publish

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"github.com/dick86114/applish/server/internal/atomicfile"
	"github.com/dick86114/applish/server/internal/manifest"
)

// DiskUsage describes the filesystem hosting the data directory.
type DiskUsage struct {
	TotalBytes int64 `json:"totalBytes"`
	FreeBytes  int64 `json:"freeBytes"`
}

// StorageFile is one installer file of a version. Channel is empty for files
// stored in the legacy shared directory files/<product>/<platform>/<version>/
// and holds the channel name for the channel-isolated directory
// files/<product>/<platform>/<channel>/<version>/.
type StorageFile struct {
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	Channel  string `json:"channel,omitempty"`
}

// ChannelStorage describes how one channel references a version.
type ChannelStorage struct {
	Channel   string `json:"channel"`
	IsLatest  bool   `json:"isLatest"`
	InHistory bool   `json:"inHistory"`
}

// VersionStorage is the storage summary of one platform version.
type VersionStorage struct {
	Version            string           `json:"version"`
	VersionCode        int64            `json:"versionCode"`
	Bytes              int64            `json:"bytes"`
	Files              []StorageFile    `json:"files"`
	Channels           []ChannelStorage `json:"channels"`
	IsLatestAnyChannel bool             `json:"isLatestAnyChannel"`
	Deletable          bool             `json:"deletable"`
}

// PlatformStorage is the storage summary of one platform.
type PlatformStorage struct {
	Platform   string           `json:"platform"`
	TotalBytes int64            `json:"totalBytes"`
	Versions   []VersionStorage `json:"versions"`
}

// StorageUsage is the response of GET /api/v1/admin/products/{product}/storage.
type StorageUsage struct {
	Product    string            `json:"product"`
	TotalBytes int64             `json:"totalBytes"`
	FilesBytes int64             `json:"filesBytes"`
	Disk       *DiskUsage        `json:"disk"`
	Platforms  []PlatformStorage `json:"platforms"`
}

// SweepCandidate is an unreferenced installer directory found by sweep.
// Channel is set for channel-isolated directories; legacy shared directories
// are never swept.
type SweepCandidate struct {
	Platform string `json:"platform"`
	Channel  string `json:"channel,omitempty"`
	Version  string `json:"version"`
	Bytes    int64  `json:"bytes"`
}

// SweepResult is the response of POST /api/v1/admin/products/{product}/sweep.
type SweepResult struct {
	DryRun     bool             `json:"dryRun"`
	Candidates []SweepCandidate `json:"candidates"`
	Deleted    []SweepCandidate `json:"deleted"`
	FreedBytes int64            `json:"freedBytes"`
}

// walkRegularFilesTolerant sums the sizes of regular files under root without
// following symbolic links. Missing files/directories and unreadable entries
// are tolerated (skipped), matching "文件缺失容错".
func walkRegularFilesTolerant(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if p == root {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total
}

// versionChannelDirs returns valid channel directory names under
// files/<product>/<platform>/ that contain a <version> subdirectory, sorted
// stable, beta, preview, then others.
func (s *Service) versionChannelDirs(product, platform, version string) []string {
	platformDir, err := safeJoin(s.cfg.DataDir, "files", product, platform)
	if err != nil {
		return nil
	}
	entries, rerr := os.ReadDir(platformDir)
	if rerr != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || !manifest.ValidChannel(e.Name()) {
			continue
		}
		dir, derr := safeJoin(platformDir, e.Name(), version)
		if derr != nil {
			continue
		}
		if info, lerr := os.Lstat(dir); lerr == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			out = append(out, e.Name())
		}
	}
	sortChannelNames(out)
	return out
}

// channelVersionDirBytesTolerant returns the total size of regular files in
// files/<product>/<platform>/<channel>/<version>/, tolerating missing paths
// and skipping symbolic links and non-regular files.
func (s *Service) channelVersionDirBytesTolerant(product, platform, channel, version string) int64 {
	dir, err := safeJoin(s.cfg.DataDir, "files", product, platform, channel, version)
	if err != nil {
		return 0
	}
	return walkRegularFilesTolerant(dir)
}

// versionChannelFiles lists the regular files in one directory with an
// optional channel label and returns their total size.
func (s *Service) versionChannelFiles(dir, channel string, out *[]StorageFile) int64 {
	entries, rerr := os.ReadDir(dir)
	if rerr != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			continue
		}
		*out = append(*out, StorageFile{Filename: e.Name(), Size: info.Size(), Channel: channel})
		total += info.Size()
	}
	return total
}

// versionFiles returns every installer file stored for product/platform/version
// across the legacy shared directory and every channel-isolated directory,
// along with their total byte size. Missing directories are tolerated.
func (s *Service) versionFiles(product, platform, version string) ([]StorageFile, int64) {
	files := make([]StorageFile, 0)
	var total int64
	if legacyDir, err := safeJoin(s.cfg.DataDir, "files", product, platform, version); err == nil {
		total += s.versionChannelFiles(legacyDir, "", &files)
	}
	for _, ch := range s.versionChannelDirs(product, platform, version) {
		dir, err := safeJoin(s.cfg.DataDir, "files", product, platform, ch, version)
		if err != nil {
			continue
		}
		total += s.versionChannelFiles(dir, ch, &files)
	}
	sort.SliceStable(files, func(i, j int) bool {
		ci, cj := channelOrder(files[i].Channel), channelOrder(files[j].Channel)
		if files[i].Channel == "" {
			ci = -1
		}
		if files[j].Channel == "" {
			cj = -1
		}
		if ci != cj {
			return ci < cj
		}
		if files[i].Channel != files[j].Channel {
			return files[i].Channel < files[j].Channel
		}
		return files[i].Filename < files[j].Filename
	})
	return files, total
}

func (s *Service) historyVersions(product, platform, channel string) map[string]bool {
	out := make(map[string]bool)
	path, err := s.historyPath(product, platform, channel)
	if err != nil {
		return out
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	var doc struct {
		Releases []struct {
			Version string `json:"version"`
		} `json:"releases"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return out
	}
	for _, rel := range doc.Releases {
		out[rel.Version] = true
	}
	return out
}

func (s *Service) filesystemUsage() *DiskUsage {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.cfg.DataDir, &st); err != nil {
		return nil
	}
	bsize := uint64(st.Bsize)
	return &DiskUsage{
		TotalBytes: int64(uint64(st.Blocks) * bsize),
		FreeBytes:  int64(uint64(st.Bavail) * bsize),
	}
}

// StorageUsage reports the installer storage used by product. Only regular
// files under <DataDir>/files/<product>/ are counted; channel-isolated copies
// of the same version are physically separate files and each is counted.
// Missing files never fail the request.
func (s *Service) StorageUsage(product string) (StorageUsage, error) {
	if err := manifest.ValidateProductField(product); err != nil {
		return StorageUsage{}, mapValidationError(err)
	}
	unlock := s.locks.Lock(product)
	defer unlock()

	usage := StorageUsage{
		Product:   product,
		Disk:      s.filesystemUsage(),
		Platforms: make([]PlatformStorage, 0),
	}
	filesProductDir, err := safeJoin(s.cfg.DataDir, "files", product)
	if err != nil {
		return usage, errInternal("resolve files directory: %v", err)
	}
	usage.TotalBytes = walkRegularFilesTolerant(filesProductDir)
	usage.FilesBytes = usage.TotalBytes

	platformSet := make(map[string]struct{})
	manifestPlatforms, err := s.manifestPlatforms(product)
	if err != nil {
		return usage, errInternal("list platforms for %s: %v", product, err)
	}
	for _, p := range manifestPlatforms {
		platformSet[p] = struct{}{}
	}
	if entries, rerr := os.ReadDir(filesProductDir); rerr == nil {
		for _, e := range entries {
			if e.IsDir() && e.Type()&os.ModeSymlink == 0 && manifest.ValidPlatform(e.Name()) {
				platformSet[e.Name()] = struct{}{}
			}
		}
	} else if !os.IsNotExist(rerr) {
		return usage, errInternal("list installer platforms: %v", rerr)
	}
	platforms := make([]string, 0, len(platformSet))
	for p := range platformSet {
		platforms = append(platforms, p)
	}
	sort.Slice(platforms, func(i, j int) bool {
		oi, oj := platformOrder(platforms[i]), platformOrder(platforms[j])
		if oi != oj {
			return oi < oj
		}
		return platforms[i] < platforms[j]
	})

	for _, platform := range platforms {
		platformFilesDir, perr := safeJoin(filesProductDir, platform)
		if perr != nil {
			return usage, errInternal("resolve platform directory: %v", perr)
		}
		platformStorage := PlatformStorage{
			Platform:   platform,
			TotalBytes: walkRegularFilesTolerant(platformFilesDir),
			Versions:   make([]VersionStorage, 0),
		}

		type versionMeta struct {
			versionCode int64
			codeSet     bool
			channels    []ChannelStorage
		}
		metas := make(map[string]*versionMeta)
		versionSet := make(map[string]struct{})
		getMeta := func(version string) *versionMeta {
			m, ok := metas[version]
			if !ok {
				m = &versionMeta{channels: make([]ChannelStorage, 0)}
				metas[version] = m
			}
			versionSet[version] = struct{}{}
			return m
		}

		channels, cerr := s.manifestChannels(product, platform)
		if cerr != nil {
			s.log.Warn("listing channels for storage usage failed", "product", product, "platform", platform, "error", cerr)
		}
		for _, channel := range channels {
			manifests, serr := s.scanVersionManifests(product, platform, channel)
			if serr != nil {
				s.log.Warn("skipping channel for storage usage", "product", product, "platform", platform, "channel", channel, "error", serr)
				continue
			}
			if len(manifests) == 0 {
				continue
			}
			latest := s.latestVersionFor(product, platform, channel)
			history := s.historyVersions(product, platform, channel)
			for _, m := range manifests {
				meta := getMeta(m.Version)
				if !meta.codeSet {
					meta.versionCode = m.VersionCode
					meta.codeSet = true
				}
				meta.channels = append(meta.channels, ChannelStorage{
					Channel:   channel,
					IsLatest:  m.Version == latest,
					InHistory: history[m.Version],
				})
			}
		}

		if entries, rerr := os.ReadDir(platformFilesDir); rerr == nil {
			// Legacy layout: <platform>/<version>/; channel-isolated layout:
			// <platform>/<channel>/<version>/. Version and channel names are
			// disjoint (versions contain dots, channel names do not).
			for _, e := range entries {
				if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
					continue
				}
				name := e.Name()
				if manifest.ValidVersion(name) {
					if _, ok := metas[name]; !ok {
						getMeta(name)
					}
					continue
				}
				if !manifest.ValidChannel(name) {
					continue
				}
				channelDir, cerr := safeJoin(platformFilesDir, name)
				if cerr != nil {
					continue
				}
				inner, ierr := os.ReadDir(channelDir)
				if ierr != nil {
					continue
				}
				for _, ve := range inner {
					if ve.IsDir() && ve.Type()&os.ModeSymlink == 0 && manifest.ValidVersion(ve.Name()) {
						if _, ok := metas[ve.Name()]; !ok {
							getMeta(ve.Name())
						}
					}
				}
			}
		}

		versions := make([]string, 0, len(versionSet))
		for version := range versionSet {
			versions = append(versions, version)
		}
		sort.Slice(versions, func(i, j int) bool {
			return manifest.CompareVersions(versions[i], versions[j]) > 0
		})

		for _, version := range versions {
			meta := metas[version]
			files, bytes := s.versionFiles(product, platform, version)
			refs, lerr := s.latestReferences(product, platform, version)
			isLatestAny := len(refs) > 0
			if lerr != nil {
				s.log.Warn("latest reference check failed during storage usage", "product", product, "platform", platform, "version", version, "error", lerr)
				// Be conservative: never mark a version deletable if the
				// latest pointers could not be scanned.
				isLatestAny = true
			}
			platformStorage.Versions = append(platformStorage.Versions, VersionStorage{
				Version:            version,
				VersionCode:        meta.versionCode,
				Bytes:              bytes,
				Files:              files,
				Channels:           meta.channels,
				IsLatestAnyChannel: isLatestAny,
				Deletable:          !isLatestAny,
			})
		}
		usage.Platforms = append(usage.Platforms, platformStorage)
	}
	return usage, nil
}

// sweepChannelVersionStatus reports whether a valid version manifest exists
// for product/platform/channel/version and whether that channel's latest.json
// references the version. Missing/corrupt files are tolerated.
func (s *Service) sweepChannelVersionStatus(product, platform, channel, version string) (hasManifest bool, isLatest bool, err error) {
	path, perr := s.manifestVersionFile(product, platform, channel, version)
	if perr == nil {
		elems := []string{"manifests", product, platform, channel, "versions", version + ".json"}
		if serr := s.checkNoSymlinkPath(elems...); serr != nil {
			s.log.Warn("sweep skipping symlinked manifest path", "product", product, "platform", platform, "channel", channel, "version", version)
		} else {
			info, lerr := os.Lstat(path)
			switch {
			case lerr == nil:
				if info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
					if data, rerr := os.ReadFile(path); rerr == nil {
						if m, parseErr := manifest.ParseManifest(data); parseErr == nil &&
							m.Product == product && m.Platform == platform && m.Channel == channel && m.Version == version {
							return true, false, nil
						}
					}
				}
			case !os.IsNotExist(lerr):
				s.log.Warn("sweep could not stat version manifest", "product", product, "platform", platform, "channel", channel, "version", version, "error", lerr)
			}
		}
	}
	refs, lerr := s.latestReferences(product, platform, version)
	if lerr != nil {
		return false, false, lerr
	}
	for _, ref := range refs {
		if ref.channel == channel {
			return false, true, nil
		}
	}
	return false, false, nil
}

// inspectSweepDir validates that dir is a plain directory tree (no symbolic
// links or special files) and returns its regular-file byte count. ok=false
// means the candidate must be skipped for safety or because it vanished.
func (s *Service) inspectSweepDir(dir string) (bytes int64, ok bool) {
	info, lerr := os.Lstat(dir)
	if lerr != nil {
		return 0, false
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return 0, false
	}
	var total int64
	safe := true
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, werr error) error {
		if !safe {
			return filepath.SkipAll
		}
		if werr != nil {
			if os.IsNotExist(werr) {
				return nil
			}
			safe = false
			return werr
		}
		if p == dir {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			safe = false
			return filepath.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		finfo, ierr := d.Info()
		if ierr != nil {
			if os.IsNotExist(ierr) {
				return nil
			}
			safe = false
			return ierr
		}
		if !finfo.Mode().IsRegular() {
			safe = false
			return filepath.SkipAll
		}
		total += finfo.Size()
		return nil
	})
	if !safe {
		return 0, false
	}
	return total, true
}

// Sweep removes channel-isolated installer directories
// files/<product>/<platform>/<channel>/<version>/ that have no valid version
// manifest in that channel and are not referenced by any remaining manifest or
// latest.json. Legacy shared directories files/<product>/<platform>/<version>/
// are never swept (historical link compatibility). dryRun=true only lists
// candidates.
func (s *Service) Sweep(product string, dryRun bool, baseURL string) (SweepResult, error) {
	var zero SweepResult
	if err := manifest.ValidateProductField(product); err != nil {
		return zero, mapValidationError(err)
	}
	unlock := s.locks.Lock(product)
	defer unlock()

	result := SweepResult{
		DryRun:     dryRun,
		Candidates: make([]SweepCandidate, 0),
		Deleted:    make([]SweepCandidate, 0),
	}
	filesProductDir, err := safeJoin(s.cfg.DataDir, "files", product)
	if err != nil {
		return zero, errInternal("resolve files directory: %v", err)
	}
	platformEntries, rerr := os.ReadDir(filesProductDir)
	if os.IsNotExist(rerr) {
		return result, nil
	}
	if rerr != nil {
		return zero, errInternal("list installer platforms: %v", rerr)
	}
	platforms := make([]string, 0, len(platformEntries))
	for _, e := range platformEntries {
		if e.IsDir() && e.Type()&os.ModeSymlink == 0 && manifest.ValidPlatform(e.Name()) {
			platforms = append(platforms, e.Name())
		}
	}
	sort.Slice(platforms, func(i, j int) bool {
		oi, oj := platformOrder(platforms[i]), platformOrder(platforms[j])
		if oi != oj {
			return oi < oj
		}
		return platforms[i] < platforms[j]
	})

	deletedAny := false
	for _, platform := range platforms {
		platformDir, perr := safeJoin(filesProductDir, platform)
		if perr != nil {
			return zero, errInternal("resolve platform directory: %v", perr)
		}
		entries, derr := os.ReadDir(platformDir)
		if derr != nil {
			s.log.Warn("sweep could not read platform directory", "product", product, "platform", platform, "error", derr)
			continue
		}
		for _, ce := range entries {
			if !ce.IsDir() || ce.Type()&os.ModeSymlink != 0 || !manifest.ValidChannel(ce.Name()) {
				// Legacy layout directories (<platform>/<version>/) and unknown
				// entries are never swept.
				continue
			}
			channel := ce.Name()
			channelDir, cerr := safeJoin(platformDir, channel)
			if cerr != nil {
				s.log.Warn("sweep skipping unsafe channel directory", "product", product, "platform", platform, "channel", channel, "error", cerr)
				continue
			}
			chEntries, rerr := os.ReadDir(channelDir)
			if rerr != nil {
				s.log.Warn("sweep could not read channel directory", "product", product, "platform", platform, "channel", channel, "error", rerr)
				continue
			}
			versions := make([]string, 0)
			for _, e := range chEntries {
				if e.IsDir() && e.Type()&os.ModeSymlink == 0 && manifest.ValidVersion(e.Name()) {
					versions = append(versions, e.Name())
				}
			}
			sort.Slice(versions, func(i, j int) bool {
				return manifest.CompareVersions(versions[i], versions[j]) > 0
			})
			for _, version := range versions {
				hasManifest, isLatest, serr := s.sweepChannelVersionStatus(product, platform, channel, version)
				if serr != nil {
					s.log.Warn("sweep skipping version after manifest scan failed", "product", product, "platform", platform, "channel", channel, "version", version, "error", serr)
					continue
				}
				if hasManifest || isLatest {
					continue
				}
				prefix := channelDirURLPath(product, platform, channel, version)
				referenced, rerr := s.dirReferencedByRemainingManifests(product, platform, prefix, nil)
				if rerr != nil {
					s.log.Warn("sweep skipping version after reference scan failed", "product", product, "platform", platform, "channel", channel, "version", version, "error", rerr)
					continue
				}
				if referenced {
					continue
				}
				dir, jerr := safeJoin(channelDir, version)
				if jerr != nil {
					s.log.Warn("sweep skipping unsafe installer path", "product", product, "platform", platform, "channel", channel, "version", version, "error", jerr)
					continue
				}
				bytes, ok := s.inspectSweepDir(dir)
				if !ok {
					s.log.Warn("sweep skipping unsafe or vanished installer directory", "product", product, "platform", platform, "channel", channel, "version", version)
					continue
				}
				candidate := SweepCandidate{Platform: platform, Channel: channel, Version: version, Bytes: bytes}
				result.Candidates = append(result.Candidates, candidate)
				if dryRun {
					continue
				}
				if rerr := os.RemoveAll(dir); rerr != nil {
					s.log.Warn("sweep failed to remove installer directory", "product", product, "platform", platform, "channel", channel, "version", version, "error", rerr)
					continue
				}
				_ = atomicfile.SyncDir(channelDir)
				result.Deleted = append(result.Deleted, candidate)
				result.FreedBytes += bytes
				deletedAny = true
				s.log.Info("sweep deleted unreferenced installer directory", "product", product, "platform", platform, "channel", channel, "version", version, "bytes", bytes)
			}
		}
	}
	if !dryRun {
		if deletedAny {
			if rerr := s.regenerateLanding(product, baseURL); rerr != nil {
				return result, rerr
			}
		}
		s.log.Info("sweep completed",
			"product", product,
			"dryRun", dryRun,
			"candidates", len(result.Candidates),
			"deleted", len(result.Deleted),
			"freedBytes", result.FreedBytes,
		)
	}
	return result, nil
}

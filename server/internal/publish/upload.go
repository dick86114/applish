package publish

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dick86114/applish/server/internal/atomicfile"
	"github.com/dick86114/applish/server/internal/config"
)

// uploadedAsset is a streamed multipart file written to a temp file under
// <data>/tmp, with its computed SHA-256 and size.
type uploadedAsset struct {
	index    int
	tempPath string
	sha256   string
	size     int64
}

// uploadInput is the raw multipart content of a publish request. Callers must
// call Cleanup once finished; it removes any temp files that were not moved
// into their final location.
type uploadInput struct {
	manifestData []byte
	manifestSeen bool
	assets       map[int]*uploadedAsset
	historical   *bool
	allowReplace *bool
}

// Cleanup removes remaining temp files. Temp files that were successfully
// renamed into place no longer exist and are ignored.
func (u *uploadInput) Cleanup() {
	if u == nil {
		return
	}
	for _, a := range u.assets {
		if a.tempPath != "" {
			_ = os.Remove(a.tempPath)
		}
	}
}

// readUpload streams a multipart/form-data publish body into temp files while
// computing SHA-256 digests and enforcing all size limits. Parts may appear in
// any order. The caller must have already authenticated the request.
func (h *Handler) readUpload(w http.ResponseWriter, r *http.Request) (*uploadInput, *APIError) {
	cfg := h.svc.cfg

	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		h.abortBodyDrain(w)
		return nil, apiErr(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be multipart/form-data with a boundary")
	}

	// Bound the total request body. MaxBytesReader also closes the request
	// body when the limit is exceeded.
	body := http.MaxBytesReader(w, r.Body, cfg.MaxBodyBytes)

	// Per-request upload deadline (covers reading the whole body). Successful
	// reads switch to a short drain deadline below instead of clearing the
	// deadline; error paths abort the drain immediately so a body the client
	// stopped sending cannot hold the connection for the remaining
	// UploadTimeout.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(cfg.UploadTimeout))

	mr := multipart.NewReader(body, params["boundary"])
	in := &uploadInput{assets: make(map[int]*uploadedAsset)}
	failRead := func(e *APIError) (*uploadInput, *APIError) {
		in.Cleanup()
		h.abortBodyDrain(w)
		return nil, e
	}
	fail := func(e *APIError) (*uploadInput, *APIError) {
		in.Cleanup()
		return nil, e
	}

	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return failRead(mapReadError(err, cfg))
		}
		name := part.FormName()
		switch {
		case name == "manifest":
			if in.manifestSeen {
				_ = part.Close()
				return failRead(apiErr(http.StatusBadRequest, "duplicate_manifest", "manifest field may only be sent once"))
			}
			data, rerr := readLimited(part, cfg.MaxManifestBytes)
			_ = part.Close()
			if rerr != nil {
				return failRead(mapFieldReadError(rerr, "manifest_too_large", "manifest is too large"))
			}
			in.manifestData = data
			in.manifestSeen = true

		case name == "historical" || name == "allowReplace":
			val, rerr := readLimited(part, 32)
			_ = part.Close()
			if rerr != nil {
				return failRead(apiErr(http.StatusBadRequest, "invalid_field", "invalid value for %s", name))
			}
			b, perr := strconv.ParseBool(strings.TrimSpace(string(val)))
			if perr != nil {
				return failRead(apiErr(http.StatusBadRequest, "invalid_field", "%s must be true or false", name))
			}
			if name == "historical" {
				in.historical = &b
			} else {
				in.allowReplace = &b
			}

		case strings.HasPrefix(name, "asset-"):
			idxStr := strings.TrimPrefix(name, "asset-")
			idx, ok := parseAssetIndex(idxStr)
			if !ok {
				_ = part.Close()
				return failRead(apiErr(http.StatusBadRequest, "invalid_asset_field", "invalid asset field %q", name))
			}
			if idx >= cfg.MaxAssets {
				_ = part.Close()
				return failRead(apiErr(http.StatusBadRequest, "too_many_assets", "at most %d assets are allowed per version", cfg.MaxAssets))
			}
			if _, dup := in.assets[idx]; dup {
				_ = part.Close()
				return failRead(apiErr(http.StatusBadRequest, "duplicate_asset", "asset-%d was sent more than once", idx))
			}
			ua, aerr := h.receiveFile(part, idx)
			_ = part.Close()
			if aerr != nil {
				return failRead(aerr)
			}
			in.assets[idx] = ua

		default:
			_ = part.Close()
			return failRead(apiErr(http.StatusBadRequest, "unexpected_field", "unexpected multipart field %q", name))
		}
	}

	// The multipart closing boundary was reached. Switch to a short drain
	// deadline before validating required fields (including missing_manifest)
	// rather than clearing it: epilogue or declared-but-unsent transport bytes
	// then fail the finishRequest drain quickly instead of hanging, while a
	// complete body returns immediately and remains keep-alive reusable.
	h.setUploadDrainDeadline(w)
	if !in.manifestSeen {
		return fail(apiErr(http.StatusBadRequest, "missing_manifest", "multipart field \"manifest\" is required"))
	}
	return in, nil
}

// receiveFile streams one asset part into <data>/tmp, hashing as it goes.
// The part is never buffered in memory.
func (h *Handler) receiveFile(part *multipart.Part, index int) (*uploadedAsset, *APIError) {
	cfg := h.svc.cfg
	tmpDir := filepath.Join(cfg.DataDir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, errInternal("create temp directory: %v", err)
	}
	tmp, err := os.CreateTemp(tmpDir, "upload-*.part")
	if err != nil {
		return nil, errInternal("create temp file: %v", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}

	hsh := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, hsh), io.LimitReader(part, cfg.MaxFileBytes+1))
	if copyErr != nil {
		cleanup()
		var mbe *http.MaxBytesError
		if errors.As(copyErr, &mbe) {
			return nil, apiErr(http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds %d bytes", cfg.MaxBodyBytes)
		}
		return nil, apiErr(http.StatusBadRequest, "malformed_multipart", "failed to read asset-%d", index)
	}
	if n > cfg.MaxFileBytes {
		cleanup()
		return nil, apiErr(http.StatusRequestEntityTooLarge, "file_too_large", "asset-%d exceeds maximum file size of %d bytes", index, cfg.MaxFileBytes)
	}
	if n == 0 {
		cleanup()
		return nil, apiErr(http.StatusBadRequest, "empty_asset", "asset-%d is empty", index)
	}
	if err := atomicfile.SyncAndClose(tmp, 0o644); err != nil {
		_ = os.Remove(tmpPath)
		return nil, errInternal("finalize temp file: %v", err)
	}
	return &uploadedAsset{
		index:    index,
		tempPath: tmpPath,
		sha256:   hex.EncodeToString(hsh.Sum(nil)),
		size:     n,
	}, nil
}

func parseAssetIndex(s string) (int, bool) {
	if s == "" || len(s) > 6 {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	if len(s) > 1 && s[0] == '0' {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

type tooLargeError struct{}

func (tooLargeError) Error() string { return "value too large" }

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, tooLargeError{}
	}
	return data, nil
}

func mapFieldReadError(err error, code, msg string) *APIError {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return apiErr(http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum size")
	}
	if _, ok := err.(tooLargeError); ok {
		return apiErr(http.StatusRequestEntityTooLarge, code, "%s", msg)
	}
	if isReadTimeout(err) {
		return apiErr(http.StatusBadRequest, "invalid_request", "request body read timed out")
	}
	// Never echo raw read errors (which can contain peer addresses/ports).
	return apiErr(http.StatusBadRequest, "malformed_multipart", "failed to read multipart field")
}

func mapReadError(err error, cfg config.Config) *APIError {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return apiErr(http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds %d bytes", cfg.MaxBodyBytes)
	}
	if isReadTimeout(err) {
		return apiErr(http.StatusBadRequest, "invalid_request", "request body read timed out")
	}
	// Never echo raw read errors (which can contain peer addresses/ports).
	return apiErr(http.StatusBadRequest, "malformed_multipart", "malformed multipart body")
}

// isReadTimeout reports whether err is a network deadline error.
func isReadTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

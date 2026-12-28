package publish

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// errUnsafeStaticPath marks a static path that must not be served: a hidden
// (dot-prefixed) segment, a symbolic link component or final file, a
// directory, FIFO/device or other non-regular file, or a path traversal
// element. Callers map it to 404 without leaking details.
var errUnsafeStaticPath = errors.New("unsafe static path")

// validateStaticPathElement rejects path segments that must never be served
// from static roots: empty, ".", "..", separators/NUL, and any hidden name
// starting with a dot (dotfiles, .env, .vite, ...).
func validateStaticPathElement(e string) error {
	if e == "" || e == "." || e == ".." || strings.ContainsAny(e, "/\\\x00") || strings.HasPrefix(e, ".") {
		return errUnsafeStaticPath
	}
	return nil
}

// Test-only seams (nil in production) for deterministically exercising the
// stat -> open symlink-swap race windows in openRegularNoSymlink.
var (
	testAfterRootLstat         func(root string)
	testAfterIntermediateLstat func(path string)
	testAfterFinalLstat        func(path string)
)

// openRegularNoSymlink resolves elems under root and opens the final regular
// file without following symbolic links at the root, any intermediate
// component, or the final file.
//
// Security properties (L-B2 race hardening):
//   - The root is Lstat-checked (rejecting a symlinked/non-directory root),
//     then opened with os.OpenRoot (a directory handle / openat root), and the
//     opened directory inode is compared via os.SameFile with the Lstat result,
//     so a root swapped to a symlink between the check and open is rejected.
//   - Each intermediate component is Lstat-checked relative to the already
//     opened directory handle (no dot-prefixed, no symlink, must be a
//     directory), then opened with Root.OpenRoot (which itself refuses symlink
//     targets escaping the root) and compared via os.SameFile, so the held
//     descriptor cannot be redirected by replacing an ancestor path.
//   - The final component is Lstat-checked (regular file, no symlink), opened
//     relative to the held directory with O_NONBLOCK (a FIFO swapped in after
//     the check therefore cannot block) and verified with fstat: it must be a
//     regular file and the same inode as the Lstat result. FIFOs, devices,
//     sockets and directories are rejected.
//
// Return shapes match the previous implementation: unsafe/symlink/special
// paths return errUnsafeStaticPath, missing paths and an intermediate
// non-directory return os.ErrNotExist (so the admin SPA fallback still treats
// missing non-asset routes as SPA paths).
func openRegularNoSymlink(root string, elems ...string) (*os.File, os.FileInfo, error) {
	if root == "" || len(elems) == 0 {
		return nil, nil, errUnsafeStaticPath
	}
	for _, e := range elems {
		if err := validateStaticPathElement(e); err != nil {
			return nil, nil, err
		}
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, nil, err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, nil, errUnsafeStaticPath
	}
	if testAfterRootLstat != nil {
		testAfterRootLstat(root)
	}
	rootHandle, err := os.OpenRoot(root)
	if err != nil {
		return nil, nil, mapRootErr(err)
	}
	defer rootHandle.Close()
	openedRootInfo, err := rootHandle.Stat(".")
	if err != nil {
		return nil, nil, mapRootErr(err)
	}
	if !openedRootInfo.IsDir() || !os.SameFile(rootInfo, openedRootInfo) {
		return nil, nil, errUnsafeStaticPath
	}

	cur := rootHandle
	closeCur := false
	defer func() {
		if closeCur {
			_ = cur.Close()
		}
	}()
	for i, e := range elems {
		if i == len(elems)-1 {
			f, info, err := openRegularLeaf(cur, e, filepath.Join(root, filepath.Join(elems...)))
			return f, info, err
		}
		info, lerr := cur.Lstat(e)
		if lerr != nil {
			return nil, nil, mapRootErr(lerr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, errUnsafeStaticPath
		}
		if !info.IsDir() {
			// A regular file in an intermediate position: no such file.
			return nil, nil, os.ErrNotExist
		}
		if testAfterIntermediateLstat != nil {
			testAfterIntermediateLstat(filepath.Join(root, filepath.Join(elems[:i+1]...)))
		}
		nextRoot, oerr := cur.OpenRoot(e)
		if oerr != nil {
			return nil, nil, mapRootErr(oerr)
		}
		nextInfo, serr := nextRoot.Stat(".")
		if serr != nil {
			_ = nextRoot.Close()
			return nil, nil, mapRootErr(serr)
		}
		if !nextInfo.IsDir() || !os.SameFile(info, nextInfo) {
			_ = nextRoot.Close()
			return nil, nil, errUnsafeStaticPath
		}
		if closeCur {
			_ = cur.Close()
		}
		cur = nextRoot
		closeCur = true
	}
	return nil, nil, errUnsafeStaticPath
}

// openRegularLeaf opens the final element relative to dir without following a
// symlink and verifies it is the same regular-file inode that Lstat observed.
func openRegularLeaf(dir *os.Root, name, fullPath string) (*os.File, os.FileInfo, error) {
	finalInfo, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, mapRootErr(err)
	}
	if finalInfo.Mode()&os.ModeSymlink != 0 || !finalInfo.Mode().IsRegular() {
		return nil, nil, errUnsafeStaticPath
	}
	if testAfterFinalLstat != nil {
		testAfterFinalLstat(fullPath)
	}
	// O_NONBLOCK keeps a FIFO swapped in after the Lstat from blocking inside
	// open; fstat below rejects any non-regular result.
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, mapRootErr(err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(finalInfo, info) {
		_ = f.Close()
		return nil, nil, errUnsafeStaticPath
	}
	return f, info, nil
}

func mapRootErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return os.ErrNotExist
	case errors.Is(err, syscall.ENOTDIR):
		// Intermediate non-directory (or raced swap): treat as missing, matching
		// the prior Lstat behavior used by the SPA fallback.
		return os.ErrNotExist
	case errors.Is(err, syscall.ELOOP):
		return errUnsafeStaticPath
	default:
		// os.Root refused a symlink target that escapes the root boundary
		// (its escape error is unexported) or another path-resolution check
		// failed: reject as unsafe rather than surfacing the path detail.
		return errUnsafeStaticPath
	}
}

// staticFileExtensionAllowed reports whether a static file extension is in
// the allowlist for a given static root. Installer downloads (/files/) and
// public landing/icon files keep their existing per-path rules; admin SPA
// files are restricted to web asset extensions.
func staticFileExtensionAllowed(ext string, allowed map[string]bool) bool {
	return allowed[strings.ToLower(ext)]
}

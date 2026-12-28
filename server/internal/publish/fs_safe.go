package publish

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// openRegularNoSymlink resolves elems under root with Lstat on every component
// (root included) to reject symbolic links and non-directory intermediates,
// and opens the final regular file. The opened descriptor's stat is compared
// with the Lstat result so a symlink swapped in between the check and open is
// rejected as well. FIFOs, devices, sockets and directories are rejected.
func openRegularNoSymlink(root string, elems ...string) (*os.File, os.FileInfo, error) {
	if root == "" || len(elems) == 0 {
		return nil, nil, errUnsafeStaticPath
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, nil, err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, nil, errUnsafeStaticPath
	}
	cur := root
	var finalInfo os.FileInfo
	for i, e := range elems {
		if err := validateStaticPathElement(e); err != nil {
			return nil, nil, err
		}
		cur = filepath.Join(cur, e)
		info, err := os.Lstat(cur)
		if err != nil {
			return nil, nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, nil, errUnsafeStaticPath
		}
		if i < len(elems)-1 {
			if !info.IsDir() {
				// A regular file in an intermediate position: no such file.
				return nil, nil, os.ErrNotExist
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return nil, nil, errUnsafeStaticPath
		}
		finalInfo = info
	}
	f, err := os.Open(cur)
	if err != nil {
		return nil, nil, err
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

// staticFileExtensionAllowed reports whether a static file extension is in
// the allowlist for a given static root. Installer downloads (/files/) and
// public landing/icon files keep their existing per-path rules; admin SPA
// files are restricted to web asset extensions.
func staticFileExtensionAllowed(ext string, allowed map[string]bool) bool {
	return allowed[strings.ToLower(ext)]
}

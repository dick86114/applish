// Command genhash prints a PHC argon2id hash for DIST_ADMIN_PASSWORD_HASH.
//
// Read the password from stdin instead of passing it as an argument so it does
// not land in shell history or process listings:
//
//	printf 'Admin password: '; read -rs ADMIN_PW; echo
//	printf '%s' "$ADMIN_PW" | go run ./internal/admin/genhash
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/dick86114/applish/server/internal/admin"
)

const (
	maxPasswordBytes = 1024
	minPasswordRunes = 12
)

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "genhash:", err)
		os.Exit(1)
	}
}

func run(in io.Reader, out io.Writer) error {
	data, err := io.ReadAll(io.LimitReader(in, maxPasswordBytes+1))
	if err != nil {
		return fmt.Errorf("read password from stdin: %w", err)
	}
	if len(data) > maxPasswordBytes {
		return errors.New("password is too long")
	}
	password := strings.TrimRight(string(data), "\r\n")
	if password == "" {
		return errors.New("empty password; pipe the admin password on stdin")
	}
	if strings.ContainsAny(password, "\r\n") {
		return errors.New("password must be a single line")
	}
	if utf8.RuneCountInString(password) < minPasswordRunes {
		return fmt.Errorf("password must be at least %d characters; use a strong unique admin password", minPasswordRunes)
	}
	hash, err := admin.HashPassword(password)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(out, hash); err != nil {
		return err
	}
	return nil
}

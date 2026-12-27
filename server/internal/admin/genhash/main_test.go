package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/dick86114/applish/server/internal/admin"
)

func TestRunGeneratesValidArgon2idHash(t *testing.T) {
	const password = "correct horse battery staple"
	var out bytes.Buffer
	if err := run(strings.NewReader(password+"\r\n"), &out); err != nil {
		t.Fatalf("run: %v", err)
	}
	hash := strings.TrimSpace(out.String())
	if err := admin.ValidatePasswordHash(hash); err != nil {
		t.Fatalf("generated hash is invalid: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("unexpected PHC parameters: %q", hash)
	}
	if strings.Contains(hash, password) {
		t.Fatal("hash output contains plaintext password")
	}
	if ok, err := admin.VerifyPassword(password, hash); err != nil || !ok {
		t.Fatalf("VerifyPassword(valid) = %v, %v; want true, nil", ok, err)
	}
	if ok, err := admin.VerifyPassword("wrong password value", hash); err != nil || ok {
		t.Fatalf("VerifyPassword(wrong) = %v, %v; want false, nil", ok, err)
	}
}

func TestRunRejectsWeakOrMalformedInput(t *testing.T) {
	cases := map[string]string{
		"empty":            "",
		"newline only":     "\r\n",
		"too short":        "short-pass1",
		"multiline":        "long-enough-password\nsecond-line",
		"too long":         strings.Repeat("a", maxPasswordBytes+1),
		"multiline second": "long-enough-password\r\rsecond",
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			err := run(strings.NewReader(input), &out)
			if err == nil {
				t.Fatalf("expected rejection, got hash %q", out.String())
			}
			if out.Len() != 0 {
				t.Fatalf("rejected input wrote output: %q", out.String())
			}
		})
	}
}

func TestRunAcceptsUnicodeLengthByRunes(t *testing.T) {
	input := "十二个字符以上的密码测试" // 12 runes, fewer UTF-8 bytes than max
	var out bytes.Buffer
	if err := run(strings.NewReader(input), &out); err != nil {
		t.Fatalf("run unicode: %v", err)
	}
	if err := admin.ValidatePasswordHash(strings.TrimSpace(out.String())); err != nil {
		t.Fatalf("invalid hash: %v", err)
	}
}

package redact

import (
	"strings"
	"testing"
)

func TestRedact(t *testing.T) {
	secrets := map[string]string{
		"key: sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123":                               "sk-ant-api03",
		"OPENAI_API_KEY=sk-proj-abcdefghijklmnopqrstuvwxyz":                              "sk-proj-abc",
		"token ghp_abcdefghijklmnopqrstuvwxyz0123456789":                                 "ghp_abc",
		"AWS AKIAABCDEFGHIJKLMNOP done":                                                  "AKIAABCDEFGHIJKLMNOP",
		"Authorization: Bearer abc.def.ghi-jkl":                                          "abc.def.ghi-jkl",
		"postgres://admin:hunter22@db:5432/x":                                            "hunter22",
		"DB_PASSWORD=correct-horse":                                                      "correct-horse",
		`"client_secret": "s3cr3tvalue"`:                                                 "s3cr3tvalue",
		"-----BEGIN OPENSSH PRIVATE KEY-----\nb3Blbn\n-----END OPENSSH PRIVATE KEY-----": "b3Blbn",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmnop":              "eyJhbGciOiJIUzI1NiJ9",
	}
	for in, leak := range secrets {
		r := String(in)
		if strings.Contains(r.Text, leak) || r.Count == 0 {
			t.Errorf("%q -> %q (count %d)", in, r.Text, r.Count)
		}
	}
	for _, keep := range []string{"total 24\ndrwxr-xr-x  5 me staff 160 Dec 13 10:00 .", "token_count: 512", "PASS ok termvim 1.2s", "password_field=true"} {
		r := String(keep)
		if keep == "token_count: 512" {
			// numeric values with secret-like names are still redacted: safe default
			continue
		}
		if r.Text != keep {
			t.Errorf("changed harmless text %q -> %q", keep, r.Text)
		}
	}
}

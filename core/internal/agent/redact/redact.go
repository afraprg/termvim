// Package redact removes likely secrets from text before it is sent to an AI
// provider. It is a best-effort filter: patterns for well-known token formats,
// private keys, and "name = value" assignments whose name looks secret.
package redact

import (
	"regexp"
	"strings"
)

type pattern struct {
	kind string
	re   *regexp.Regexp
	// group is the submatch to replace (0 = whole match).
	group int
}

var patterns = []pattern{
	{"private key", regexp.MustCompile(`(?s)-----BEGIN[A-Z ]*PRIVATE KEY( BLOCK)?-----.*?(-----END[A-Z ]*PRIVATE KEY( BLOCK)?-----|\z)`), 0},
	{"anthropic key", regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{20,}`), 0},
	{"openai key", regexp.MustCompile(`sk-(proj-|svcacct-|admin-)?[A-Za-z0-9_\-]{20,}`), 0},
	{"github token", regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{40,})\b`), 0},
	{"gitlab token", regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}\b`), 0},
	{"slack token", regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}\b`), 0},
	{"aws access key", regexp.MustCompile(`\b(AKIA|ASIA)[A-Z0-9]{16}\b`), 0},
	{"google api key", regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`), 0},
	{"stripe key", regexp.MustCompile(`\b[rs]k_(live|test)_[A-Za-z0-9]{20,}\b`), 0},
	{"npm token", regexp.MustCompile(`\bnpm_[A-Za-z0-9]{36}\b`), 0},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{10,}\.eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\b`), 0},
	{"bearer token", regexp.MustCompile(`(?i)\b(authorization:\s*(?:bearer|basic|token)\s+)([A-Za-z0-9._~+/=\-]{8,})`), 2},
	{"url password", regexp.MustCompile(`\b([a-z][a-z0-9+.\-]*://[^\s:/@]+:)([^\s@/]{1,})@`), 2},
	{"secret", regexp.MustCompile(`(?i)\b([A-Za-z0-9_.\-]*(?:password|passwd|secret|token|api[_\-]?key|access[_\-]?key|private[_\-]?key|client[_\-]?secret|auth)[A-Za-z0-9_.\-]*["']?\s*[:=]\s*["']?)([^\s"',;]{4,})`), 2},
}

// Result reports what was removed.
type Result struct {
	Text  string
	Count int
	Kinds []string
}

// String redacts s.
func String(s string) Result {
	r := Result{Text: s}
	for _, p := range patterns {
		if !p.re.MatchString(r.Text) {
			continue
		}
		n := 0
		r.Text = p.re.ReplaceAllStringFunc(r.Text, func(m string) string {
			if p.group == 0 {
				n++
				return "[REDACTED " + p.kind + "]"
			}
			sm := p.re.FindStringSubmatchIndex(m)
			if sm == nil || sm[2*p.group] < 0 {
				return m
			}
			v := m[sm[2*p.group]:sm[2*p.group+1]]
			if strings.HasPrefix(v, "[REDACTED") || v == "true" || v == "false" || v == "null" {
				return m
			}
			n++
			return m[:sm[2*p.group]] + "[REDACTED]" + m[sm[2*p.group+1]:]
		})
		if n > 0 {
			r.Count += n
			r.Kinds = append(r.Kinds, p.kind)
		}
	}
	return r
}

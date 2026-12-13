package spec

import (
	"strings"
	"unicode"
)

// secretWords are the words that make a name look secret (ADR 14). A word is
// matched whole, so "author" is not "auth".
var secretWords = map[string]bool{
	"token": true, "tokens": true, "secret": true, "secrets": true,
	"password": true, "passwords": true, "passwd": true,
	"credential": true, "credentials": true,
	"auth": true, "authorization": true,
	"apikey": true, "privatekey": true,
	"env": true, "args": true,
}

// secretPairs are two words that look secret together: api key, private key.
var secretPairs = map[[2]string]bool{{"api", "key"}: true, {"private", "key"}: true}

// LooksSecret reports whether a field path or name looks like it holds a
// secret. Each segment is split into words at dots, "-", "_" and camelCase
// boundaries and compared case-insensitively, so apiKey, x-api-key,
// API_KEY and clientSecret all match. It will miss some secrets; nothing is
// sent unless it is listed, so a miss leaves a field unflagged, never sent.
func LooksSecret(path string) bool {
	words := Words(path)
	for i, w := range words {
		if secretWords[w] {
			return true
		}
		if i+1 < len(words) && secretPairs[[2]string{w, words[i+1]}] {
			return true
		}
	}
	return false
}

// Words splits text at every character that is not a letter or digit and at
// camelCase boundaries, and lower-cases the words: "clientSecret" is client,
// secret and "APIKey" is api, key.
func Words(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 && unicode.IsUpper(r) {
			prev := rs[i-1]
			nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

package main

import (
	"strings"
	"unicode/utf8"
)

// Text from a request is checked here, once, before it reaches SQL (#208,
// #214). PostgreSQL text cannot hold a NUL character, and a UTF8 database
// refuses invalid UTF-8 (SQLSTATE 22021): passing either on would answer 500.

// validText reports whether s can be stored as PostgreSQL text: valid UTF-8
// without NUL characters.
func validText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

// textError is the 400 message for a field whose value s is not validText,
// or "" when s is valid.
func textError(field, s string) string {
	if validText(s) {
		return ""
	}
	return field + " must be valid UTF-8 text without NUL characters"
}

// validTitle trims s, a document title or version name called field in the
// message, and checks it is text of 1 to 200 characters. It returns the
// trimmed value and "", or the 400 message.
func validTitle(field, s string) (string, string) {
	if msg := textError(field, s); msg != "" {
		return "", msg
	}
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n < 1 || n > maxTitle {
		return "", field + " must be 1 to 200 characters"
	}
	return s, ""
}

// validUsername reports whether name can belong to an account (usernameRE,
// which also rules out NUL and non-ASCII bytes). A username from a path or a
// body that cannot is answered as an unknown user, without a query.
func validUsername(name string) bool {
	return usernameRE.MatchString(name)
}

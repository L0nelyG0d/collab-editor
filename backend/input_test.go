package main

import (
	"strings"
	"testing"
)

// The shared input checks of #214 need no database.
func TestValidText(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		s    string
		want bool
	}{
		{"", true},
		{"plain", true},
		{"Привет, 世界", true},
		{"a\x00b", false},
		{"\x00", false},
		{"a\xffb", false},
		{"\xc3", false}, // truncated multi-byte sequence
	} {
		if got := validText(tt.s); got != tt.want {
			t.Errorf("validText(%q) = %v, want %v", tt.s, got, tt.want)
		}
	}
}

func TestValidTitle(t *testing.T) {
	t.Parallel()
	const (
		badText   = "title must be valid UTF-8 text without NUL characters"
		badLength = "title must be 1 to 200 characters"
	)
	for _, tt := range []struct {
		in, want, msg string
	}{
		{"  Notes  ", "Notes", ""},
		{strings.Repeat("я", maxTitle), strings.Repeat("я", maxTitle), ""},
		{strings.Repeat("я", maxTitle+1), "", badLength},
		{"   ", "", badLength},
		{"", "", badLength},
		{"x\x00", "", badText},
		{" \x00 ", "", badText},
		{"a\xffb", "", badText},
	} {
		got, msg := validTitle("title", tt.in)
		if got != tt.want || msg != tt.msg {
			t.Errorf("validTitle(%q) = %q, %q; want %q, %q", tt.in, got, msg, tt.want, tt.msg)
		}
	}
	if _, msg := validTitle("name", "v\x00"); msg != "name must be valid UTF-8 text without NUL characters" {
		t.Errorf("the message names the field: %q", msg)
	}
}

func TestValidUsername(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		s    string
		want bool
	}{
		{"alice", true},
		{"a_b-9", true},
		{"ab", false},
		{"Alice", false},
		{"a\x00b", false},
		{"a\xffb", false},
		{"a�b", false},
		{strings.Repeat("a", 33), false},
	} {
		if got := validUsername(tt.s); got != tt.want {
			t.Errorf("validUsername(%q) = %v, want %v", tt.s, got, tt.want)
		}
	}
}

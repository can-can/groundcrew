package safetext

import (
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Line gives a text of other people as one line of at most n characters
// (and "…"), with no control and no format characters.
func Line(text string, n int) string {
	text = strings.Map(func(c rune) rune {
		switch {
		case unicode.IsSpace(c):
			return ' '
		case !unicode.IsGraphic(c):
			return -1
		}
		return c
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if c := []rune(text); len(c) > n {
		return string(c[:n]) + "…"
	}
	return text
}

// Cut gives at most the first n bytes of s, and "…" when there are more.
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// Cause is the cause of a request error with no URL in it.
func Cause(err error) string {
	if ue, ok := err.(*url.Error); ok {
		return ue.Err.Error()
	}
	return err.Error()
}

// tokenMaxLen is the most characters of a token that a person types.
const tokenMaxLen = 255

// Token removes the space around a token that a person typed, and refuses
// a value that cannot be a token.
func Token(s string) (string, error) {
	s = strings.TrimSpace(s)
	bad := func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }
	if s == "" || utf8.RuneCountInString(s) > tokenMaxLen || strings.ContainsFunc(s, bad) {
		return "", errors.New("The token must be one line with no space in it.")
	}
	return s, nil
}

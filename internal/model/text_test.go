package model

import (
	"strings"
	"testing"
	"unicode"
)

func TestMessageTextRejectsHiddenAndDirectionCharacters(t *testing.T) {
	bad := map[string]string{
		"bidi override":    "rm -rf ‮/",
		"zero width space": "a​b",
		"zwj":              "a‍b",
		"tag letter":       "a\U000e0041b",
		"tag cancel":       "a\U000e007fb",
		"word joiner":      "a⁠b",
		"bom":              "\ufeffa",
		"nbsp":             "a b",
		"ideographic":      "a　b",
		"line separator":   "a b",
		"nul":              "a\x00b",
		"escape":           "a\x1bb",
		"del":              "a\x7fb",
		"hangul filler":    "aㅤb",
		"braille blank":    "a⠀b",
		"cgj":              "a͏b",
		"vs17":             "a\U000e0100b",
		"private use":      "ab",
		"unassigned":       "a\U0010fffeb",
		"lone surrogate":   string([]byte{'a', 0xed, 0xa0, 0x80}),
		"invalid utf8":     string([]byte{'a', 0xff}),
	}
	for name, m := range bad {
		if err := ValidMessageText(m); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestMessageTextAcceptsOrdinaryText(t *testing.T) {
	good := []string{
		"check the deploy, then reply",
		"line one\nline two\r\n\tindented",
		"umlauts äöüß, accents é, CJK 日本語, Cyrillic Привет",
		"emoji 👍 and ❤️ and ✔",
		"quotes “x” — dash … ellipsis",
	}
	for _, m := range good {
		if err := ValidMessageText(m); err != nil {
			t.Errorf("%q rejected: %v", m, err)
		}
	}
}

func TestVisibleEscapesWhatTheEyeCannotSee(t *testing.T) {
	got := Visible("a‮b​c\U000e0041d e")
	for _, want := range []string{"⟦U+202E⟧", "⟦U+200B⟧", "⟦U+E0041⟧", "⟦U+00A0⟧"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q missing %s", got, want)
		}
	}
	if Visible("plain\nline\ttab ok") != "plain\nline\ttab ok" {
		t.Fatal("ordinary text altered")
	}
	if strings.ContainsRune(Visible("x\x00y"), 0) {
		t.Fatal("nul kept")
	}
}

func TestValidUnit(t *testing.T) {
	for _, u := range []string{"work.target", "a-b.service", "x@y.service", "user\\x2d.slice"} {
		if !ValidUnit(u) {
			t.Errorf("%q rejected", u)
		}
	}
	for _, u := range []string{"", "-x.service", "--now", "work", "a b.service", "a.service\n", "../x.service", "x.unknown"} {
		if ValidUnit(u) {
			t.Errorf("%q accepted", u)
		}
	}
}

func eachRune(t *unicode.RangeTable, f func(rune)) {
	for _, r := range t.R16 {
		for c := rune(r.Lo); c <= rune(r.Hi); c += rune(r.Stride) {
			f(c)
		}
	}
	for _, r := range t.R32 {
		for c := rune(r.Lo); c <= rune(r.Hi); c += rune(r.Stride) {
			f(c)
		}
	}
}

func TestNoInvisibleDefaultIgnorableRuneSurvivesAfterAVisibleCharacter(t *testing.T) {
	for _, table := range []*unicode.RangeTable{unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point} {
		eachRune(table, func(r rune) {
			for _, prefix := range []string{"a", "é", "❤", "日", "1"} {
				if r == 0xfe0e || r == 0xfe0f {
					continue
				}
				if ValidMessageText(prefix+string(r)) == nil {
					t.Errorf("%q + U+%04X accepted", prefix, r)
				}
			}
		})
	}
	for _, r := range []rune{0x17b4, 0x17b5, 0x180b, 0x180c, 0x180d, 0x180f, 0xfe00, 0xfe01, 0xfe0d, 0xe0100} {
		if ValidMessageText("❤"+string(r)) == nil {
			t.Errorf("U+%04X accepted", r)
		}
	}
}

func TestEmojiPresentationSelectorOnlyAfterASymbolAndOnlyOnce(t *testing.T) {
	good := []string{"❤️", "✔️ done", "☺︎", "1️⃣", "#️⃣", "👍️"}
	for _, m := range good {
		if err := ValidMessageText(m); err != nil {
			t.Errorf("%q rejected: %v", m, err)
		}
	}
	bad := []string{"x️", "é️", "️", "❤️️", "❤︎️", "1️", " ️", "日️", "\n️"}
	for _, m := range bad {
		if ValidMessageText(m) == nil {
			t.Errorf("%q accepted", m)
		}
	}
	if got := Visible("❤️ x️"); got != "❤️ x⟦U+FE0F⟧" {
		t.Fatalf("%q", got)
	}
}

func TestValidSessionID(t *testing.T) {
	good := []string{"a", "ea3e7aadeb7f464b", "A1._-x", strings.Repeat("a", 120)}
	bad := []string{"", "-a", ".a", "_a", "a b", "a/b", "../x", "a?b", "a#b", "a\n", "a‮", "é", strings.Repeat("a", 121), "javascript:x", "a%2f"}
	for _, s := range good {
		if !ValidSessionID(s) {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range bad {
		if ValidSessionID(s) {
			t.Errorf("%q accepted", s)
		}
	}
}

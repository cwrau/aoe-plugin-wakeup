package model

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

func isSelector(r rune) bool { return r == 0xfe0e || r == 0xfe0f }

func emojiBase(r rune) bool {
	return r > 0x7f && (unicode.Is(unicode.So, r) || unicode.Is(unicode.Sk, r))
}

func keycapBase(r rune) bool { return (r >= '0' && r <= '9') || r == '#' || r == '*' }

func hiddenAt(rs []rune, i int) bool {
	r := rs[i]
	switch {
	case r == '\n' || r == '\t' || r == '\r' || r == ' ':
		return false
	case r == utf8.RuneError:
		return true
	case isSelector(r):
		if i == 0 {
			return true
		}
		prev := rs[i-1]
		if emojiBase(prev) {
			return false
		}
		return !(keycapBase(prev) && i+1 < len(rs) && rs[i+1] == 0x20e3)
	case !unicode.IsGraphic(r) || unicode.Is(unicode.Zs, r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r):
		return true
	case unicode.Is(unicode.Variation_Selector, r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r):
		return true
	case r == 0x2800 || r == 0x3164 || r == 0xffa0:
		return true
	}
	return false
}

func ValidMessageText(m string) error {
	if !utf8.ValidString(m) {
		return errors.New("message is not valid UTF-8")
	}
	rs := []rune(m)
	for i, r := range rs {
		if hiddenAt(rs, i) {
			return fmt.Errorf("message contains an invisible, direction-changing or control character (U+%04X); use plain visible text", r)
		}
	}
	return nil
}

func Visible(s string) string {
	var b strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if hiddenAt(rs, i) {
			fmt.Fprintf(&b, "⟦U+%04X⟧", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

var unitName = regexp.MustCompile(`^[A-Za-z0-9_:.\\@][A-Za-z0-9:_.\\@-]*\.(service|target|timer|socket|mount|path|slice|scope|device|swap|automount)$`)

const MaxUnitBytes = 128

func ValidUnit(u string) bool { return len(u) <= MaxUnitBytes && unitName.MatchString(u) }

var sessionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$`)

func ValidSessionID(s string) bool { return sessionID.MatchString(s) }

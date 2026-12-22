package team

import (
	"unicode"
	"unicode/utf8"
)

func validRoleText(value string, maxLength int) bool {
	if utf8.RuneCountInString(value) > maxLength || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	return true
}

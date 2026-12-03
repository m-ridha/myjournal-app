package mcp

import (
	"strconv"
	"unicode/utf8"

	"myjournal-app/internal/core/journal"
)

// CheckUnpairedJSONSurrogates validates UTF-8 and rejects unpaired UTF-16 escape
// sequences (\uD800-\uDFFF) before encoding/json replaces them with U+FFFD.
func CheckUnpairedJSONSurrogates(payload []byte) error {
	if !utf8.Valid(payload) {
		return journal.ErrInvalidText
	}
	for i := 0; i < len(payload); i++ {
		if payload[i] != '\\' {
			continue
		}
		if i+1 >= len(payload) {
			break
		}
		i++
		if payload[i] != 'u' {
			continue
		}
		if i+5 > len(payload) {
			break
		}
		value, err := strconv.ParseUint(string(payload[i+1:i+5]), 16, 16)
		if err != nil {
			continue
		}
		i += 4
		if value >= 0xdc00 && value <= 0xdfff {
			return journal.ErrInvalidText
		}
		if value < 0xd800 || value > 0xdbff {
			continue
		}
		if i+6 >= len(payload) || payload[i+1] != '\\' || payload[i+2] != 'u' {
			return journal.ErrInvalidText
		}
		low, err := strconv.ParseUint(string(payload[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return journal.ErrInvalidText
		}
		i += 6
	}
	return nil
}

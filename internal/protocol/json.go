package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
)

// ValidateUniqueJSONKeys rejects ambiguous field names, including case aliases.
func ValidateUniqueJSONKeys(data []byte) error {
	err := uniqueJSONValue(json.NewDecoder(bytes.NewReader(data)), 0)
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func uniqueJSONValue(d *json.Decoder, depth int) error {
	if depth > 64 {
		return errors.New("JSON nesting limit")
	}
	token, err := d.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok {
				return errors.New("invalid JSON object key")
			}
			name = strings.Map(func(r rune) rune {
				for next := unicode.SimpleFold(r); next > r; next = unicode.SimpleFold(r) {
					r = next
				}
				return unicode.SimpleFold(r)
			}, name)
			if seen[name] {
				return errors.New("duplicate JSON object key")
			}
			seen[name] = true
			if err := uniqueJSONValue(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	case json.Delim('['):
		for d.More() {
			if err := uniqueJSONValue(d, depth+1); err != nil {
				return err
			}
		}
		_, err = d.Token()
	}
	return err
}

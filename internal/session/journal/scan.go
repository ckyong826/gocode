package journal

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
)

const maxRecordBytes = 8 << 20

var errUnterminatedRecord = errors.New("unfinished final journal record")

func scanRecords(reader io.Reader, visit func(Record, int64) error) (int64, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(nil, maxRecordBytes+1)
	scanner.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if newline := bytes.IndexByte(data, '\n'); newline >= 0 {
			return newline + 1, data[:newline], nil
		}
		// A final fragment without a newline may be a torn write.
		if atEOF && len(data) > 0 {
			return 0, nil, errUnterminatedRecord
		}
		return 0, nil, nil
	})
	var offset int64
	line := 1
	for scanner.Scan() {
		data := scanner.Bytes()
		record, err := DecodeRecord(data)
		if err != nil {
			return offset, fmt.Errorf("journal line %d: %w", line, err)
		}
		if err := visit(record, offset); err != nil {
			return offset, fmt.Errorf("journal line %d: %w", line, err)
		}
		offset += int64(len(data) + 1)
		line++
	}
	if err := scanner.Err(); err != nil {
		return offset, fmt.Errorf("journal line %d: %w", line, err)
	}
	return offset, nil
}

package journal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var errAppendUncertain = errors.New("journal append durability uncertain")
var errLogQuota = errors.New("journal log quota exceeded")

type appendFile interface {
	io.Writer
	io.Seeker
	Sync() error
	Truncate(int64) error
}

// appendRecord returns the saved record's starting offset and requires exclusive file access. If it returns
// errAppendUncertain, stop appending until the journal is reopened and checked.
func appendRecord(file appendFile, r Record) (int64, error) {
	return appendRecordBounded(file, r, maxJournalBytes)
}

func appendRecordBounded(file appendFile, r Record, limit int64) (int64, error) {
	if err := ValidateRecord(r); err != nil {
		return 0, err
	}
	// Encode the record as a single line of JSON, followed by a newline.
	line, err := json.Marshal(r)
	if err != nil {
		return 0, fmt.Errorf("encode journal record: %w", err)
	}
	if len(line) > maxRecordBytes {
		return 0, fmt.Errorf("journal record exceeds %d bytes", maxRecordBytes)
	}
	if (r.Kind == KindOutcome || r.Kind == KindTerminal || r.Kind == KindRecovery) && int64(len(line)+1) > outcomeRecordReserve {
		return 0, errors.New("journal outcome or terminal record exceeds reserved space")
	}
	line = append(line, '\n')

	offset, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, fmt.Errorf("seek journal end: %w", err)
	}
	if int64(len(line)) > limit-offset {
		return 0, errLogQuota
	}
	n, err := file.Write(line)
	if err == nil && n != len(line) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = file.Sync()
	}
	if err == nil {
		return offset, nil
	}

	appendErr := fmt.Errorf("save journal record: %w", err)
	repairErr := file.Truncate(offset)
	if repairErr == nil {
		repairErr = file.Sync()
	}
	if repairErr != nil {
		return 0, errors.Join(appendErr, fmt.Errorf("%w: %w", errAppendUncertain, repairErr))
	}
	return 0, appendErr
}

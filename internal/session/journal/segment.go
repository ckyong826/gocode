package journal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const maxSegmentBytes int64 = 32 << 20
const maxSegments = 8

type segment struct {
	file  *os.File
	start int64
}

func segmentPath(base string, number int) string {
	return fmt.Sprintf("%s.part-%03d.jsonl", base, number)
}

// SegmentPaths lists the log files in sequence order. The caller must own the journal
// or be working with an unpublished snapshot.
func SegmentPaths(base string) ([]string, error) {
	base = filepath.Clean(base)
	dir, name := filepath.Dir(base), filepath.Base(base)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	paths := []string{base}
	markers := make(map[string]bool)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), name+".part-") && strings.HasSuffix(entry.Name(), ".jsonl.ref") {
			markers[filepath.Join(dir, strings.TrimSuffix(entry.Name(), ".ref"))] = true
		}
		if strings.HasPrefix(entry.Name(), name+".part-") && strings.HasSuffix(entry.Name(), ".jsonl") {
			paths = append(paths, filepath.Join(dir, entry.Name()))
			if len(paths) > maxSegments {
				return nil, errors.New("too many journal segments")
			}
		}
	}
	slices.Sort(paths[1:])
	for i, path := range paths[1:] {
		if path != segmentPath(base, i+1) {
			return nil, errors.New("journal segments are missing or out of order")
		}
		if markers[path] {
			if !privatePath(path+".ref", false) {
				return nil, errors.New("invalid journal segment reference")
			}
			delete(markers, path)
		} else if info, err := os.Lstat(path); err != nil || info.Size() != 0 || i+2 != len(paths) {
			return nil, errors.New("journal segment has no durable reference")
		}
	}
	if len(markers) != 0 {
		return nil, errors.New("referenced journal segment is missing")
	}
	return paths, nil
}

func (j *Journal) rotateSegment(offset int64) error {
	if len(j.segments) >= maxSegments {
		return errors.New("journal segment quota exceeded")
	}
	path := segmentPath(j.path, len(j.segments))
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := saveSegmentReference(path); err != nil {
		j.blocked = true
		return errors.Join(err, f.Close())
	}
	j.segments = append(j.segments, segment{file: f, start: offset})
	j.file = f
	return nil
}

func saveSegmentReference(path string) error {
	ref, err := os.OpenFile(path+".ref", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err := errors.Join(ref.Sync(), ref.Close()); err != nil {
		return err
	}
	return SyncDirectory(filepath.Dir(path))
}

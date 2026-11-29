package services

import (
	"errors"
	"strconv"
	"strings"
)

// ErrUnsatisfiableRange requests an HTTP 416 response with the complete object size.
var ErrUnsatisfiableRange = errors.New("range not satisfiable")

// ByteRange describes one inclusive HTTP byte range.
type ByteRange struct {
	Start int64
	End   int64
}

// ParseByteRange supports open and suffix ranges without reading or buffering content.
// Multiple ranges may legally be ignored; multipart/byteranges is intentionally not emitted.
func ParseByteRange(header string, size int64) (*ByteRange, error) {
	if header == "" || !strings.HasPrefix(header, "bytes=") {
		return nil, nil
	}
	raw := strings.TrimPrefix(header, "bytes=")
	if strings.Contains(raw, ",") {
		return nil, nil
	}
	first, last, ok := strings.Cut(raw, "-")
	if !ok || size <= 0 {
		return nil, ErrUnsatisfiableRange
	}
	parse := func(value string) (int64, error) {
		if value == "" || strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return 0, ErrUnsatisfiableRange
		}
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0, ErrUnsatisfiableRange
		}
		return n, nil
	}
	if first == "" {
		suffix, err := parse(last)
		if err != nil || suffix <= 0 {
			return nil, ErrUnsatisfiableRange
		}
		return &ByteRange{Start: max(0, size-suffix), End: size - 1}, nil
	}
	start, err := parse(first)
	if err != nil || start >= size {
		return nil, ErrUnsatisfiableRange
	}
	end := size - 1
	if last != "" {
		end, err = parse(last)
		if err != nil || end < start {
			return nil, ErrUnsatisfiableRange
		}
		end = min(end, size-1)
	}
	return &ByteRange{Start: start, End: end}, nil
}

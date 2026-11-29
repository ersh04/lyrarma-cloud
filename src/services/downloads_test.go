package services

import "testing"

func TestParseByteRange(t *testing.T) {
	for _, test := range []struct {
		header           string
		size, start, end int64
		partial, bad     bool
	}{
		{"", 100, 0, 0, false, false}, {"bytes=0-9", 100, 0, 9, true, false}, {"bytes=90-", 100, 90, 99, true, false},
		{"bytes=-10", 100, 90, 99, true, false}, {"bytes=-200", 100, 0, 99, true, false}, {"bytes=0-999", 100, 0, 99, true, false},
		{"bytes=100-", 100, 0, 0, false, true}, {"bytes=2-1", 100, 0, 0, false, true}, {"bytes=-0", 100, 0, 0, false, true},
		{"bytes=0-", 0, 0, 0, false, true}, {"bytes=+1-2", 100, 0, 0, false, true}, {"bytes=0-1,3-4", 100, 0, 0, false, false},
		{"bytes=99999999999999999999999999-", 100, 0, 0, false, true},
	} {
		t.Run(test.header, func(t *testing.T) {
			r, err := ParseByteRange(test.header, test.size)
			if (err != nil) != test.bad || (r != nil) != test.partial {
				t.Fatalf("%+v %v", r, err)
			}
			if r != nil && (r.Start != test.start || r.End != test.end) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

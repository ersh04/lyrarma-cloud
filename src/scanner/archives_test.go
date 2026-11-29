package scanner

import (
	"fmt"
	"strings"
	"testing"
)

func TestArchiveEntryValidation(t *testing.T) {
	for _, test := range []struct {
		name, metadata string
		bad            bool
	}{
		{"folder/file.txt", "", false}, {"../outside", "", true}, {"folder/../../outside", "", true}, {"/tmp/outside", "", true}, {`C:\outside`, "", true},
		{"symlink", "Symbolic Link = /tmp/outside\n", true}, {"hardlink", "Hard Link = ../outside\n", true}, {"unix-link", "Attributes = A_ lrwxrwxrwx\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			listing := fmt.Sprintf("header\n----------\nPath = %s\nSize = 10\nFolder = -\n%s\n", test.name, test.metadata)
			_, err := parseArchiveEntries([]byte(listing))
			if (err != nil) != test.bad {
				t.Fatalf("validation error=%v", err)
			}
		})
	}
	if _, err := parseArchiveEntries([]byte("unrecognized listing")); err == nil {
		t.Fatal("unknown archive format accepted")
	}
	repeated := "----------\n" + strings.Repeat("Path = duplicate\nSize = 1\nFolder = -\n\n", 2)
	if _, err := parseArchiveEntries([]byte(repeated)); err == nil {
		t.Fatal("ambiguous repeated entries accepted")
	}
}

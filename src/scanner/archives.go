package scanner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/lyrarma/cloud-api/src/models"
)

type archiveEntry struct {
	name string
	size int64
}

// parseArchiveEntries rejects traversal and links before asking an external utility to decode.
func parseArchiveEntries(listing []byte) ([]archiveEntry, error) {
	_, body, found := strings.Cut(strings.ReplaceAll(string(listing), "\r\n", "\n"), "----------\n")
	if !found {
		return nil, errArchiveBlocked
	}
	entries := make([]archiveEntry, 0)
	seen := make(map[string]bool)
	for _, block := range strings.Split(body, "\n\n") {
		fields := make(map[string]string)
		for _, line := range strings.Split(block, "\n") {
			key, value, ok := strings.Cut(line, " = ")
			if ok {
				if _, exists := fields[key]; exists {
					return nil, errArchiveBlocked
				}
				fields[key] = value
			}
		}
		name := fields["Path"]
		if name == "" {
			continue
		}
		normalized := strings.ReplaceAll(name, "\\", "/")
		if path.IsAbs(normalized) || strings.Contains(normalized, ":") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return nil, errArchiveBlocked
		}
		for _, component := range strings.Split(normalized, "/") {
			if component == ".." {
				return nil, errArchiveBlocked
			}
		}
		for _, field := range []string{"Symbolic Link", "Hard Link", "Reparse Point"} {
			if value := fields[field]; value != "" && value != "-" {
				return nil, errArchiveBlocked
			}
		}
		if strings.Contains(fields["Attributes"], "l") || strings.HasPrefix(fields["Mode"], "l") {
			return nil, errArchiveBlocked
		}
		if fields["Folder"] == "+" {
			continue
		}
		size, err := strconv.ParseInt(fields["Size"], 10, 64)
		if err != nil || size < 0 || seen[name] {
			return nil, errArchiveBlocked
		}
		seen[name] = true
		entries = append(entries, archiveEntry{name: name, size: size})
	}
	return entries, nil
}

func (s *Service) inspectArchive(ctx context.Context, archivePath string, depth int, budget *archiveBudget) (models.FileStatus, string, error) {
	if depth > s.settings.MaxArchiveDepth() {
		return models.FileBlocked, reasonArchiveLimits, nil
	}
	listing, code, err := runCommand(ctx, s.settings.ArchiveCommand(), "l", "-slt", "--", archivePath)
	if err != nil {
		return models.FileFailed, reasonScannerError, err
	}
	if code != 0 {
		return models.FileBlocked, reasonInvalidFile, nil
	}
	entries, err := parseArchiveEntries(listing)
	if err != nil {
		return models.FileBlocked, reasonInvalidFile, nil
	}
	for _, entry := range entries {
		if budget.files >= s.settings.MaxArchiveFiles() || entry.size > s.settings.MaxArchiveBytes()-budget.bytes {
			return models.FileBlocked, reasonArchiveLimits, nil
		}
		budget.files++
		budget.bytes += entry.size
		status, reason, err := s.inspectArchiveEntry(ctx, archivePath, entry, depth, budget)
		if err != nil || status != models.FileApproved {
			return status, reason, err
		}
	}
	return models.FileApproved, "", nil
}

func (s *Service) inspectArchiveEntry(ctx context.Context, archivePath string, entry archiveEntry, depth int, budget *archiveBudget) (models.FileStatus, string, error) {
	file, err := os.CreateTemp("", "lyrarma-entry-*")
	if err != nil {
		return models.FileFailed, reasonScannerError, err
	}
	defer os.Remove(file.Name())
	if err := s.decodeArchiveEntry(ctx, archivePath, entry, file); err != nil {
		if errors.Is(err, errArchiveBlocked) {
			return models.FileBlocked, reasonInvalidFile, nil
		}
		return models.FileFailed, reasonScannerError, err
	}
	status, _, reason, err := s.inspectPath(ctx, file.Name(), depth, budget)
	return status, reason, err
}

// decodeArchiveEntry streams one member to a server-chosen path, bounded by its declared size.
// No archive-controlled path is ever materialized, and lying sizes terminate the decoder.
func (s *Service) decodeArchiveEntry(parent context.Context, archivePath string, entry archiveEntry, file *os.File) (result error) {
	defer func() {
		if err := file.Close(); result == nil {
			result = err
		}
	}()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	parts := strings.Fields(s.settings.ArchiveCommand())
	if len(parts) == 0 {
		return errors.New("archive utility is not configured")
	}
	args := append(append([]string(nil), parts[1:]...), "x", "-so", "-y", "-spd", "--", archivePath, entry.name)
	command := exec.CommandContext(ctx, parts[0], args...)
	configureProcess(command)
	var stderr limitedBuffer
	command.Stderr = &stderr
	output, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return err
	}
	written, copyErr := io.Copy(file, io.LimitReader(output, safeReadLimit(entry.size)))
	if copyErr != nil || written != entry.size {
		cancel()
	}
	waitErr := command.Wait()
	if copyErr != nil {
		return fmt.Errorf("stage archive member: %w", copyErr)
	}
	if written != entry.size {
		return errArchiveBlocked
	}
	if waitErr != nil {
		return fmt.Errorf("decode archive member: %w", waitErr)
	}
	return file.Sync()
}

package render

import (
	"fmt"
	"path"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
)

const (
	// MaxIncludedFileBytes caps one file returned through includeFiles.
	MaxIncludedFileBytes = 256 << 10 // 256 KiB
	// MaxIncludedTotalBytes caps the sum of all files returned through
	// includeFiles.
	MaxIncludedTotalBytes = 1 << 20 // 1 MiB
)

// FileTooLargeError reports an includeFiles request that exceeds a size cap.
type FileTooLargeError struct{ Msg string }

func (e *FileTooLargeError) Error() string { return e.Msg }

// ValidateIncludePaths checks the includeFiles request field: every entry must
// be an exact, chart-relative, normalised path. Globs, "..", absolute paths,
// backslashes, empty entries and non-canonical spellings ("./a", "a//b",
// trailing slash) are rejected.
func ValidateIncludePaths(paths []string) error {
	for _, p := range paths {
		switch {
		case p == "":
			return fmt.Errorf("includeFiles: empty path")
		case strings.HasPrefix(p, "/"):
			return fmt.Errorf("includeFiles: %q is an absolute path; use a chart-relative path", p)
		case strings.ContainsAny(p, "*?[]{}"):
			return fmt.Errorf("includeFiles: %q contains a glob character; only exact paths are supported", p)
		case strings.Contains(p, `\`):
			return fmt.Errorf("includeFiles: %q contains a backslash; use forward slashes", p)
		case strings.ContainsRune(p, 0):
			return fmt.Errorf("includeFiles: %q contains a NUL byte", p)
		}
		for _, seg := range strings.Split(p, "/") {
			if seg == ".." {
				return fmt.Errorf("includeFiles: %q contains \"..\"", p)
			}
		}
		if path.Clean(p) != p {
			return fmt.Errorf("includeFiles: %q is not a normalised path (want %q)", p, path.Clean(p))
		}
	}
	return nil
}

// ExtractFiles returns, in request order and without duplicates, the requested
// files that exist in ch.Files, and the requested paths that do not. paths
// must already have passed ValidateIncludePaths. It matches helm's
// "miscellaneous" chart files only: Chart.yaml, values.yaml,
// values.schema.json, templates/ and subcharts are not in ch.Files, so they
// are reported missing. A *FileTooLargeError is returned when a single file or
// the total exceeds the caps.
func ExtractFiles(ch *chart.Chart, paths []string) (files []ChartFile, missing []string, err error) {
	byName := make(map[string]*chart.File, len(ch.Files))
	for _, f := range ch.Files {
		byName[f.Name] = f
	}
	seen := make(map[string]bool, len(paths))
	var total int64
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		f, ok := byName[p]
		if !ok {
			missing = append(missing, p)
			continue
		}
		n := int64(len(f.Data))
		if n > MaxIncludedFileBytes {
			return nil, nil, &FileTooLargeError{fmt.Sprintf("includeFiles: %q is %d bytes, over the %d byte per-file limit", p, n, MaxIncludedFileBytes)}
		}
		total += n
		if total > MaxIncludedTotalBytes {
			return nil, nil, &FileTooLargeError{fmt.Sprintf("includeFiles: requested files total over the %d byte limit", MaxIncludedTotalBytes)}
		}
		files = append(files, ChartFile{Path: p, Content: string(f.Data)})
	}
	return files, missing, nil
}

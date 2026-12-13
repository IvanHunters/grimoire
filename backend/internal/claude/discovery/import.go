package discovery

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ImportResult is what ImportTranscript returns to the caller.
type ImportResult struct {
	SessionID string `json:"sessionId"` // UUID of the imported session
	Path      string `json:"path"`      // absolute path of the written JSONL
	Cwd       string `json:"cwd"`       // cwd discovered in the transcript (or "-imported")
	Messages  int    `json:"messages"`  // user+assistant event count
}

// maxImportBytes is a generous safety ceiling on a single imported transcript,
// so a runaway or malicious upload cannot fill the disk. Real grimoire sessions
// reach ~80 MB, so this sits far above any legitimate transcript. When it is
// exceeded the import fails with an HONEST size error, not the misleading
// "not a valid JSONL" the old 32 MB io.LimitReader produced when it truncated a
// genuine transcript mid-line. Overridable in tests.
var maxImportBytes int64 = 512 << 20

// countingReader wraps an io.Reader and tallies how many bytes have been read
// from it. Used to enforce maxImportBytes without buffering the whole stream.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// ImportTranscript copies a JSONL transcript into the claude projects tree so
// grimoire's UI can list it alongside native sessions. The stream is processed
// line by line and copied straight to the destination, so memory stays bounded
// regardless of transcript size (sessions routinely exceed 32 MB). Every
// non-empty line must parse as JSON, which rejects obvious garbage (e.g. an
// HTML page) and genuinely corrupt transcripts. The first event carrying a
// `cwd` field decides which project subdirectory we write into, preserving the
// "this session belongs to project X" association; with no cwd hint we fall
// back to a synthetic "-imported" directory.
//
// suggestedName is intentionally ignored: imports always get a fresh UUID (see
// below). Collisions in the destination directory are avoided by appending
// "-2", "-3" etc to the filename.
func ImportTranscript(reader io.Reader, suggestedName string) (ImportResult, error) {
	root, err := ProjectsRoot()
	if err != nil {
		return ImportResult{}, err
	}

	cr := &countingReader{r: reader}
	scanner := bufio.NewScanner(cr)
	// A single JSONL event can be large (a pasted file, a big tool result);
	// 16 MB per line is a generous sanity bound. The total transcript size is
	// governed separately by maxImportBytes via countingReader.
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	// We must know the source's original sessionId BEFORE writing any line,
	// because every event embeds it and we rewrite it to the fresh UUID on the
	// way out. claude writes the id into the first event, so a small leading
	// window is enough to capture it (and the cwd). We buffer that window, then
	// stream the remainder straight through.
	const headWindow = 50

	var (
		head       []string // buffered leading lines (blank lines included)
		cwd        string
		originalID string
		msgCount   int
		nonEmpty   int
		validJSON  bool
		lineNo     int
	)

	// consume validates one line as JSON and extracts the fields we track. It
	// also enforces the size ceiling: the check sits before the line is used so
	// an over-limit stream always yields the honest size error, never a
	// JSON-validity error from a truncated tail.
	consume := func(raw []byte, capture bool) error {
		lineNo++
		if cr.n > maxImportBytes {
			return fmt.Errorf("transcript exceeds the import size limit (%d bytes)", maxImportBytes)
		}
		if len(strings.TrimSpace(string(raw))) == 0 {
			return nil // blank line: preserved on write, not validated or counted
		}
		var probe struct {
			Type      string `json:"type"`
			Cwd       string `json:"cwd"`
			SessionID string `json:"sessionId"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			return fmt.Errorf("not a valid JSONL transcript (line %d not JSON): %w", lineNo, err)
		}
		validJSON = true
		// cwd and sessionId are captured ONLY from the leading window (capture
		// is true in phase 1, false while streaming). That window is the single
		// source of truth for both the destination directory and the id
		// rewrite, so the directory we write into and the cwd we report can
		// never disagree. claude writes both into the first event, so freezing
		// after the window loses nothing in practice; a transcript that first
		// reveals them only later is consistently treated as having neither
		// (bucketed to "-imported", no id rewrite) rather than landing in
		// "-imported" while reporting a cwd.
		if capture {
			if cwd == "" && probe.Cwd != "" {
				cwd = probe.Cwd
			}
			if originalID == "" && probe.SessionID != "" {
				originalID = probe.SessionID
			}
		}
		if probe.Type == "user" || probe.Type == "assistant" {
			msgCount++
		}
		return nil
	}

	// Phase 1: buffer and validate the leading window.
	brokeEarly := false
	for scanner.Scan() {
		if err := consume(scanner.Bytes(), true); err != nil {
			return ImportResult{}, err
		}
		line := scanner.Text()
		head = append(head, line)
		if strings.TrimSpace(line) != "" {
			nonEmpty++
		}
		if nonEmpty >= headWindow {
			brokeEarly = true
			break
		}
	}
	if !brokeEarly {
		if err := scanner.Err(); err != nil {
			return ImportResult{}, fmt.Errorf("read: %w", err)
		}
	}

	if !validJSON || len(head) == 0 {
		return ImportResult{}, fmt.Errorf("empty or invalid JSONL transcript")
	}
	// When the whole file fit in the window we already know the final message
	// count, so reject a metadata-only transcript before creating any file.
	if !brokeEarly && msgCount == 0 {
		return ImportResult{}, fmt.Errorf("transcript has no user/assistant messages — looks like metadata-only")
	}

	// Always assign a fresh UUID to imports. Reusing the original UUID from the
	// file name caused collisions with native sessions (re-import overwrote the
	// live worker's transcript) and made re-imports indistinguishable from the
	// original. The fresh UUID is also why we rewrite every in-line `sessionId`
	// reference below, so each event matches the new file name.
	sessionID := genUUID()
	_ = suggestedName // intentionally ignored — fresh UUID always

	// Pick destination directory. Sanitized-cwd matches what native claude
	// uses, so the imported transcript shows up under the right project in our
	// listing. No cwd → "-imported" bucket.
	subdir := "-imported"
	if cwd != "" {
		subdir = SanitizeCwd(cwd)
	}
	destDir := filepath.Join(root, subdir)
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return ImportResult{}, fmt.Errorf("mkdir %s: %w", destDir, err)
	}

	// Avoid clobbering existing transcripts. If the chosen name is taken,
	// suffix with -2, -3, … until we find a free slot.
	destPath := uniquePath(destDir, sessionID)

	outFile, err := os.OpenFile(destPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return ImportResult{}, fmt.Errorf("create %s: %w", destPath, err)
	}
	// Success flag pattern: if anything below fails, the partial JSONL and its
	// marker are removed. Without it a flush/read error left a half-written
	// file that listing later surfaced as a broken session.
	success := false
	markerPath := strings.TrimSuffix(destPath, ".jsonl") + ".imported"
	defer func() {
		if !success {
			_ = os.Remove(destPath)
			_ = os.Remove(markerPath)
		}
	}()

	w := bufio.NewWriter(outFile)
	writeLine := func(line string) error {
		out := line
		if originalID != "" && originalID != sessionID {
			out = strings.ReplaceAll(out, originalID, sessionID)
		}
		if _, werr := w.WriteString(out); werr != nil {
			return werr
		}
		_, werr := w.WriteString("\n")
		return werr
	}

	// Write the buffered head.
	for _, line := range head {
		if werr := writeLine(line); werr != nil {
			_ = outFile.Close()
			return ImportResult{}, fmt.Errorf("write: %w", werr)
		}
	}

	// Phase 2: stream the remainder straight through (bounded memory).
	if brokeEarly {
		for scanner.Scan() {
			if err := consume(scanner.Bytes(), false); err != nil {
				_ = outFile.Close()
				return ImportResult{}, err
			}
			if werr := writeLine(scanner.Text()); werr != nil {
				_ = outFile.Close()
				return ImportResult{}, fmt.Errorf("write: %w", werr)
			}
		}
		if err := scanner.Err(); err != nil {
			_ = outFile.Close()
			return ImportResult{}, fmt.Errorf("read: %w", err)
		}
		if msgCount == 0 {
			_ = outFile.Close()
			return ImportResult{}, fmt.Errorf("transcript has no user/assistant messages — looks like metadata-only")
		}
	}

	if err := w.Flush(); err != nil {
		_ = outFile.Close()
		return ImportResult{}, fmt.Errorf("flush: %w", err)
	}
	if err := outFile.Close(); err != nil {
		return ImportResult{}, fmt.Errorf("close: %w", err)
	}

	// Write a sidecar marker so listing can flag this session as "imported"
	// even when the JSONL lives in a normal project dir. Empty file — its
	// existence is the signal. Failing to mark isn't fatal; listing just won't
	// show the badge for this one.
	if f, err := os.OpenFile(markerPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644); err == nil {
		_ = f.Close()
	}
	success = true

	// Derive the final sessionId from the filename — it may have been suffixed
	// for uniqueness.
	finalSessionID := strings.TrimSuffix(filepath.Base(destPath), ".jsonl")
	return ImportResult{
		SessionID: finalSessionID,
		Path:      destPath,
		Cwd:       cwd,
		Messages:  msgCount,
	}, nil
}

// uniquePath returns a path inside destDir for the given base name, suffixing
// with -2, -3, … if the obvious filename is already taken.
func uniquePath(destDir, base string) string {
	candidate := filepath.Join(destDir, base+".jsonl")
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	for i := 2; i < 1000; i++ {
		candidate = filepath.Join(destDir, fmt.Sprintf("%s-%d.jsonl", base, i))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	// Astronomical fallback — caller will get an O_EXCL error and bail.
	return candidate
}

// genUUID returns a v4 UUID (kept private to this package to avoid a
// cross-package dependency on the daemon's genUUID).
func genUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

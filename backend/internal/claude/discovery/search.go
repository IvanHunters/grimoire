package discovery

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// SearchHit is one matching JSONL line found by Search.
type SearchHit struct {
	SessionID   string `json:"sessionId"`
	SessionName string `json:"sessionName"` // ai-title / first prompt, same source as TranscriptViewer header
	SessionDir  string `json:"sessionDir"`  // sanitized cwd dir name
	Cwd         string `json:"cwd"`         // derived from sessionDir (best-effort)
	Snippet     string `json:"snippet"`     // matched line, truncated
	Role        string `json:"role"`        // "user" / "assistant" / event type
	LineNumber  int    `json:"lineNumber"`
	State       string `json:"state"` // active / archived / deleted
}

// Where a search hit's session currently lives. A hit is only resumable
// straight away when it is active; the other two need a restore first.
const (
	SessionStateActive   = "active"
	SessionStateArchived = "archived"
	SessionStateDeleted  = "deleted"
)

// searchTarget is one transcript file to scan plus the metadata a hit
// from it carries, the modification time used to rank it, and the
// {mtime,size} fingerprint the content cache validates against.
type searchTarget struct {
	path         string
	sessionID    string
	sanitizedDir string
	state        string
	mtimeNano    int64
	sizeBytes    int64
}

// scoredHit pairs a hit with its session's mtime so the result cap can
// keep the most recent matches, independent of the display order.
type scoredHit struct {
	hit       SearchHit
	mtimeNano int64
}

// Search scans every JSONL transcript under projectsRoot for `query` and
// returns matching hits. Substring search (case-insensitive), no regex.
// One JSONL line = one potential hit; the function inspects only
// user/assistant message bodies, ignoring metadata events like
// permission-mode or file-history-snapshot which would be noise.
//
// Files are scanned concurrently (a bounded worker pool), newest session
// first. limit caps total hits to avoid returning megabytes when query is
// very common; once the cap is reached the scan stops dispatching new
// files, so a capped search keeps the most recent matches. Pass 0 for "no
// limit" — caller is responsible for sanity. cwdFilter narrows to one cwd
// (matched against the sanitized dir name); pass empty for global search.
//
// ctx is respected — a cancelled request aborts every worker cleanly,
// mid-file.
func Search(ctx context.Context, query, cwdFilter string, limit int) ([]SearchHit, error) {
	if query == "" {
		return nil, fmt.Errorf("query required")
	}
	root, err := ProjectsRoot()
	if err != nil {
		return nil, err
	}
	lowerQ := strings.ToLower(query)

	targets, err := gatherTargets(root, cwdFilter)
	if err != nil {
		return nil, err
	}

	// Per-file cap bounds memory on a pathological single file; the real
	// cap is enforced globally after the merge. 0 = unlimited.
	perFile := limit
	scan := func(ctx context.Context, t searchTarget) []SearchHit {
		hits, _ := searchFile(ctx, t.path, t.sessionID, t.sanitizedDir, lowerQ, t.state, perFile)
		return hits
	}
	return finishSearch(ctx, targets, limit, scan), nilOrCtxErr(ctx)
}

// finishSearch ranks the targets newest-first, scans them with the worker
// pool, then applies the recency cap and the stable display order shared
// by every search path (live scan and content cache alike).
func finishSearch(ctx context.Context, targets []searchTarget, limit int, scan func(context.Context, searchTarget) []SearchHit) []SearchHit {
	// Newest session first: an early stop at the cap then keeps the most
	// recent matches, and the scan reaches what the user most likely wants
	// before it walks old archives. Path tiebreak keeps it deterministic.
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].mtimeNano != targets[j].mtimeNano {
			return targets[i].mtimeNano > targets[j].mtimeNano
		}
		return targets[i].path < targets[j].path
	})

	scored := scanTargets(ctx, targets, limit, scan)

	// Workers can race a little past the cap, and the store files finish
	// out of order. Keep the most recent matches when more than `limit`
	// were collected; recency decides who survives, display order below
	// stays stable by session.
	if limit > 0 && len(scored) > limit {
		sort.SliceStable(scored, func(i, j int) bool {
			if scored[i].mtimeNano != scored[j].mtimeNano {
				return scored[i].mtimeNano > scored[j].mtimeNano
			}
			return scored[i].hit.SessionID < scored[j].hit.SessionID
		})
		scored = scored[:limit]
	}

	hits := make([]SearchHit, len(scored))
	for i, s := range scored {
		hits[i] = s.hit
	}
	// Deterministic display order: by sessionId, line within a session,
	// so snippets from one session read in source order.
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].SessionID != hits[j].SessionID {
			return hits[i].SessionID < hits[j].SessionID
		}
		return hits[i].LineNumber < hits[j].LineNumber
	})
	return hits
}

// nilOrCtxErr returns ctx.Err() so a cancelled or timed-out search still
// reports why it stopped, while a normal search returns nil.
func nilOrCtxErr(ctx context.Context) error {
	return ctx.Err()
}

// gatherTargets lists every transcript to scan: the live project dirs
// plus the archive and trash shelves, so a session the user put away
// stays findable. cwdFilter (unsanitized) narrows to one project.
func gatherTargets(root, cwdFilter string) ([]searchTarget, error) {
	var wanted string
	if cwdFilter != "" {
		wanted = SanitizeCwd(cwdFilter)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("readdir %s: %w", root, err)
	}

	var targets []searchTarget
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if wanted != "" && entry.Name() != wanted {
			continue
		}
		subdir := filepath.Join(root, entry.Name())
		files, err := os.ReadDir(subdir)
		if err != nil {
			continue // unreadable dir, skip
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			var mt, sz int64
			if info, err := f.Info(); err == nil {
				mt = info.ModTime().UnixNano()
				sz = info.Size()
			}
			targets = append(targets, searchTarget{
				path:         filepath.Join(subdir, f.Name()),
				sessionID:    strings.TrimSuffix(f.Name(), ".jsonl"),
				sanitizedDir: entry.Name(),
				state:        SessionStateActive,
				mtimeNano:    mt,
				sizeBytes:    sz,
			})
		}
	}

	// Archived and deleted sessions are searched too. A ListStore failure
	// is non-fatal: a missing shelf must not sink a live-session search
	// (the old code ignored this error for the same reason).
	if storeEntries, err := ListStore(""); err == nil {
		for _, e := range storeEntries {
			if cwdFilter != "" && SanitizeCwd(e.Cwd) != SanitizeCwd(cwdFilter) {
				continue
			}
			state := SessionStateArchived
			if e.Kind == StoreTrash {
				state = SessionStateDeleted
			}
			targets = append(targets, searchTarget{
				path:         e.JSONLPath,
				sessionID:    e.SessionID,
				sanitizedDir: SanitizeCwd(e.Cwd),
				state:        state,
				mtimeNano:    e.MovedAt.UnixNano(),
				sizeBytes:    e.SizeBytes,
			})
		}
	}

	return targets, nil
}

// scanTargets runs searchFile over the targets with a bounded worker pool.
// Targets arrive newest-first. When the global cap is reached the feeder
// stops dispatching, but workers finish the file already in hand rather
// than aborting mid-file, so the surviving hits are the most recent ones.
// A cancelled ctx aborts every worker hard (mid-file), which is how a
// client that gives up stops the scan from running to completion.
func scanTargets(ctx context.Context, targets []searchTarget, limit int, scan func(context.Context, searchTarget) []SearchHit) []scoredHit {
	if len(targets) == 0 {
		return nil
	}

	workers := runtime.GOMAXPROCS(0)
	if workers > 12 {
		workers = 12
	}
	if workers > len(targets) {
		workers = len(targets)
	}
	if workers < 1 {
		workers = 1
	}

	jobs := make(chan searchTarget)
	var mu sync.Mutex
	var collected []scoredHit
	var total int64
	stop := make(chan struct{})
	var stopOnce sync.Once
	signalStop := func() { stopOnce.Do(func() { close(stop) }) }

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for tgt := range jobs {
				// Client gave up on the whole request: abort now.
				if ctx.Err() != nil {
					return
				}
				fileHits := scan(ctx, tgt)
				if len(fileHits) == 0 {
					continue
				}
				mu.Lock()
				for _, h := range fileHits {
					collected = append(collected, scoredHit{hit: h, mtimeNano: tgt.mtimeNano})
				}
				mu.Unlock()
				if limit > 0 && atomic.AddInt64(&total, int64(len(fileHits))) >= int64(limit) {
					signalStop()
				}
			}
		}()
	}

	go func() {
		defer close(jobs)
		for _, t := range targets {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case jobs <- t:
			}
		}
	}()

	wg.Wait()
	return collected
}

func searchFile(ctx context.Context, path, sessionID, sanitizedDir, lowerQ, state string, capLeft int) ([]SearchHit, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Lazy session-name lookup: only pay the ReadHeader cost when we
	// actually find a match in this file. Most scanned files have zero
	// hits, so this keeps the common path cheap.
	var sessionName string
	var nameLoaded bool

	// The raw-byte pre-filter is only trustworthy when the query cannot be
	// JSON-escaped away: a query containing '<' '>' '&' or a control char
	// is stored in the raw line as < / & / \uXXXX, so its literal
	// bytes are absent though the decoded text matches. For those queries
	// skip the pre-filter and match every line's decoded text, else the
	// hit is silently lost (e.g. searching for "&&" or "2>&1").
	usePrefilter := prefilterSafe(lowerQ)

	var hits []SearchHit
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		if ctx.Err() != nil {
			return hits, ctx.Err()
		}
		line := scanner.Bytes()
		// Cheap pre-filter: skip event lines that don't contain the query
		// at all (case-insensitive). Avoids the cost of JSON parsing on
		// the 99% of lines that aren't matches.
		if usePrefilter && !containsFold(line, lowerQ) {
			continue
		}
		role, snippet, ok := extractMatchedTextLine(line, lowerQ)
		if !ok {
			continue
		}
		if !nameLoaded {
			// Same source of truth as TranscriptViewer: ReadHeader
			// returns the ai-title (or first-prompt fallback) that
			// TranscriptViewer's header displays. Keeps both views
			// consistent for the same session.
			if hdr, err := ReadHeader(path); err == nil {
				sessionName = hdr.Name
			}
			nameLoaded = true
		}
		hits = append(hits, SearchHit{
			SessionID:   sessionID,
			SessionName: sessionName,
			SessionDir:  sanitizedDir,
			Cwd:         unsanitizeCwd(sanitizedDir),
			Snippet:     snippet,
			Role:        role,
			LineNumber:  lineNum,
			State:       state,
		})
		if capLeft > 0 && len(hits) >= capLeft {
			break
		}
	}
	return hits, scanner.Err()
}

// extractLineText pulls the searchable prose from one user/assistant
// JSONL event. It is the single source of truth for "what text is
// searchable in a line": both the live scan (extractMatchedTextLine) and
// the content cache (ExtractSearchable) go through it, so a cache hit and
// a direct scan can never disagree about what a session contains. Returns
// ok=false for metadata event types and for empty bodies.
func extractLineText(line []byte) (role string, text string, ok bool) {
	var ev struct {
		Type    string          `json:"type"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(line, &ev); err != nil {
		return "", "", false
	}
	switch ev.Type {
	case "user", "assistant":
		// fall through
	default:
		return "", "", false
	}

	text = extractMessageText(ev.Message)
	if text == "" {
		return "", "", false
	}
	return ev.Type, text, true
}

// extractMatchedTextLine pulls the textual content from a user/assistant
// JSONL event and confirms the match is in the text body, not metadata.
// Returns role and the trimmed snippet (max ~200 chars centered around
// match). For event types we don't care about (permission-mode, etc),
// returns ok=false.
func extractMatchedTextLine(line []byte, lowerQ string) (role string, snippet string, ok bool) {
	r, text, ok := extractLineText(line)
	if !ok {
		return "", "", false
	}
	lowerText := strings.ToLower(text)
	idx := strings.Index(lowerText, lowerQ)
	if idx < 0 {
		return "", "", false
	}
	return r, snippetAround(text, idx, len(lowerQ), 200), true
}

// extractMessageText handles both user-string and assistant-array
// content shapes, returning a flat string for matching/snippeting.
func extractMessageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	// Try string content (user message form).
	var withStr struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &withStr); err == nil && withStr.Content != "" {
		return withStr.Content
	}
	// Try array of blocks (assistant, or user-with-tool-result).
	var withArr struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &withArr); err == nil {
		var parts []string
		for _, b := range withArr.Content {
			// Only actual conversation prose is searchable. tool_result
			// blocks carry dumped tool/file output (note listings, the
			// MEMORY.md auto-memory index, git diffs) that mention terms
			// from unrelated notes — indexing them makes every session
			// that touched a shared index match every term in it. That
			// noise is exactly what we must exclude.
			if b.Type == "text" && b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}

// snippetAround returns a window of text centered on a match position.
func snippetAround(text string, matchStart, matchLen, window int) string {
	if window <= 0 || len(text) <= window {
		return strings.TrimSpace(text)
	}
	half := (window - matchLen) / 2
	if half < 0 {
		half = 0
	}
	start := matchStart - half
	if start < 0 {
		start = 0
	}
	end := start + window
	if end > len(text) {
		end = len(text)
		start = end - window
		if start < 0 {
			start = 0
		}
	}
	out := text[start:end]
	if start > 0 {
		out = "…" + out
	}
	if end < len(text) {
		out = out + "…"
	}
	return strings.TrimSpace(out)
}

// prefilterSafe reports whether the raw-byte pre-filter can be trusted
// for this (already lowercased) query. It cannot when the query holds a
// character whose JSON encoding keeps no literal byte: '<' '>' '&' become
// < > &, and a control char (< 0x20) becomes \uXXXX or a
// short escape, so the byte is absent from the raw line though present in
// the decoded text. '"' and '\\' stay safe: their escapes (\" \\) still
// contain the literal byte. Non-ASCII is written literally by the writer,
// so it stays safe too.
func prefilterSafe(q string) bool {
	for i := 0; i < len(q); i++ {
		if c := q[i]; c < 0x20 || c == '<' || c == '>' || c == '&' {
			return false
		}
	}
	return true
}

// containsFold reports whether b contains needle (case-insensitive).
// Used as a cheap pre-filter before JSON parsing, so it runs on every
// line of every transcript: the common path must not allocate. needle is
// assumed already lowercased (callers pass strings.ToLower of the query).
//
// The pre-filter must never return false for a line the authoritative
// Unicode-aware matcher (strings.ToLower + Index) would accept, or the
// hit is silently lost. A pure-ASCII line is folded with a no-alloc ASCII
// scan. Any line carrying a non-ASCII byte takes the rune-fold path,
// which decodes and lowercases rune by rune the same way strings.ToLower
// would (so U+212A KELVIN SIGN folds to 'k', U+0130 to 'i'), also without
// allocating. An ASCII-only fold would wrongly skip a line whose only
// match is such a rune. A non-ASCII needle (Cyrillic, etc.) takes the
// rune-fold path too.
func containsFold(b []byte, needle string) bool {
	if needle == "" {
		return true
	}
	if isASCII(needle) {
		if found, decided := asciiFoldContains(b, needle); decided {
			return found
		}
	}
	return runeFoldContains(b, needle)
}

// containsFoldString is containsFold for a string haystack (the content
// cache holds prose as strings). Same contract and same no-alloc intent;
// it shares the generic ASCII fast path and mirrors the rune fallback.
func containsFoldString(s, needle string) bool {
	if needle == "" {
		return true
	}
	if isASCII(needle) {
		if found, decided := asciiFoldContains(s, needle); decided {
			return found
		}
	}
	return runeFoldContainsString(s, needle)
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// asciiFoldContains searches b (a string or byte slice) for needle
// (lowercase ASCII), folding ASCII letters, without allocating. decided
// is false as soon as a non-ASCII byte is met: such a byte may be part of
// a rune that lowercases to an ASCII letter, which only the Unicode path
// can judge, so the caller must fall back. A match made entirely of ASCII
// bytes before any non-ASCII byte is still returned exact (found, true).
// The query is short, so the naive scan is fine.
func asciiFoldContains[T ~string | ~[]byte](b T, needle string) (found, decided bool) {
	n := len(needle)
	last := len(b) - n
	c0 := needle[0]
	for i := 0; i < len(b); i++ {
		if b[i] >= utf8.RuneSelf {
			return false, false
		}
		if i <= last && lowerASCII(b[i]) == c0 {
			match := true
			for j := 1; j < n; j++ {
				cj := b[i+j]
				if cj >= utf8.RuneSelf {
					return false, false
				}
				if lowerASCII(cj) != needle[j] {
					match = false
					break
				}
			}
			if match {
				return true, true
			}
		}
	}
	return false, true
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// runeFoldContains reports whether b contains needle, folding each rune
// to lowercase with unicode.ToLower (the same mapping strings.ToLower
// applies), without allocating. needle is already lowercased. Match
// attempts start only where the first rune folds to needle's first rune,
// so the scan stays close to linear in practice. Used for any line with
// non-ASCII bytes, where the ASCII fast path cannot decide.
func runeFoldContains(b []byte, needle string) bool {
	first, _ := utf8.DecodeRuneInString(needle)
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if size <= 0 {
			break
		}
		if unicode.ToLower(r) == first && matchFoldAt(b[i:], needle) {
			return true
		}
		i += size
	}
	return false
}

// matchFoldAt reports whether b starts with needle under rune-wise
// lowercase folding. needle is already lowercased.
func matchFoldAt(b []byte, needle string) bool {
	bi, ni := 0, 0
	for ni < len(needle) {
		if bi >= len(b) {
			return false
		}
		rb, szb := utf8.DecodeRune(b[bi:])
		if szb <= 0 {
			return false
		}
		rn, szn := utf8.DecodeRuneInString(needle[ni:])
		if unicode.ToLower(rb) != rn {
			return false
		}
		bi += szb
		ni += szn
	}
	return true
}

// runeFoldContainsString is runeFoldContains for a string haystack, used
// by the content cache. Kept separate from the []byte version because
// rune decoding differs (DecodeRuneInString vs DecodeRune) and neither
// should pay a conversion that allocates.
func runeFoldContainsString(s, needle string) bool {
	first, _ := utf8.DecodeRuneInString(needle)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if size <= 0 {
			break
		}
		if unicode.ToLower(r) == first && matchFoldAtString(s[i:], needle) {
			return true
		}
		i += size
	}
	return false
}

func matchFoldAtString(s, needle string) bool {
	si, ni := 0, 0
	for ni < len(needle) {
		if si >= len(s) {
			return false
		}
		rs, szs := utf8.DecodeRuneInString(s[si:])
		if szs <= 0 {
			return false
		}
		rn, szn := utf8.DecodeRuneInString(needle[ni:])
		if unicode.ToLower(rs) != rn {
			return false
		}
		si += szs
		ni += szn
	}
	return true
}

// unsanitizeCwd is the inverse of SanitizeCwd. Best-effort: we can't
// distinguish an original "-" in the path from a directory separator.
// Returns "/" + dashes-as-slashes which works for typical mac/linux paths.
func unsanitizeCwd(sanitized string) string {
	return strings.ReplaceAll(sanitized, "-", "/")
}

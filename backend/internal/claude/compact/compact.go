// Package compact shrinks a claude JSONL transcript by replacing the
// bulky payload fields on tool_use and tool_result blocks in older
// turns with short stubs, while preserving the dialogue structure
// claude relies on for --resume.
//
// Why this exists: claude's built-in /compact rewrites the entire
// conversation into a lossy LLM-generated summary. References to
// specific files, exact command outputs, and the diff applied are
// replaced with claude's paraphrase, and self-references like "the
// file we edited" lose their anchor when the source turn is gone.
//
// Our approach is deterministic and symmetric:
//
//   - Every user/assistant message stays present (no dropped turns).
//   - tool_use and tool_result blocks stay paired by id (the wire
//     protocol stays valid on --resume).
//   - For turns older than a recency window we replace bulky FIELDS
//     within those blocks with sentinel-tagged stubs.
//   - tool_result content (text, image, document) → short stub.
//   - tool_use input fields whose value is a large string
//     (Write.content, Edit.old_string/new_string, MultiEdit.edits)
//     → short stub. Small fields (file_path, command head) stay.
//   - A ledger.md is generated WITH FULL FIDELITY from the original
//     transcript so detail isn't lost — files on disk and git history
//     remain the canonical source of truth.
//
// Stubs carry a sentinel header so a future compact pass can detect
// already-evicted blocks and skip them (no "stub inside stub" growth).
//
// Concurrency: a per-source-path mutex serialises compactions. The
// caller is expected to first stop any live daemon worker writing to
// the JSONL (otherwise we'd race their append against our rename).
package compact

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// EvictedMarker is the sentinel string we embed at the start of every
// stub. Recognising it lets a subsequent compact pass skip blocks we
// already evicted — without this, repeated compacts would re-evict
// stubs and pile sentinel text on top of sentinel text.
const EvictedMarker = "[evicted by grimoire compact"

// StubMarker is the header current versions write. It is deliberately
// terse: the legacy EvictedMarker header ran ~115 bytes and repeated
// tool_use_id, which is already a sibling field, so on small payloads
// the stub came out LARGER than the content it replaced. A session
// with thousands of stubs paid that overhead thousands of times.
//
// EvictedMarker starts with this same "[evicted" prefix, so a single
// isEvictedStub check recognises stubs from both eras.
const StubMarker = "[evicted"

// isEvictedStub reports whether s is a stub this package wrote, in
// either the legacy verbose form or the current compact one.
func isEvictedStub(s string) bool {
	return strings.HasPrefix(s, StubMarker)
}

// stubSizeRe pulls the original payload size out of a stub header,
// matching all three shapes we have written over time:
// "original 270 bytes,", "4000 bytes evicted.", and "[evicted 270B]".
var stubSizeRe = regexp.MustCompile(`(\d+)\s*(?:bytes|B\])`)

// buildStub renders the compact stub header, optionally followed by a
// recall tail on its own line.
func buildStub(originalSize int, tail string) string {
	head := StubMarker + "]"
	if originalSize > 0 {
		head = fmt.Sprintf("%s %dB]", StubMarker, originalSize)
	}
	if tail == "" {
		return head
	}
	return head + "\n" + tail
}

// parseStubOriginalSize recovers the byte count a stub header records,
// so re-compression keeps reporting the true original size. Returns 0
// when the header carries no size.
func parseStubOriginalSize(s string) int {
	head := s
	if i := strings.IndexByte(head, '\n'); i >= 0 {
		head = head[:i]
	}
	m := stubSizeRe.FindStringSubmatch(head)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	return n
}

// recompressStub rewrites an existing stub into the compact form with
// a shorter tail. The second return is false when the rewrite would
// not actually shrink the block — callers must leave it alone then, or
// repeated Compact runs would rewrite and re-archive forever.
func recompressStub(s string, tailBytes int) (string, bool) {
	if !isEvictedStub(s) {
		return s, false
	}
	tail := ""
	if tailBytes > 0 {
		if i := strings.IndexByte(s, '\n'); i >= 0 {
			tail = utf8SafeTail(s[i+1:], tailBytes)
		}
	}
	out := buildStub(parseStubOriginalSize(s), tail)
	if len(out) >= len(s) {
		return s, false
	}
	return out, true
}

// recompressValue applies recompressStub to every string reachable
// inside v (MultiEdit.edits nests them inside an array of objects).
func recompressValue(v any, tailBytes int, changed *bool) any {
	switch x := v.(type) {
	case string:
		if out, did := recompressStub(x, tailBytes); did {
			*changed = true
			return out
		}
		return x
	case []any:
		for i, item := range x {
			x[i] = recompressValue(item, tailBytes, changed)
		}
		return x
	case map[string]any:
		for k, item := range x {
			x[k] = recompressValue(item, tailBytes, changed)
		}
		return x
	default:
		return v
	}
}

// recompressToolResult shrinks an already-evicted tool_result stub.
func recompressToolResult(blk map[string]any, tailBytes int) bool {
	s, ok := blk["content"].(string)
	if !ok {
		return false
	}
	out, did := recompressStub(s, tailBytes)
	if did {
		blk["content"] = out
	}
	return did
}

// recompressToolUseInput shrinks already-evicted stubs inside a
// tool_use input map.
func recompressToolUseInput(blk map[string]any, tailBytes int) bool {
	input, ok := blk["input"].(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for k, v := range input {
		input[k] = recompressValue(v, tailBytes, &changed)
	}
	return changed
}

// Options controls how aggressive the compaction is.
type Options struct {
	// KeepRecentToolResults is the number of most-recent tool_result
	// blocks to leave verbatim. Older ones get bodies evicted. Default 30.
	KeepRecentToolResults int

	// KeepRecentToolUses is the number of most-recent tool_use blocks
	// to leave verbatim. Older Write/Edit/etc. get their big input
	// fields evicted. Default same as KeepRecentToolResults.
	KeepRecentToolUses int

	// MaxStubBytes is the size of the tail we keep INSIDE each stub
	// so claude has some recall of what the original value carried.
	// Default 200 bytes (UTF-8-aligned).
	MaxStubBytes int

	// LargeFieldBytes is the threshold above which a tool_use input
	// field's string value qualifies for eviction. Default 400 — small
	// enough to catch a content/old_string/new_string blob, large
	// enough to leave normal file paths and CLI commands alone.
	LargeFieldBytes int

	// DropToolUseResultMirror, when true, deletes the top-level
	// `toolUseResult` field on each line. claude does not consume it
	// (it's grimoire-side UI metadata) so removing it shrinks the
	// on-disk file without affecting --resume behaviour. Default true.
	DropToolUseResultMirror bool

	// KeepArchives caps how many `<path>.archive.<ts>.jsonl` siblings
	// we keep next to the JSONL. The newest N (by timestamp parsed
	// from the filename) survive; older ones get removed after a
	// successful compact. Default 3. Set to a negative value to skip
	// rotation entirely.
	KeepArchives int

	// DropFileHistorySnapshots removes events of type
	// `file-history-snapshot` entirely. Claude rebuilds these on demand
	// from disk + git history — they are NOT consumed during --resume,
	// just pile up on every Edit/Write. Default true. Frees ~25-30% on
	// long sessions with many edits.
	DropFileHistorySnapshots bool

	// DropMetaSidecar removes lightweight metadata events that grimoire
	// and the daemon write but claude does not consume on --resume:
	// `system`, `mode`, `permission-mode`, `pr-link`, `last-prompt`,
	// `queue-operation`, `worktree-state`. Default true. NOTE: `ai-title`
	// is intentionally kept (it is the session's display name).
	DropMetaSidecar bool

	// DropThinking strips assistant `thinking` blocks from message
	// content. They are claude's internal chain-of-thought scratchpad;
	// removing them does NOT affect --resume because claude
	// regenerates reasoning from the visible conversation. Default
	// true. Frees ~15% on long sessions.
	DropThinking bool

	// RecompressStubs re-processes blocks a PREVIOUS compact already
	// evicted, rewriting their verbose legacy header to the compact
	// form and trimming the retained tail to RestubTailBytes. Without
	// it those blocks are skipped forever, so a session whose tool
	// output is entirely stubbed cannot be shrunk any further even
	// though most of its remaining weight is stub boilerplate.
	//
	// Re-compression ignores the recency window: a block can only be
	// already-evicted if an earlier pass judged it old, and its payload
	// is gone either way. Default false — opt in, since trimming the
	// tail is the one lossy step here.
	RecompressStubs bool

	// RestubTailBytes is the recall tail kept inside a re-compressed
	// stub. Zero drops the tail entirely, which is safe when the
	// ledger sidecar is regenerated in the same pass. Only read when
	// RecompressStubs is set.
	RestubTailBytes int

	// DropUsage removes `message.usage` — per-response token
	// accounting. Claude never sends it back as context, so dropping
	// it shrinks the file without touching the prompt. It is also the
	// only on-disk record of how large the context grew, which is worth
	// keeping for diagnosis, so this defaults to false.
	DropUsage bool

	// KeepRecentAttachments leaves the last N attachment events alone
	// and drops everything older. Attachments are large inline file
	// dumps; old ones were superseded by later reads/edits. Set <=0 to
	// disable (no attachment eviction). Default 40.
	KeepRecentAttachments int

	// KeepRecentImages leaves the last N inline image blocks (pasted
	// screenshots in user/assistant message content, NOT images inside a
	// tool_result — those ride the tool_result path) verbatim and replaces
	// the base64 payload of older ones with a short text stub. Inline
	// images are the single heaviest thing a transcript carries and the
	// usual reason a small-looking session fills the context window, yet
	// nothing else here touches them. Default 4. Set negative to disable.
	KeepRecentImages int
}

// imageEvictMinBytes is the base64 payload size below which an inline image
// is left alone — stubbing a tiny icon would not pay for the churn.
const imageEvictMinBytes = 1024

// DefaultRestubTailBytes is how much of an already-evicted payload a
// re-compressed stub keeps: enough to recognise what the call
// returned, far below the ~115-byte header the legacy stubs carried on
// their own.
const DefaultRestubTailBytes = 40

// DefaultOptions is the setting set behind the user-facing "Compact"
// action, shared by the HTTP endpoint and the compact_my_session MCP
// tool so the two cannot drift apart.
//
// Everything in the drop-* family is content claude does not read back
// on --resume: the tool_use result mirror is ours, file history is
// rebuilt from disk, the meta sidecar is grimoire-side, and thinking is
// an internal scratchpad.
//
// DropUsage is deliberately absent: it never reaches the prompt, so
// dropping it buys file size only, and it is the sole on-disk record
// of how far the context grew.
func DefaultOptions() Options {
	return Options{
		DropToolUseResultMirror:  true,
		DropFileHistorySnapshots: true,
		DropMetaSidecar:          true,
		DropThinking:             true,
		RecompressStubs:          true,
		RestubTailBytes:          DefaultRestubTailBytes,
	}
}

func (o *Options) defaults() {
	if o.KeepRecentToolResults <= 0 {
		o.KeepRecentToolResults = 30
	}
	if o.KeepRecentToolUses <= 0 {
		o.KeepRecentToolUses = o.KeepRecentToolResults
	}
	if o.MaxStubBytes <= 0 {
		o.MaxStubBytes = 200
	}
	if o.LargeFieldBytes <= 0 {
		o.LargeFieldBytes = 400
	}
	if o.KeepArchives == 0 {
		o.KeepArchives = 3
	}
	if o.KeepRecentAttachments == 0 {
		o.KeepRecentAttachments = 40
	}
	if o.KeepRecentImages == 0 {
		o.KeepRecentImages = 4
	}
	// Boolean defaults are zero-valued, but the "drop sidecar / drop
	// thinking / drop file-history" set are universally safe, so we
	// flip them on unless caller explicitly opted out via a pointer.
	// Since we use plain bools, we accept the zero default — call sites
	// (api/sessions.go CompactSession) set them explicitly.
}

// metaSidecarTypes are entire event types that grimoire / the daemon
// write but claude does not read back on --resume. Removing them is
// pure shrink with zero context impact.
// ai-title is deliberately NOT here. It is grimoire-side and unread by
// claude on --resume, but it is the session's display name (last ai-title
// wins in discovery.ReadHeader). Dropping it silently renamed every
// compacted session to its first user prompt. It is one tiny line per
// retitle, so keeping it costs almost nothing.
var metaSidecarTypes = map[string]bool{
	"system":          true,
	"mode":            true,
	"permission-mode": true,
	"pr-link":         true,
	"last-prompt":     true,
	"queue-operation": true,
	"worktree-state":  true,
}

// Stats reports what the compact pass did. Surfaced to the caller for
// the Compact button UI.
type Stats struct {
	Lines                       int    `json:"lines"`
	ToolResults                 int    `json:"tool_results"`
	ToolResultsEvicted          int    `json:"tool_results_evicted"`
	ToolUses                    int    `json:"tool_uses"`
	ToolUsesEvicted             int    `json:"tool_uses_evicted"`
	BytesBefore                 int64  `json:"bytes_before"`
	BytesAfter                  int64  `json:"bytes_after"`
	ApproxTokensBefore          int    `json:"approx_tokens_before"`
	ApproxTokensAfter           int    `json:"approx_tokens_after"`
	ArchivePath                 string `json:"archive_path"`
	ArchivesPruned              int    `json:"archives_pruned"`
	LedgerPath                  string `json:"ledger_path,omitempty"`
	AlreadyEvictedSkipped       int    `json:"already_evicted_skipped"`
	FileHistorySnapshotsDropped int    `json:"file_history_snapshots_dropped"`
	MetaSidecarDropped          int    `json:"meta_sidecar_dropped"`
	ThinkingBlocksDropped       int    `json:"thinking_blocks_dropped"`
	AttachmentsDropped          int    `json:"attachments_dropped"`
	ImagesEvicted               int    `json:"images_evicted"`
	StubsRecompressed           int    `json:"stubs_recompressed"`
	UsageBlocksDropped          int    `json:"usage_blocks_dropped"`
	// NoChange is true when compaction evicted/dropped nothing, so the
	// transcript was left untouched (no archive rotated, no rewrite).
	NoChange bool `json:"no_change"`
}

// Result returned by Compact.
type Result struct {
	Stats      Stats
	LedgerText string
}

// pathLocks serialises compaction on the same JSONL path. Holding the
// lock for the *entire* read-modify-write keeps two parallel POSTs from
// racing each other's archives and rename().
var pathLocks sync.Map // map[string]*sync.Mutex

func lockFor(path string) *sync.Mutex {
	if v, ok := pathLocks.Load(path); ok {
		return v.(*sync.Mutex)
	}
	m := &sync.Mutex{}
	actual, _ := pathLocks.LoadOrStore(path, m)
	return actual.(*sync.Mutex)
}

// Compact rewrites the JSONL at sourcePath in place after first copying
// it to <sourcePath>.archive.<RFC3339>.jsonl. The archive is a literal
// byte-for-byte snapshot — restore is just a file move. Any failure
// after the archive step leaves the source untouched.
//
// IMPORTANT: the caller must ensure no other process is appending to
// the file during the call. Run after killing the live daemon worker.
//
// ledgerOut is an optional sink for the generated markdown ledger.
// Pass nil to skip writing externally; Result.LedgerText always
// carries the text regardless.
func Compact(sourcePath string, opts Options, ledgerOut io.Writer) (*Result, error) {
	opts.defaults()

	lk := lockFor(sourcePath)
	lk.Lock()
	defer lk.Unlock()

	info, err := os.Stat(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("stat source: %w", err)
	}
	if info.IsDir() {
		return nil, errors.New("source is a directory")
	}

	lines, err := readLines(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("read lines: %w", err)
	}

	stats := Stats{
		Lines:       len(lines),
		BytesBefore: info.Size(),
	}
	for _, l := range lines {
		stats.ApproxTokensBefore += len(l) / 4
	}

	parsed := make([]map[string]any, len(lines))
	var useRefs, resultRefs []blockRef
	// dropLine[i] == true means we omit this line entirely from output.
	// Used for whole-event drops (file-history-snapshot, sidecar, old
	// attachments). dirty[i] handles in-place content rewrites.
	dropLine := make(map[int]bool)
	// Track attachment lines so we can keep only the last N.
	var attachmentLines []int

	// Pass 1: parse all lines, decide whole-line drops, collect
	// attachment line indices. Don't collect tool_use/tool_result refs
	// yet — they'd go stale after DropThinking reshapes content arrays.
	for i, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			parsed[i] = nil
			continue
		}
		parsed[i] = m

		t, _ := m["type"].(string)
		switch {
		case t == "file-history-snapshot" && opts.DropFileHistorySnapshots:
			dropLine[i] = true
			stats.FileHistorySnapshotsDropped++
			continue
		case metaSidecarTypes[t] && opts.DropMetaSidecar:
			dropLine[i] = true
			stats.MetaSidecarDropped++
			continue
		case t == "attachment" && opts.KeepRecentAttachments > 0:
			// Defer the decision: we drop ones older than the last
			// KeepRecentAttachments after we've seen them all.
			attachmentLines = append(attachmentLines, i)
		}
	}

	// Attachment retention: drop everything older than the last N.
	if opts.KeepRecentAttachments > 0 && len(attachmentLines) > opts.KeepRecentAttachments {
		cutoff := len(attachmentLines) - opts.KeepRecentAttachments
		for _, idx := range attachmentLines[:cutoff] {
			if !dropLine[idx] {
				dropLine[idx] = true
				stats.AttachmentsDropped++
			}
		}
	}

	// Build the ledger BEFORE eviction so it sees real payloads.
	// Built from current `parsed[]` — thinking blocks are still present
	// so the ledger captures reasoning narratives.
	ledger := buildLedger(parsed, lines)

	dirty := make(map[int]bool)

	// Pass 2: strip `thinking` blocks from message content arrays.
	// MUST run BEFORE collecting tool_use/tool_result refs — otherwise
	// the refs' .idx positions go stale (content array shrinks after
	// strip) and the eviction loop indexes out of range. Mark line
	// dirty so it re-serialises without thinking.
	if opts.DropThinking {
		for i, m := range parsed {
			if m == nil || dropLine[i] {
				continue
			}
			msg, ok := m["message"].(map[string]any)
			if !ok {
				continue
			}
			rawContent, ok := msg["content"].([]any)
			if !ok {
				continue
			}
			filtered := make([]any, 0, len(rawContent))
			removed := 0
			for _, item := range rawContent {
				blk, ok := item.(map[string]any)
				if !ok {
					filtered = append(filtered, item)
					continue
				}
				if blk["type"] == "thinking" {
					removed++
					continue
				}
				filtered = append(filtered, item)
			}
			if removed > 0 {
				msg["content"] = filtered
				stats.ThinkingBlocksDropped += removed
				dirty[i] = true
			}
		}
	}

	// Pass 2b: drop `message.usage`. It is response-side accounting the
	// API never reads back, so removing it shrinks the file with zero
	// effect on the resumed prompt. Off by default: it is also the only
	// on-disk trace of how large the context grew.
	if opts.DropUsage {
		for i, m := range parsed {
			if m == nil || dropLine[i] {
				continue
			}
			msg, ok := m["message"].(map[string]any)
			if !ok {
				continue
			}
			if _, has := msg["usage"]; has {
				delete(msg, "usage")
				stats.UsageBlocksDropped++
				dirty[i] = true
			}
		}
	}

	// Pass 2c: evict large INLINE images — pasted screenshots that live as
	// `image` blocks directly in message content (images nested inside a
	// tool_result ride the tool_result path instead). Keep the most-recent
	// KeepRecentImages verbatim, replace older base64 payloads with a short
	// text stub. Done in place (image block -> text block at the same
	// index), so the tool-ref positions collected in Pass 3 stay valid.
	if opts.KeepRecentImages >= 0 {
		type imgRef struct{ line, idx, size int }
		var imgRefs []imgRef
		for i, m := range parsed {
			if m == nil || dropLine[i] {
				continue
			}
			for bi, b := range messageContent(m) {
				if b["type"] == "image" {
					if sz := imageDataLen(b); sz > imageEvictMinBytes {
						imgRefs = append(imgRefs, imgRef{line: i, idx: bi, size: sz})
					}
				}
			}
		}
		cutoff := len(imgRefs) - opts.KeepRecentImages
		for k := 0; k < cutoff; k++ {
			ref := imgRefs[k]
			blk := messageContent(parsed[ref.line])[ref.idx]
			for key := range blk {
				delete(blk, key)
			}
			blk["type"] = "text"
			blk["text"] = fmt.Sprintf("%s image %dB]", StubMarker, ref.size)
			stats.ImagesEvicted++
			dirty[ref.line] = true
		}
	}

	// Pass 3: collect tool_use/tool_result refs with FINAL positions
	// (post-thinking-strip). Skip drop'd lines — they won't be written
	// anyway, no point evicting their content.
	for i, m := range parsed {
		if m == nil || dropLine[i] {
			continue
		}
		for bi, b := range messageContent(m) {
			switch b["type"] {
			case "tool_use":
				stats.ToolUses++
				useRefs = append(useRefs, blockRef{
					line: i, idx: bi,
					alreadyEvicted: inputAlreadyEvicted(b),
				})
			case "tool_result":
				stats.ToolResults++
				resultRefs = append(resultRefs, blockRef{
					line: i, idx: bi,
					alreadyEvicted: resultAlreadyEvicted(b),
				})
			}
		}
	}

	// Recency window — apply to non-evicted refs only. Already-evicted
	// blocks don't count as "kept" capacity: we don't want a session
	// with a long history of mostly-stubs to push the last few real
	// payloads out of the keep window.
	useCutoff := computeCutoff(useRefs, opts.KeepRecentToolUses)
	resultCutoff := computeCutoff(resultRefs, opts.KeepRecentToolResults)

	for i, ref := range useRefs {
		if ref.alreadyEvicted {
			stats.AlreadyEvictedSkipped++
			if opts.RecompressStubs {
				blk := messageContent(parsed[ref.line])[ref.idx]
				if recompressToolUseInput(blk, opts.RestubTailBytes) {
					stats.StubsRecompressed++
					dirty[ref.line] = true
				}
			}
			continue
		}
		if i >= useCutoff {
			break
		}
		blk := messageContent(parsed[ref.line])[ref.idx]
		if evictToolUseInput(blk, opts.LargeFieldBytes, opts.MaxStubBytes) {
			stats.ToolUsesEvicted++
			dirty[ref.line] = true
		}
	}

	for i, ref := range resultRefs {
		if ref.alreadyEvicted {
			stats.AlreadyEvictedSkipped++
			if opts.RecompressStubs {
				blk := messageContent(parsed[ref.line])[ref.idx]
				if recompressToolResult(blk, opts.RestubTailBytes) {
					stats.StubsRecompressed++
					dirty[ref.line] = true
				}
			}
			continue
		}
		if i >= resultCutoff {
			break
		}
		blk := messageContent(parsed[ref.line])[ref.idx]
		evictToolResultContent(blk, opts.MaxStubBytes)
		stats.ToolResultsEvicted++
		dirty[ref.line] = true

		if opts.DropToolUseResultMirror {
			if _, ok := parsed[ref.line]["toolUseResult"]; ok {
				delete(parsed[ref.line], "toolUseResult")
				dirty[ref.line] = true
			}
		}
	}

	// Chain repair. Dropping whole events (meta-sidecar, file-history,
	// old attachments) orphans any SURVIVING event whose parentUuid
	// pointed at a dropped one. claude --resume walks the parentUuid
	// chain backward from the last leaf to reconstruct the conversation,
	// so a dangling parentUuid truncates the resumed context — the
	// session "starts fresh" and loses its history. Splice each dropped
	// node out of the chain: re-point every orphaned child at the nearest
	// surviving ancestor (or make it a root if none survive).
	uuidToLine := make(map[string]int, len(parsed))
	parentOf := make([]string, len(lines))
	for i, m := range parsed {
		if m == nil {
			continue
		}
		if u, ok := m["uuid"].(string); ok && u != "" {
			uuidToLine[u] = i
		}
		if p, ok := m["parentUuid"].(string); ok {
			parentOf[i] = p
		}
	}
	// nearestSurvivor walks up from a uuid past dropped nodes to the
	// first non-dropped ancestor's uuid ("" if the chain dead-ends in
	// drops or an unknown ancestor).
	nearestSurvivor := func(u string) string {
		for u != "" {
			li, ok := uuidToLine[u]
			if !ok {
				return ""
			}
			if !dropLine[li] {
				return u
			}
			u = parentOf[li]
		}
		return ""
	}
	for i := range lines {
		if dropLine[i] || parsed[i] == nil {
			continue
		}
		p := parentOf[i]
		if p == "" {
			continue
		}
		li, ok := uuidToLine[p]
		if !ok || !dropLine[li] {
			continue // parent survives (or is external) — nothing to fix
		}
		if survivor := nearestSurvivor(p); survivor != "" {
			parsed[i]["parentUuid"] = survivor
		} else {
			delete(parsed[i], "parentUuid")
		}
		dirty[i] = true
	}

	// Render — drop entire-line removals first, then re-marshal mutated
	// lines, leaving the rest at their original byte representation
	// (no field-order shuffles, no whitespace drift vs archive).
	out := make([]string, 0, len(lines))
	for i, line := range lines {
		if dropLine[i] {
			continue
		}
		if !dirty[i] || parsed[i] == nil {
			out = append(out, line)
			continue
		}
		buf, err := json.Marshal(parsed[i])
		if err != nil {
			out = append(out, line)
			continue
		}
		out = append(out, string(buf))
	}

	// No-op guard: nothing was dropped or rewritten, so `out` is
	// byte-identical to the input. Archiving + rewriting anyway would
	// spam an identical <path>.archive.<ts>.jsonl on every call and
	// misreport a no-op as a successful compaction — exactly what made
	// repeated "Compact" clicks on an already-minimal transcript pile up
	// identical multi-MB archives. Skip all side effects, report NoChange.
	if len(dirty) == 0 && len(dropLine) == 0 {
		stats.BytesAfter = stats.BytesBefore
		stats.ApproxTokensAfter = stats.ApproxTokensBefore
		stats.NoChange = true
		// The ledger is an independent artifact (a summary of all turns),
		// so still emit it even when the transcript needs no rewrite.
		if ledgerOut != nil {
			if _, err := io.WriteString(ledgerOut, ledger); err != nil {
				return nil, fmt.Errorf("write ledger: %w", err)
			}
		}
		return &Result{Stats: stats, LedgerText: ledger}, nil
	}

	// Archive + atomic write. If the atomic write fails, the archive
	// is rolled back so the user doesn't accumulate `*.archive.<ts>.jsonl`
	// sidecars across repeated compact failures (each new attempt
	// would otherwise leave another archive behind).
	archivePath := sourcePath + ".archive." + time.Now().UTC().Format("20060102T150405Z") + ".jsonl"
	if err := copyFile(sourcePath, archivePath); err != nil {
		return nil, fmt.Errorf("archive: %w", err)
	}
	stats.ArchivePath = archivePath

	if err := writeLines(sourcePath, out); err != nil {
		_ = os.Remove(archivePath)
		return nil, fmt.Errorf("write compacted: %w", err)
	}

	if info2, err := os.Stat(sourcePath); err == nil {
		stats.BytesAfter = info2.Size()
	}
	for _, l := range out {
		stats.ApproxTokensAfter += len(l) / 4
	}

	if opts.KeepArchives >= 0 {
		stats.ArchivesPruned = pruneArchives(sourcePath, opts.KeepArchives)
	}

	if ledgerOut != nil {
		if _, err := io.WriteString(ledgerOut, ledger); err != nil {
			return nil, fmt.Errorf("write ledger: %w", err)
		}
	}

	return &Result{Stats: stats, LedgerText: ledger}, nil
}

// blockRef points at one block inside the parsed transcript: the line
// index plus its position within message.content. alreadyEvicted is set
// during the first pass so we can short-circuit a second eviction and
// keep the recency budget for live blocks only.
type blockRef struct {
	line, idx      int
	alreadyEvicted bool
}

func computeCutoff(refs []blockRef, keep int) int {
	// We want to evict refs[0..cutoff). The last `keep` *non-evicted*
	// refs stay verbatim. Iterate from the end backwards, counting only
	// non-evicted refs toward the keep budget — already-evicted ones
	// pass through "for free" and don't consume the budget.
	if len(refs) == 0 {
		return 0
	}
	kept := 0
	for i := len(refs) - 1; i >= 0; i-- {
		if !refs[i].alreadyEvicted {
			kept++
			if kept >= keep {
				return i
			}
		}
	}
	return 0
}

// ─── eviction core ─────────────────────────────────────────────────

// evictToolResultContent rewrites the `content` field of a tool_result
// block. content may be:
//   - a string (legacy / simple form)
//   - an array of {type:"text"|"image"|"document", ...}
//
// Both forms get reduced to a single string stub carrying the
// sentinel, the original size and a sample tail. tool_use_id is NOT
// repeated inside the text — it stays a sibling field on the block.
func evictToolResultContent(blk map[string]any, maxTailBytes int) {
	originalSize, tail := summariseContent(blk["content"], maxTailBytes)

	blk["content"] = buildStub(originalSize, tail)
}

// summariseContent returns (approxOriginalBytes, utf8SafeTail). Handles
// string form, array-of-blocks form, image blocks (base64 source), and
// anything else by falling back to JSON-encoded size.
func summariseContent(v any, maxTailBytes int) (int, string) {
	switch x := v.(type) {
	case string:
		return len(x), utf8SafeTail(x, maxTailBytes)
	case []any:
		var sb strings.Builder
		total := 0
		for _, item := range x {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			switch m["type"] {
			case "text":
				if t, _ := m["text"].(string); t != "" {
					sb.WriteString(t)
					sb.WriteByte('\n')
					total += len(t)
				}
			case "image":
				// Image source.data is base64; count its length, drop
				// the bytes themselves from the tail.
				if src, ok := m["source"].(map[string]any); ok {
					if d, _ := src["data"].(string); d != "" {
						total += len(d)
					}
					if media, _ := src["media_type"].(string); media != "" {
						sb.WriteString("[image ")
						sb.WriteString(media)
						sb.WriteString("]\n")
					}
				}
			case "document":
				if src, ok := m["source"].(map[string]any); ok {
					if d, _ := src["data"].(string); d != "" {
						total += len(d)
					}
					sb.WriteString("[document]\n")
				}
			default:
				buf, _ := json.Marshal(item)
				total += len(buf)
			}
		}
		return total, utf8SafeTail(sb.String(), maxTailBytes)
	default:
		buf, _ := json.Marshal(v)
		return len(buf), utf8SafeTail(string(buf), maxTailBytes)
	}
}

// imageDataLen returns the base64 payload length of an inline `image`
// content block, or 0 when the block carries no source data.
func imageDataLen(blk map[string]any) int {
	src, ok := blk["source"].(map[string]any)
	if !ok {
		return 0
	}
	d, _ := src["data"].(string)
	return len(d)
}

// evictToolUseInput walks the input map and replaces large string
// fields with stubs. Returns true if anything was rewritten. Small
// fields (file_path, command head, single-line args) survive.
func evictToolUseInput(blk map[string]any, threshold, maxTailBytes int) bool {
	input, ok := blk["input"].(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for k, v := range input {
		input[k], _, _ = maybeEvictValue(v, threshold, maxTailBytes, &changed)
	}
	return changed
}

// maybeEvictValue: returns (replacementValue, evicted bool, sizeBytes).
// The evicted field's name is not embedded in the stub: it is already
// the map key the value sits under.
// It handles strings (eviction by size), arrays (recurse — for
// MultiEdit.edits), maps (recurse — defensive), and leaves primitives.
func maybeEvictValue(v any, threshold, maxTailBytes int, changed *bool) (any, bool, int) {
	switch x := v.(type) {
	case string:
		if len(x) > threshold {
			*changed = true
			return buildStub(len(x), utf8SafeTail(x, maxTailBytes)), true, len(x)
		}
		return x, false, len(x)
	case []any:
		total := 0
		for i, item := range x {
			repl, _, sz := maybeEvictValue(item, threshold, maxTailBytes, changed)
			x[i] = repl
			total += sz
		}
		return x, false, total
	case map[string]any:
		total := 0
		for k, item := range x {
			repl, _, sz := maybeEvictValue(item, threshold, maxTailBytes, changed)
			x[k] = repl
			total += sz
		}
		return x, false, total
	default:
		return v, false, 0
	}
}

// resultAlreadyEvicted: a tool_result whose content begins with our
// sentinel string (string form) is already evicted; skip on re-pass.
func resultAlreadyEvicted(blk map[string]any) bool {
	if s, ok := blk["content"].(string); ok {
		return isEvictedStub(s)
	}
	return false
}

// inputAlreadyEvicted: every large string field in the input has been
// replaced with a sentinel-tagged stub. We treat a tool_use as
// "already evicted" when none of its remaining fields exceed the
// threshold (heuristic: nothing more to do).
func inputAlreadyEvicted(blk map[string]any) bool {
	input, ok := blk["input"].(map[string]any)
	if !ok {
		return true // no input to evict
	}
	for _, v := range input {
		if s, ok := v.(string); ok {
			if isEvictedStub(s) {
				continue
			}
			if len(s) > 400 {
				return false
			}
		}
	}
	return true
}

// utf8SafeTail returns the last n bytes of s aligned to a rune
// boundary. If the truncation point lands in the middle of a multi-
// byte sequence we advance forward until utf8.RuneStart so the result
// is always valid UTF-8.
func utf8SafeTail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}

// ─── ledger ───────────────────────────────────────────────────────────

type ledgerEntry struct {
	ts       string
	kind     string
	tool     string
	target   string
	detail   string
	tailLine int
}

type turnEntry struct {
	ts   string
	role string
	text string
	line int
}

func buildLedger(parsed []map[string]any, rawLines []string) string {
	var entries []ledgerEntry
	var turns []turnEntry

	type useRef struct{ ts, name, target string }
	uses := make(map[string]useRef)
	// entryIdxByID maps a tool_use's id directly to its index in
	// entries[]. Replaces the previous O(n) backward scan that matched
	// by (name, target, ts) tuple — that was both O(n×m) overall AND
	// occasionally wrong when two different tool_use calls shared the
	// same name/target/ts (e.g. parallel Read of the same file). The
	// id is unique per call, so this is both faster and correct.
	entryIdxByID := make(map[string]int)

	for i, m := range parsed {
		if m == nil {
			continue
		}
		ts, _ := m["timestamp"].(string)
		role, _ := messageRole(m)

		var turnText strings.Builder
		for _, b := range messageContent(m) {
			switch b["type"] {
			case "text":
				if t, _ := b["text"].(string); t != "" && !isEvictedStub(t) {
					if turnText.Len() > 0 {
						turnText.WriteString(" ")
					}
					turnText.WriteString(t)
				}
			case "tool_use":
				id, _ := b["id"].(string)
				name, _ := b["name"].(string)
				input, _ := b["input"].(map[string]any)
				target := extractTarget(name, input)
				uses[id] = useRef{ts: ts, name: name, target: target}
				entries = append(entries, ledgerEntry{
					ts: ts, kind: classifyTool(name), tool: name,
					target: target, detail: shortInput(name, input), tailLine: i,
				})
				if id != "" {
					entryIdxByID[id] = len(entries) - 1
				}
			case "tool_result":
				id, _ := b["tool_use_id"].(string)
				if _, ok := uses[id]; !ok {
					continue
				}
				_, tail := summariseContent(b["content"], 240)
				tail = sanitiseTail(tail)
				if idx, ok := entryIdxByID[id]; ok && idx < len(entries) {
					entries[idx].detail = mergeDetail(entries[idx].detail, tail)
				}
			}
		}
		if role != "" && turnText.Len() > 0 {
			turns = append(turns, turnEntry{
				ts: ts, role: role, text: utf8SafeTail(turnText.String(), 600), line: i,
			})
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "# Session ledger\n\n")
	fmt.Fprintf(&sb, "_Generated by grimoire compact %s. %d tool calls and %d turns from %d transcript lines._\n\n",
		time.Now().UTC().Format(time.RFC3339), len(entries), len(turns), len(rawLines))

	if len(turns) > 0 {
		fmt.Fprintf(&sb, "## Conversation turns (%d)\n\n", len(turns))
		for _, t := range turns {
			tsShort := compactTime(t.ts)
			fmt.Fprintf(&sb, "- `%s` **%s**: %s\n", tsShort, t.role, t.text)
		}
		sb.WriteString("\n")
	}

	order := []string{"edit", "write", "read", "bash", "git", "grep", "glob", "other"}
	titles := map[string]string{
		"edit":  "Edits applied",
		"write": "Files written",
		"read":  "Files read",
		"bash":  "Shell commands",
		"git":   "Git operations",
		"grep":  "Searches",
		"glob":  "File pattern matches",
		"other": "Other tool calls",
	}

	groups := map[string][]ledgerEntry{}
	for _, e := range entries {
		groups[e.kind] = append(groups[e.kind], e)
	}
	for _, k := range order {
		es := groups[k]
		if len(es) == 0 {
			continue
		}
		sort.Slice(es, func(i, j int) bool { return es[i].tailLine < es[j].tailLine })
		fmt.Fprintf(&sb, "## %s (%d)\n\n", titles[k], len(es))
		for _, e := range es {
			tsShort := compactTime(e.ts)
			if e.target != "" {
				fmt.Fprintf(&sb, "- `%s` **%s** `%s`", tsShort, e.tool, e.target)
			} else {
				fmt.Fprintf(&sb, "- `%s` **%s**", tsShort, e.tool)
			}
			if e.detail != "" {
				fmt.Fprintf(&sb, ": %s", e.detail)
			}
			sb.WriteString("\n")
		}
		sb.WriteString("\n")
	}

	return sb.String()
}

func compactTime(ts string) string {
	if t, err := time.Parse(time.RFC3339, ts); err == nil {
		return t.Format("15:04:05")
	}
	return ts
}

func messageRole(m map[string]any) (string, bool) {
	msg, ok := m["message"].(map[string]any)
	if !ok {
		return "", false
	}
	r, _ := msg["role"].(string)
	return r, r != ""
}

func messageContent(m map[string]any) []map[string]any {
	msg, ok := m["message"].(map[string]any)
	if !ok {
		return nil
	}
	raw, ok := msg["content"].([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, 0, len(raw))
	for _, b := range raw {
		if bm, ok := b.(map[string]any); ok {
			out = append(out, bm)
		}
	}
	return out
}

func classifyTool(name string) string {
	switch name {
	case "Edit", "MultiEdit", "NotebookEdit":
		return "edit"
	case "Write":
		return "write"
	case "Read", "NotebookRead":
		return "read"
	case "Bash", "BashOutput":
		return "bash"
	case "Grep":
		return "grep"
	case "Glob":
		return "glob"
	}
	if strings.Contains(name, "_git_") || name == "Git" {
		return "git"
	}
	return "other"
}

func extractTarget(name string, input map[string]any) string {
	if input == nil {
		return ""
	}
	for _, k := range []string{"file_path", "path", "filepath", "filename"} {
		if v, ok := input[k].(string); ok && v != "" {
			return v
		}
	}
	if v, ok := input["command"].(string); ok {
		c := strings.TrimSpace(v)
		if nl := strings.IndexByte(c, '\n'); nl >= 0 {
			c = c[:nl]
		}
		if len(c) > 80 {
			c = c[:77] + "..."
		}
		return c
	}
	if v, ok := input["pattern"].(string); ok {
		if len(v) > 60 {
			v = v[:57] + "..."
		}
		return v
	}
	for _, k := range []string{"query", "url", "title", "name", "id"} {
		if v, ok := input[k].(string); ok && v != "" {
			if len(v) > 80 {
				v = v[:77] + "..."
			}
			return v
		}
	}
	return ""
}

func shortInput(name string, input map[string]any) string {
	if input == nil {
		return ""
	}
	switch name {
	case "Edit":
		old, _ := input["old_string"].(string)
		neu, _ := input["new_string"].(string)
		return fmt.Sprintf("%d to %d chars", len(old), len(neu))
	case "Write":
		c, _ := input["content"].(string)
		return fmt.Sprintf("%d bytes", len(c))
	case "Read":
		if off, ok := input["offset"].(float64); ok {
			lim, _ := input["limit"].(float64)
			return fmt.Sprintf("lines %d..%d", int(off), int(off+lim))
		}
	}
	return ""
}

func sanitiseTail(s string) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\n", " | ")
	s = strings.ReplaceAll(s, "`", "ʼ")
	return s
}

func mergeDetail(prev, add string) string {
	if prev == "" {
		return add
	}
	if add == "" {
		return prev
	}
	return prev + " · out: " + add
}

// ─── archive rotation ─────────────────────────────────────────────────

func pruneArchives(sourcePath string, keep int) int {
	dir := filepath.Dir(sourcePath)
	base := filepath.Base(sourcePath)
	prefix := base + ".archive."
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var matches []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".jsonl") {
			matches = append(matches, e.Name())
		}
	}
	// Filenames embed `<TS>` in lexicographic order, so simple sort is
	// equivalent to chronological sort.
	sort.Strings(matches)
	if len(matches) <= keep {
		return 0
	}
	pruned := 0
	for _, name := range matches[:len(matches)-keep] {
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			pruned++
		}
	}
	return pruned
}

// ─── file helpers ─────────────────────────────────────────────────────

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	// Read-only handle: a failed close carries no data loss.
	defer func() { _ = f.Close() }()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 32*1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

// writeLines writes the file atomically via a .tmp + rename pattern.
// On ANY failure (write, flush, close) the orphan .tmp is removed so
// repeated failed compacts don't pile up <jsonl>.tmp siblings on disk.
func writeLines(path string, lines []string) (err error) {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	// Named-return + deferred cleanup: any error path (incl. panic in
	// the loop) leaves the .tmp removed. Rename success clears err so
	// the cleanup is a no-op.
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	w := bufio.NewWriter(f)
	for _, l := range lines {
		if _, err = w.WriteString(l); err != nil {
			_ = f.Close()
			return err
		}
		if err = w.WriteByte('\n'); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err = w.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	err = os.Rename(tmp, path)
	return err
}

// copyFile copies src → dst atomically wrt error handling. On any
// failure path (open, copy, close) the partial destination is removed
// so a failed archive doesn't leave a half-written .archive.<ts>.jsonl
// on disk that would later confuse listing or compaction.
func copyFile(src, dst string) (err error) {
	if err = os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	// Read-only handle: a failed close carries no data loss.
	defer func() { _ = in.Close() }()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	// Named-return ensures close-error is captured, partial dst is
	// removed on any failure.
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(dst)
		}
	}()
	_, err = io.Copy(out, in)
	return err
}

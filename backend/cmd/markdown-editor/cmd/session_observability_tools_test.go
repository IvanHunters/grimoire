package cmd

import (
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/claude/discovery"
)

func TestSessionActivityLabel(t *testing.T) {
	cases := []struct {
		tempo, state, want string
	}{
		{"active", "working", "running"}, // actively emitting wins
		{"active", "blocked", "running"}, // tempo=active beats state=blocked
		{"blocked", "working", "blocked-on-approval"},
		{"idle", "blocked", "blocked-on-approval"},
		{"idle", "done", "done"},
		{"idle", "running", "idle"}, // in-memory-but-quiet
		{"idle", "working", "idle"},
		{"unknown", "failed", "failed"},
		{"idle", "stopped", "stopped"},
		{"", "", "unknown"},
	}
	for _, tc := range cases {
		if got := sessionActivityLabel(tc.tempo, tc.state); got != tc.want {
			t.Errorf("sessionActivityLabel(%q,%q) = %q, want %q", tc.tempo, tc.state, got, tc.want)
		}
	}
}

func TestMatchesSessionStatusFilter(t *testing.T) {
	rec := func(tempo, state string) daemon.Record {
		return daemon.Record{Tempo: tempo, State: state}
	}
	cases := []struct {
		name   string
		rec    daemon.Record
		filter string
		want   bool
	}{
		{"empty filter matches all", rec("active", "working"), "", true},
		{"all matches", rec("idle", "done"), "all", true},
		{"running matches active", rec("active", "working"), "running", true},
		{"running rejects idle", rec("idle", "done"), "running", false},
		{"blocked matches blocked state", rec("idle", "blocked"), "blocked", true},
		{"blocked-on-approval alias", rec("blocked", "working"), "blocked-on-approval", true},
		{"idle matches quiet", rec("idle", "running"), "idle", true},
		{"done matches", rec("idle", "done"), "done", true},
		{"case-insensitive filter", rec("active", "working"), "RUNNING", true},
	}
	for _, tc := range cases {
		if got := matchesSessionStatusFilter(tc.rec, tc.filter); got != tc.want {
			t.Errorf("%s: matchesSessionStatusFilter = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTailMessages(t *testing.T) {
	msgs := []discovery.TranscriptMessage{
		{Text: "m0"}, {Text: "m1"}, {Text: "m2"}, {Text: "m3"},
	}
	got := tailMessages(msgs, 2)
	if len(got) != 2 || got[0].Text != "m2" || got[1].Text != "m3" {
		t.Fatalf("tailMessages(_,2) = %+v, want last two", got)
	}
	if got := tailMessages(msgs, 10); len(got) != 4 {
		t.Fatalf("tailMessages(_,10) = %d msgs, want all 4", len(got))
	}
	if got := tailMessages(msgs, 0); len(got) != 0 {
		t.Fatalf("tailMessages(_,0) = %d msgs, want 0", len(got))
	}
	if got := tailMessages(nil, 3); got != nil && len(got) != 0 {
		t.Fatalf("tailMessages(nil,3) = %+v, want empty", got)
	}
}

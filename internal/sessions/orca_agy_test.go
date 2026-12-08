package sessions

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func orcaConfigAgyRoot(t *testing.T) string {
	t.Helper()
	cfg, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("os.UserConfigDir: %v", err)
	}
	return filepath.Join(cfg, "orca", "agy-sessions")
}

func appendAgyTurn(t *testing.T, transcript string) {
	t.Helper()
	more := `{"step_index":99,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-10-25T10:05:00Z","content":"<USER_REQUEST>\nfollow up in orca\n</USER_REQUEST>"}` + "\n" +
		`{"step_index":100,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-10-25T10:05:02Z","input_tokens":222,"cache_read_tokens":111,"output_tokens":33,"content":"orca reply"}` + "\n"
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(more); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// #9420 (Eason412): Orca v1.4.295+ launches each Antigravity CLI chat with its
// own --app-data-dir under <userConfigDir>/orca/agy-sessions/<hash>. Sessions,
// Usage calls, Memory content, Stats and Found must discover them under the
// agy agent with a distinct orca- prefix and read-only semantics.
func TestOrcaAgySessionsAndCalls(t *testing.T) {
	setup(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	root := orcaConfigAgyRoot(t)
	slot1 := filepath.Join(root, "09cb867ced9a7618dd233a4d6110b71d")
	copyTree(t, "testdata/agy-sessions", slot1)

	// Also verify symlinked slot folders are discovered (dirent.IsFolder).
	slot2Target := filepath.Join(t.TempDir(), "linked-slot")
	copyTree(t, "testdata/agy", slot2Target)
	slot2 := filepath.Join(root, "1d5c3dfcee10f9470a51383339693074")
	if runtime.GOOS != "windows" {
		if err := os.Symlink(slot2Target, slot2); err != nil {
			t.Fatal(err)
		}
	} else {
		copyTree(t, "testdata/agy", slot2)
	}
	Reset()

	ss := List(0)
	if n := count(ss, "agy"); n != 5 {
		t.Fatalf("want 5 agy sessions from Orca slots, got %d: %+v", n, ss)
	}
	for _, id := range []string{
		agyTwoTurns,
		agyRead,
		agyNoRow,
		"2b0e6c1a-1d3e-4f6a-9a51-0f1c2d3e4f5a",
		"8ac63d53-9162-4a29-af29-bda3428931ae",
	} {
		s := findAgyConversation(t, ss, id)
		if !strings.HasPrefix(s.ID, "orca-") || strings.HasPrefix(s.ID, "cindy-") {
			t.Errorf("Orca session %s got wrong prefix: %q", id, s.ID)
		}
		if s.App != "" {
			t.Errorf("Orca session %s got App = %q, want empty (agy)", s.ID, s.App)
		}
		if !s.ReadOnly || s.Resume != "" {
			t.Errorf("Orca session %s is not read-only: readOnly=%v resume=%q", s.ID, s.ReadOnly, s.Resume)
		}
	}

	// Read transcript and verify managed deletion is refused as read-only.
	readSess := findAgyConversation(t, ss, agyRead)
	tr, err := TranscriptOf(readSess)
	if err != nil || len(tr.Parts) == 0 {
		t.Fatalf("TranscriptOf(%s): %+v, %v", readSess.ID, tr.Parts, err)
	}
	ageTree(slot1)
	if m, ok := findManaged(ListAgent("agy"), readSess.ID); !ok || m.Deletable {
		t.Fatalf("managed Orca session = %+v (ok=%v), want Deletable=false", m, ok)
	}
	if _, err := Delete("agy", readSess.ID); err == nil || !strings.Contains(err.Error(), "read only") {
		t.Fatalf("Delete Orca session = %v, want read-only error", err)
	}

	// Usage calls and ContentOf (both with File set and via agyTranscriptOf fallback).
	calls := Calls(time.Time{})
	var orcaCalls []Call
	for _, c := range calls {
		if c.Agent == "agy" {
			orcaCalls = append(orcaCalls, c)
		}
		if c.Agent == "cindy" {
			t.Errorf("Orca agy call misattributed to cindy: %+v", c)
		}
	}
	if len(orcaCalls) == 0 {
		t.Fatalf("no agy calls found from Orca slots; all calls: %+v", calls)
	}
	hasCall := func(convID string) (Call, bool) {
		for _, c := range orcaCalls {
			if agyConversationIDIs(c.Session, convID) {
				return c, true
			}
		}
		return Call{}, false
	}
	for _, id := range []string{agyTwoTurns, agyRead, "8ac63d53-9162-4a29-af29-bda3428931ae", "2b0e6c1a-1d3e-4f6a-9a51-0f1c2d3e4f5a"} {
		c, ok := hasCall(id)
		if !ok {
			t.Fatalf("missing call for Orca conversation %s in %+v", id, orcaCalls)
		}
		if !strings.HasPrefix(c.Session, "orca-") || !strings.HasPrefix(c.Msg, "agy:orca-") {
			t.Errorf("Orca call %s has wrong prefix: session=%q msg=%q", id, c.Session, c.Msg)
		}
		if !CallHasContent(c) {
			t.Errorf("CallHasContent(%+v) = false", c)
		}
		if id == "2b0e6c1a-1d3e-4f6a-9a51-0f1c2d3e4f5a" {
			// agy 1.2.16 fixture records token counts without message content.
			continue
		}
		got, err := ContentOf(c)
		if err != nil || len(got.Input)+len(got.Output) == 0 {
			t.Errorf("ContentOf(%s): %+v, %v", c.Session, got, err)
		}
		cNoFile := c
		cNoFile.File = ""
		if got2, err := ContentOf(cNoFile); err != nil || len(got2.Input)+len(got2.Output) == 0 {
			t.Errorf("ContentOf without File (%s): %+v, %v", c.Session, got2, err)
		}
	}

	// Stats and Found.
	st := StatsFor(0)
	if !slices.ContainsFunc(st.Sessions, func(s Summary) bool { return s.Agent == "agy" && strings.HasPrefix(s.ID, "orca-") }) {
		t.Errorf("StatsFor missing Orca agy sessions: %+v", st.Sessions)
	}
	if found := Found(); !slices.Contains(found, "agy") {
		t.Errorf("Found() = %v, want agy for Orca slots", found)
	}

	// Gate: controlled by Reads("agy"), independent of Reads("cindy").
	readsAllInTests = false
	forgetSettled()
	t.Cleanup(func() { readsAllInTests = true; forgetSettled(); Reset() })

	if err := SetReads(new(bool), map[string]bool{"agy": false, "cindy": true}); err != nil {
		t.Fatal(err)
	}
	if n := count(List(0), "agy"); n != 0 {
		t.Errorf("agy off: listed %d Orca sessions, want 0", n)
	}
	for _, c := range Calls(time.Time{}) {
		if c.Agent == "agy" {
			t.Errorf("agy off: read Orca call %+v", c)
		}
	}

	if err := SetReads(new(bool), map[string]bool{"agy": true, "cindy": false}); err != nil {
		t.Fatal(err)
	}
	if n := count(List(0), "agy"); n != 5 {
		t.Errorf("agy on, cindy off: listed %d Orca sessions, want 5", n)
	}
}

// Orca creates one directory per chat; Dirs() must report the parent
// orca/agy-sessions directory once rather than every slot directory, and omit
// it when no slot holds agy data.
func TestOrcaAgyDirsCollapsed(t *testing.T) {
	setup(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	root := orcaConfigAgyRoot(t)

	// Empty slot (only conversations/, no brain/ or conversation_summaries.db):
	// neither Dirs() nor Found() should advertise Orca yet.
	emptySlot := filepath.Join(root, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err := os.MkdirAll(filepath.Join(emptySlot, "conversations"), 0o755); err != nil {
		t.Fatal(err)
	}
	Reset()
	if slices.ContainsFunc(Dirs(), func(d string) bool { return sameDir(d, root) || sameDir(d, emptySlot) }) {
		t.Fatalf("Dirs() included empty Orca root/slot: %v", Dirs())
	}
	if slices.Contains(Found(), "agy") {
		t.Fatalf("Found() = %v, want no agy for empty Orca slot", Found())
	}

	slot1 := filepath.Join(root, "09cb867ced9a7618dd233a4d6110b71d")
	slot2 := filepath.Join(root, "1d5c3dfcee10f9470a51383339693074")
	copyTree(t, "testdata/agy-sessions", slot1)
	copyTree(t, "testdata/agy", slot2)
	Reset()

	dirs := Dirs()
	rootMatches := 0
	for _, d := range dirs {
		if sameDir(d, root) {
			rootMatches++
		}
		if sameDir(d, slot1) || sameDir(d, slot2) || sameDir(d, emptySlot) {
			t.Errorf("Dirs() leaked individual Orca slot %s: %v", d, dirs)
		}
	}
	if rootMatches != 1 {
		t.Errorf("Dirs() = %v, want parent %s exactly once (got %d)", dirs, root, rootMatches)
	}
}

// Subagent folding happens inside each Orca slot independently: subagents fold
// under their parent in the same slot, and a child whose parent exists only in
// another slot stays separate.
func TestOrcaAgySubagentsScopedToSlot(t *testing.T) {
	setup(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	root := orcaConfigAgyRoot(t)
	slot1 := filepath.Join(root, "09cb867ced9a7618dd233a4d6110b71d")
	slot2 := filepath.Join(root, "1d5c3dfcee10f9470a51383339693074")

	copyTree(t, "testdata/agy-sessions", slot1)
	putAgySubagents(t, slot1)

	// Put a child in slot2 whose parent (agyTwoTurns) only exists in slot1.
	const foreignChild = "3b4c5d6e-7f80-4192-a3b4-c5d6e7f80910"
	copyTree(t, "testdata/agy-sessions", slot2)
	if err := os.RemoveAll(filepath.Join(slot2, "brain", agyTwoTurns)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(slot2, "brain", agyRead)); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(slot2, "brain", agyNoRow)); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(slot2, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM conversation_summaries`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO conversation_summaries (conversation_id, title, last_modified_time, workspace_uris, last_user_input_time, agent_name, parent_conversation_id, nesting_depth) VALUES (?, 'Cross-slot child', '2026-10-25 09:49:50+00:00', '["file:///work/slot2"]', '2026-10-25 09:49:47+00:00', 'explorer', ?, 1)`, foreignChild, agyTwoTurns); err != nil {
		t.Fatal(err)
	}
	db.Close()
	foreignPath := writeCindyAgyConversation(t, slot2, foreignChild, "child in slot2")
	Reset()

	ss := List(0)
	two := findAgyConversation(t, ss, agyTwoTurns)
	if !strings.HasPrefix(two.ID, "orca-") {
		t.Fatalf("slot1 parent ID = %q, want orca- prefix", two.ID)
	}
	if len(two.Subagents) != 2 {
		t.Fatalf("slot1 parent subagents = %+v, want 2 (child + grandchild)", two.Subagents)
	}
	prefix := strings.TrimSuffix(two.ID, agyTwoTurns)
	byID := map[string]Subagent{}
	for _, sa := range two.Subagents {
		byID[sa.ID] = sa
	}
	c, ok := byID[prefix+agyChild]
	if !ok || c.Parent != "" || c.Kind != "explorer" {
		t.Fatalf("slot1 child subagent = %+v (ok=%v)", c, ok)
	}
	g, ok := byID[prefix+agyGrandchild]
	if !ok || g.Parent != prefix+agyChild {
		t.Fatalf("slot1 grandchild subagent = %+v (ok=%v)", g, ok)
	}
	if tr, err := SubagentTranscript(two, prefix+agyChild); err != nil || len(tr.Parts) == 0 {
		t.Fatalf("SubagentTranscript(%s): %+v, %v", prefix+agyChild, tr.Parts, err)
	}

	// slot2's child must NOT fold into slot1's parent.
	fc, ok := sessionAtPath(ss, foreignPath)
	if !ok || !strings.HasPrefix(fc.ID, "orca-") || !agyConversationIDIs(fc.ID, foreignChild) {
		t.Fatalf("slot2 child not listed on its own: %+v (ok=%v)", fc, ok)
	}
}

// Orca migrates legacy conversations on demand from ~/.gemini/antigravity-cli
// into an Orca slot using a <id>.db.migrating marker, and both copies can
// coexist if source changed or copy was kept. In-flight migrations must be
// skipped, and coexisting copies must be deduplicated across Sessions and Calls
// keeping the fresher/more complete copy and keeping subagents with their parent.
func TestOrcaAgyMigrationAndDedup(t *testing.T) {
	t.Run("migrating marker skipped", func(t *testing.T) {
		setup(t)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
		ownDir := AgyDir()
		slot := filepath.Join(orcaConfigAgyRoot(t), "2892c44c710b4d49a3a8bc96dd86429a")
		copyTree(t, "testdata/agy-sessions", ownDir)
		copyTree(t, "testdata/agy-sessions", slot)

		// Make slot's copy of agyRead larger, AND mark it migrating: the
		// migrating marker must win and keep AgyDir's intact copy instead.
		slotRead := filepath.Join(slot, "brain", agyRead, ".system_generated", "logs", "transcript_full.jsonl")
		appendAgyTurn(t, slotRead)
		// Add a conversation that exists ONLY in the slot, marked migrating.
		const onlyMigrating = "4d5e6f70-8192-4a0b-b1c2-d3e4f5061728"
		writeCindyAgyConversation(t, slot, onlyMigrating, "partial migrating chat")

		os.MkdirAll(filepath.Join(slot, "conversations"), 0o755)
		markerRead := filepath.Join(slot, "conversations", agyRead+".db.migrating")
		markerOnly := filepath.Join(slot, "conversations", onlyMigrating+".db.migrating")
		if err := os.WriteFile(markerRead, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(markerOnly, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		Reset()

		ss := List(0)
		if n := count(ss, "agy"); n != 3 {
			t.Fatalf("while migrating: want 3 agy sessions, got %d: %+v", n, ss)
		}
		s := findAgyConversation(t, ss, agyRead)
		if s.ID != agyRead {
			t.Fatalf("while migrating: agyRead came from %q, want AgyDir bare ID", s.ID)
		}
		if slices.ContainsFunc(ss, func(x Session) bool { return agyConversationIDIs(x.ID, onlyMigrating) }) {
			t.Fatal("while migrating: listed migrating-only conversation")
		}
		for _, c := range Calls(time.Time{}) {
			if c.Agent == "agy" && (agyConversationIDIs(c.Session, onlyMigrating) || (agyConversationIDIs(c.Session, agyRead) && c.Session != agyRead)) {
				t.Errorf("while migrating: leaked call %+v", c)
			}
		}

		// Commit migration (remove markers): onlyMigrating appears, and
		// agyRead switches to the larger Orca copy, still counted ONCE.
		if err := os.Remove(markerRead); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(markerOnly); err != nil {
			t.Fatal(err)
		}
		Reset()

		ss = List(0)
		if n := count(ss, "agy"); n != 4 {
			t.Fatalf("after commit: want 4 agy sessions, got %d: %+v", n, ss)
		}
		s = findAgyConversation(t, ss, agyRead)
		if !strings.HasPrefix(s.ID, "orca-") || s.Tokens.Input != 3222 {
			t.Fatalf("after commit: agyRead = %+v, want Orca copy with 3222 input tokens", s)
		}
		findAgyConversation(t, ss, onlyMigrating)
	})

	t.Run("dedup prefers fresher copy and keeps equal copy on AgyDir", func(t *testing.T) {
		setup(t)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
		ownDir := AgyDir()
		slot := filepath.Join(orcaConfigAgyRoot(t), "29507a7d983be6f6566cc423a7b79e69")
		copyTree(t, "testdata/agy-sessions", ownDir)
		copyTree(t, "testdata/agy-sessions", slot)

		// Bump mtime of slot's identical agyTwoTurns copy (as fs.cp does):
		// same size + same DB presence must still keep AgyDir's writable copy.
		slotTwo := filepath.Join(slot, "brain", agyTwoTurns, ".system_generated", "logs", "transcript_full.jsonl")
		future := time.Now().Add(time.Hour)
		if err := os.Chtimes(slotTwo, future, future); err != nil {
			t.Fatal(err)
		}

		// Append a turn in Orca for agyRead: Orca's larger copy must win.
		slotRead := filepath.Join(slot, "brain", agyRead, ".system_generated", "logs", "transcript_full.jsonl")
		appendAgyTurn(t, slotRead)

		// Simulate commit removing AgyDir's .db for agyNoRow while leaving its
		// brain/ behind, with slot holding the .db: equal transcript size but
		// slot has the .db so slot must win.
		os.MkdirAll(filepath.Join(slot, "conversations"), 0o755)
		if err := os.WriteFile(filepath.Join(slot, "conversations", agyNoRow+".db"), []byte("SQLite format 3\x00"), 0o600); err != nil {
			t.Fatal(err)
		}
		Reset()

		ss := List(0)
		if n := count(ss, "agy"); n != 3 {
			t.Fatalf("want 3 deduplicated agy sessions, got %d: %+v", n, ss)
		}
		two := findAgyConversation(t, ss, agyTwoTurns)
		if two.ID != agyTwoTurns || two.ReadOnly {
			t.Errorf("unchanged copy agyTwoTurns = %+v, want writable AgyDir copy", two)
		}
		read := findAgyConversation(t, ss, agyRead)
		if !strings.HasPrefix(read.ID, "orca-") || !read.ReadOnly || read.Tokens.Input != 3222 {
			t.Errorf("continued copy agyRead = %+v, want Orca copy with 3222 input tokens", read)
		}
		noRow := findAgyConversation(t, ss, agyNoRow)
		if !strings.HasPrefix(noRow.ID, "orca-") {
			t.Errorf("db-bearing copy agyNoRow = %+v, want Orca copy", noRow)
		}

		// Calls must match the exact same winners with zero double-counting.
		var readCalls, twoCalls, noRowCalls int
		for _, c := range Calls(time.Time{}) {
			if c.Agent != "agy" {
				continue
			}
			switch {
			case agyConversationIDIs(c.Session, agyTwoTurns):
				if c.Session != agyTwoTurns {
					t.Errorf("agyTwoTurns call came from %q, want AgyDir", c.Session)
				}
				twoCalls++
			case agyConversationIDIs(c.Session, agyRead):
				if !strings.HasPrefix(c.Session, "orca-") {
					t.Errorf("agyRead call came from %q, want Orca", c.Session)
				}
				readCalls++
			case agyConversationIDIs(c.Session, agyNoRow):
				if !strings.HasPrefix(c.Session, "orca-") {
					t.Errorf("agyNoRow call came from %q, want Orca", c.Session)
				}
				noRowCalls++
			}
		}
		// agyTwoTurns has 2 model steps; agyRead had 2 + 1 appended = 3; agyNoRow has 2.
		if twoCalls != 2 || readCalls != 3 || noRowCalls != 2 {
			t.Errorf("call counts = (two=%d, read=%d, noRow=%d), want (2, 3, 2)", twoCalls, readCalls, noRowCalls)
		}
	})

	t.Run("subagent stays folded with winning parent", func(t *testing.T) {
		setup(t)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
		ownDir := AgyDir()
		slot := filepath.Join(orcaConfigAgyRoot(t), "3117f7c55f3c85503cea350bcb485296")
		copyTree(t, "testdata/agy-sessions", ownDir)
		putAgySubagents(t, ownDir)
		copyTree(t, ownDir, slot)

		// Parent agyTwoTurns continues in Orca while its finished subagent
		// agyChild stays identical in both stores.
		appendAgyTurn(t, filepath.Join(slot, "brain", agyTwoTurns, ".system_generated", "logs", "transcript_full.jsonl"))
		Reset()

		ss := List(0)
		if n := count(ss, "agy"); n != 4 {
			t.Fatalf("want 4 agy sessions (3 + orphan), got %d: %+v", n, ss)
		}
		for _, s := range ss {
			if s.Agent == "agy" && (agyConversationIDIs(s.ID, agyChild) || agyConversationIDIs(s.ID, agyGrandchild)) {
				t.Fatalf("subagent orphaned during dedup: %+v", s)
			}
		}
		two := findAgyConversation(t, ss, agyTwoTurns)
		if !strings.HasPrefix(two.ID, "orca-") || len(two.Subagents) != 2 {
			t.Fatalf("winning parent = %+v, want Orca session with 2 folded subagents", two)
		}
		childCalls := 0
		for _, c := range Calls(time.Time{}) {
			if c.Agent == "agy" && agyConversationIDIs(c.Session, agyChild) {
				if !strings.HasPrefix(c.Session, "orca-") {
					t.Errorf("subagent call session = %q, want Orca store of winning parent", c.Session)
				}
				childCalls++
			}
		}
		if childCalls != 2 {
			t.Errorf("subagent agyChild calls = %d, want 2 (counted once)", childCalls)
		}
	})

	t.Run("duplicate across two Orca slots keeps fresher slot once", func(t *testing.T) {
		setup(t)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
		root := orcaConfigAgyRoot(t)
		slot1 := filepath.Join(root, "49ac0414a899f9e7e10e1c76ea6b66ee")
		slot2 := filepath.Join(root, "4c3602439879f9b6b9e2e94f0611f210")
		copyTree(t, "testdata/agy-sessions", slot1)
		copyTree(t, "testdata/agy-sessions", slot2)
		appendAgyTurn(t, filepath.Join(slot2, "brain", agyRead, ".system_generated", "logs", "transcript_full.jsonl"))
		Reset()

		ss := List(0)
		if n := count(ss, "agy"); n != 3 {
			t.Fatalf("want 3 deduplicated agy sessions across two Orca slots, got %d: %+v", n, ss)
		}
		read := findAgyConversation(t, ss, agyRead)
		if !strings.HasPrefix(read.Path, slot2+string(filepath.Separator)) || read.Tokens.Input != 3222 {
			t.Fatalf("agyRead = %+v, want larger slot2 copy", read)
		}
		readCalls := 0
		for _, c := range Calls(time.Time{}) {
			if c.Agent == "agy" && agyConversationIDIs(c.Session, agyRead) {
				readCalls++
			}
		}
		if readCalls != 3 {
			t.Errorf("agyRead calls across two slots = %d, want 3 (counted once)", readCalls)
		}
	})
}

// Orca falls back to ~/.gemini/sessions/<32-hex> when userData and ~/.gemini
// sit on different Windows drives. Only 32-hex slot directories holding agy
// data should be read there; unrelated directories must be ignored.
func TestOrcaAgyFallbackGeminiSessions(t *testing.T) {
	setup(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	fallbackRoot := filepath.Join(home, ".gemini", "sessions")
	validSlot := filepath.Join(fallbackRoot, "0123456789abcdef0123456789abcdef")
	copyTree(t, "testdata/agy-sessions", validSlot)

	// Non-hex directory with agy files: must be ignored in ~/.gemini/sessions.
	decoyNonHex := filepath.Join(fallbackRoot, "not-an-orca-slot")
	copyTree(t, "testdata/agy", decoyNonHex)

	// 32-hex directory with unrelated content (no brain/ or summaries db).
	decoyEmpty := filepath.Join(fallbackRoot, "fedcba9876543210fedcba9876543210")
	if err := os.MkdirAll(decoyEmpty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decoyEmpty, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	Reset()

	ss := List(0)
	if n := count(ss, "agy"); n != 3 {
		t.Fatalf("want 3 agy sessions from valid fallback slot only, got %d: %+v", n, ss)
	}
	for _, id := range []string{agyTwoTurns, agyRead, agyNoRow} {
		s := findAgyConversation(t, ss, id)
		if !strings.HasPrefix(s.ID, "orca-") || !s.ReadOnly || s.Resume != "" {
			t.Errorf("fallback session %s = %+v", id, s)
		}
	}
	if slices.ContainsFunc(ss, func(s Session) bool { return agyConversationIDIs(s.ID, "2b0e6c1a-1d3e-4f6a-9a51-0f1c2d3e4f5a") }) {
		t.Fatal("read non-hex decoy directory under ~/.gemini/sessions")
	}
	if !slices.Contains(Found(), "agy") {
		t.Errorf("Found() = %v, want agy for fallback slot", Found())
	}
	dirs := Dirs()
	if !slices.ContainsFunc(dirs, func(d string) bool { return sameDir(d, fallbackRoot) }) {
		t.Errorf("Dirs() = %v, want collapsed fallback root %s", dirs, fallbackRoot)
	}
	if slices.ContainsFunc(dirs, func(d string) bool { return sameDir(d, validSlot) }) {
		t.Errorf("Dirs() leaked individual fallback slot %s: %v", validSlot, dirs)
	}
}

// Deleting an Orca chat slot must evict its conversation_summaries.db entry
// from agySummaries so long-running processes do not leak memory per chat.
func TestOrcaAgySummaryCachePruned(t *testing.T) {
	setup(t)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "config"))
	ownDir := AgyDir()
	copyTree(t, "testdata/agy-sessions", ownDir)
	root := orcaConfigAgyRoot(t)
	slotKeep := filepath.Join(root, "3f2b3cd504c9e8c896f12945002d8624")
	slotDrop := filepath.Join(root, "4176f50b7091d191a3e91781f211320d")
	copyTree(t, "testdata/agy-sessions", slotKeep)
	copyTree(t, "testdata/agy-sessions", slotDrop)
	Reset()

	List(0)
	ownDB := filepath.Join(ownDir, "conversation_summaries.db")
	keepDB := filepath.Join(slotKeep, "conversation_summaries.db")
	dropDB := filepath.Join(slotDrop, "conversation_summaries.db")
	hasCached := func(p string) bool {
		agySummaries.Lock()
		defer agySummaries.Unlock()
		_, ok := agySummaries.read[p]
		return ok
	}
	if !hasCached(ownDB) || !hasCached(keepDB) || !hasCached(dropDB) {
		t.Fatalf("before delete: cached=(own=%v keep=%v drop=%v), want all true", hasCached(ownDB), hasCached(keepDB), hasCached(dropDB))
	}

	if err := os.RemoveAll(slotDrop); err != nil {
		t.Fatal(err)
	}
	List(0)
	if hasCached(dropDB) {
		t.Fatalf("deleted Orca slot %s still cached in agySummaries.read", dropDB)
	}
	if !hasCached(ownDB) || !hasCached(keepDB) {
		t.Fatalf("pruning dropped live summaries: own=%v keep=%v", hasCached(ownDB), hasCached(keepDB))
	}

	// Removing conversation_summaries.db inside a remaining slot also evicts its cache entry.
	if err := os.Remove(keepDB); err != nil {
		t.Fatal(err)
	}
	List(0)
	if hasCached(keepDB) {
		t.Fatalf("deleted summary DB %s still cached in agySummaries.read", keepDB)
	}
}

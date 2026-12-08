package sessions

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/dirent"
)

// Orca (orca.dev, v1.4.295+) launches each Antigravity CLI chat with its own
// --app-data-dir slot: <userData>/agy-sessions/<32-char sha256 hex>, under the
// user's config folder (~/Library/Application Support/orca on macOS,
// %APPDATA%\orca on Windows, $XDG_CONFIG_HOME/orca or ~/.config/orca on
// Linux). When userData and ~/.gemini sit on different drives on Windows so a
// relative --app-data-dir cannot cross volumes, Orca falls back to
// ~/.gemini/sessions/<32-char sha256 hex>. Each slot keeps the same brain/,
// conversations/ and conversation_summaries.db layout as AgyDir.
//
// When Orca resumes a legacy conversation from ~/.gemini/antigravity-cli, it
// copies brain/<id> and conversations/<id>.db into the chat's slot behind a
// conversations/<id>.db.migrating marker and removes the source on commit.
// Conversations with an active .db.migrating marker are skipped, and any
// conversation whose native ID exists in both AgyDir and Orca slots (or across
// slots) is deduplicated to the fresher/more complete copy so Sessions and
// Usage never double-count it (#9420).

type agyStoreKind int

const (
	agyStoreOwn agyStoreKind = iota
	agyStoreOrca
	agyStoreCindy
)

// agyStorePrefix keys an isolated agy store's conversation ids apart from
// agy's own and every other isolated store. The path hash stays the same when
// stores are listed in another order, while Windows' case-insensitive paths
// name one store.
func agyStorePrefix(kind agyStoreKind, dir string) string {
	var tag string
	switch kind {
	case agyStoreOrca:
		tag = "orca"
	case agyStoreCindy:
		tag = "cindy"
	default:
		return ""
	}
	name := filepath.Clean(dir)
	if runtime.GOOS == "windows" {
		name = strings.ToLower(name)
	}
	sum := sha256.Sum256([]byte(name))
	return tag + "-" + hex.EncodeToString(sum[:8]) + "-"
}

type orcaAgyRoot struct {
	dir      string
	hexSlots bool // ~/.gemini/sessions fallback: only 32-hex slot directories
}

// orcaAgyRoots are the parent directories under which Orca stores per-chat agy
// slots.
func orcaAgyRoots() []orcaAgyRoot {
	var out []orcaAgyRoot
	add := func(dir string, hexSlots bool) {
		if dir == "" {
			return
		}
		for _, prev := range out {
			if sameDir(prev.dir, dir) {
				return
			}
		}
		out = append(out, orcaAgyRoot{dir: dir, hexSlots: hexSlots})
	}
	if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
		add(filepath.Join(cfg, "orca", "agy-sessions"), false)
		// On case-sensitive filesystems, also check Orca's productName casing
		// if it exists as a separate folder.
		if runtime.GOOS != "windows" {
			if alt := filepath.Join(cfg, "Orca", "agy-sessions"); dirOK(alt) {
				add(alt, false)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, ".gemini", "sessions"), true)
	}
	return out
}

// isOrcaSlotHash reports whether name is Orca's 32-character lowercase hex
// chat-slot hash (the first 16 bytes of SHA-256).
func isOrcaSlotHash(name string) bool {
	if len(name) != 32 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// agyStoreHasData reports whether dir contains an agy brain folder or summary
// database, filtering out newly initialized or unrelated directories.
func agyStoreHasData(dir string) bool {
	return dirOK(filepath.Join(dir, "brain")) || fileExists(filepath.Join(dir, "conversation_summaries.db"))
}

func orcaAgySlotValid(root orcaAgyRoot, entry os.DirEntry, ownInfo os.FileInfo) (string, bool) {
	if !dirent.IsFolder(root.dir, entry) {
		return "", false
	}
	if root.hexSlots && !isOrcaSlotHash(entry.Name()) {
		return "", false
	}
	slot := filepath.Join(root.dir, entry.Name())
	if !agyStoreHasData(slot) {
		return "", false
	}
	if ownInfo != nil && entry.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		if fi, err := os.Stat(slot); err == nil && os.SameFile(ownInfo, fi) {
			return "", false
		}
	}
	return slot, true
}

func orcaAgySlotsIn(root orcaAgyRoot, ownInfo os.FileInfo) []string {
	entries, err := os.ReadDir(root.dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, entry := range entries {
		if slot, ok := orcaAgySlotValid(root, entry, ownInfo); ok {
			out = append(out, slot)
		}
	}
	return out
}

// orcaAgyRootHasData reports whether root contains at least one valid Orca agy
// slot, stopping at the first match so Dirs and Found stay cheap.
func orcaAgyRootHasData(root orcaAgyRoot, ownInfo os.FileInfo) bool {
	entries, err := os.ReadDir(root.dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if _, ok := orcaAgySlotValid(root, entry, ownInfo); ok {
			return true
		}
	}
	return false
}

// orcaAgyDirs are the per-chat agy data folders Orca keeps conversations in.
func orcaAgyDirs() []string {
	ownInfo, _ := os.Stat(AgyDir())
	var out []string
	for _, root := range orcaAgyRoots() {
		out = append(out, orcaAgySlotsIn(root, ownInfo)...)
	}
	return out
}

// orcaMigratingIDs are the conversation IDs that currently have an in-flight
// Orca migration marker (<dir>/conversations/<id>.db.migrating).
func orcaMigratingIDs(dir string) map[string]bool {
	entries, err := os.ReadDir(filepath.Join(dir, "conversations"))
	if err != nil {
		return nil
	}
	var out map[string]bool
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".db.migrating"); ok && id != "" && !e.IsDir() {
			if out == nil {
				out = map[string]bool{}
			}
			out[id] = true
		}
	}
	return out
}

// dropOrcaMigrating removes conversations in an Orca slot that currently have
// a .db.migrating marker, along with any subagent whose ancestor is migrating.
func dropOrcaMigrating(dir string, fs []file) []file {
	if len(fs) == 0 {
		return fs
	}
	migrating := orcaMigratingIDs(dir)
	if len(migrating) == 0 {
		return fs
	}
	var rows map[string]agySummary
	var rowsLoaded bool
	parentOf := func(f file, id string) string {
		if a := f.m().agy; a != nil {
			return a.Parent
		}
		if !rowsLoaded {
			rows = agySummariesOn(dir, runtime.GOOS)
			rowsLoaded = true
		}
		return rows[id].Parent
	}
	return slices.DeleteFunc(fs, func(f file) bool {
		id := strings.TrimPrefix(f.key, "agy:")
		if migrating[id] {
			return true
		}
		p := parentOf(f, id)
		for n := 0; p != "" && n < 64; n++ {
			if migrating[p] {
				return true
			}
			if !rowsLoaded {
				rows = agySummariesOn(dir, runtime.GOOS)
				rowsLoaded = true
			}
			p = rows[p].Parent
		}
		return false
	})
}

// dedupOrcaAgyFiles resolves duplicate native conversation IDs that coexist in
// AgyDir (store 0) and one or more Orca slots (stores 1..n), or across Orca
// slots. Inputs must still have bare "agy:<id>" keys and unaugmented transcript
// sizes (before agyFold, scopeAgyFile and agyCallStat) so agyFiles and
// agyCallFiles pick the same winning store for every conversation.
func dedupOrcaAgyFiles(ownDir string, own []file, orcaDirs []string, orca [][]file) ([]file, [][]file) {
	if len(orca) == 0 {
		return own, orca
	}
	firstStore := make(map[string]int, len(own))
	var dupIDs map[string]bool
	mark := func(storeIdx int, fs []file) {
		for _, f := range fs {
			id := strings.TrimPrefix(f.key, "agy:")
			if prev, seen := firstStore[id]; seen {
				if prev != storeIdx {
					if dupIDs == nil {
						dupIDs = map[string]bool{}
					}
					dupIDs[id] = true
				}
			} else {
				firstStore[id] = storeIdx
			}
		}
	}
	mark(0, own)
	for i, fs := range orca {
		mark(i+1, fs)
	}
	if len(dupIDs) == 0 {
		return own, orca
	}

	type cand struct {
		store int
		f     file
	}
	cands := make(map[string][]cand, len(dupIDs))
	collect := func(storeIdx int, fs []file) {
		for _, f := range fs {
			id := strings.TrimPrefix(f.key, "agy:")
			if dupIDs[id] {
				cands[id] = append(cands[id], cand{store: storeIdx, f: f})
			}
		}
	}
	collect(0, own)
	for i, fs := range orca {
		collect(i+1, fs)
	}

	strictWinner := make(map[string]int, len(dupIDs))
	tied := map[string][]cand{}
	for id, cs := range cands {
		best := []cand{cs[0]}
		for _, c := range cs[1:] {
			cmp := agyCandCompare(c.f, best[0].f)
			if cmp > 0 {
				best = []cand{c}
			} else if cmp == 0 {
				best = append(best, c)
			}
		}
		if len(best) == 1 {
			strictWinner[id] = best[0].store
		} else {
			tied[id] = best
		}
	}

	winner := make(map[string]int, len(dupIDs))
	for id, w := range strictWinner {
		winner[id] = w
	}

	if len(tied) > 0 {
		dirOf := func(storeIdx int) string {
			if storeIdx == 0 {
				return ownDir
			}
			return orcaDirs[storeIdx-1]
		}
		sumCache := map[int]map[string]agySummary{}
		parentIn := func(storeIdx int, f file, id string) string {
			if a := f.m().agy; a != nil && safeID.MatchString(a.Parent) {
				return a.Parent
			}
			rows, ok := sumCache[storeIdx]
			if !ok {
				rows = agySummariesOn(dirOf(storeIdx), runtime.GOOS)
				sumCache[storeIdx] = rows
			}
			if p := rows[id].Parent; safeID.MatchString(p) {
				return p
			}
			return ""
		}
		// Resolve ancestors against strictWinner and unique-store IDs only, so
		// tie resolution does not depend on map iteration order.
		settledStore := func(id string) (int, bool) {
			if w, ok := strictWinner[id]; ok {
				return w, true
			}
			if !dupIDs[id] {
				if s, ok := firstStore[id]; ok {
					return s, true
				}
			}
			return 0, false
		}
		for id, best := range tied {
			picked := -1
			for _, c := range best {
				p := parentIn(c.store, c.f, id)
				for n := 0; p != "" && n < 64; n++ {
					if s, ok := settledStore(p); ok {
						if slices.ContainsFunc(best, func(x cand) bool { return x.store == s }) {
							picked = s
						}
						break
					}
					p = parentIn(c.store, file{}, p)
				}
				if picked >= 0 {
					break
				}
			}
			if picked < 0 {
				chosen := best[0]
				for _, c := range best[1:] {
					if agyTieBetter(c.store, c.f, chosen.store, chosen.f) {
						chosen = c
					}
				}
				picked = chosen.store
			}
			winner[id] = picked
		}
	}

	filter := func(storeIdx int, fs []file) []file {
		return slices.DeleteFunc(fs, func(f file) bool {
			id := strings.TrimPrefix(f.key, "agy:")
			w, dup := winner[id]
			return dup && w != storeIdx
		})
	}
	own = filter(0, own)
	for i := range orca {
		orca[i] = filter(i+1, orca[i])
	}
	return own, orca
}

// agyCandCompare compares two files for the same native agy conversation ID by
// completeness: a transcript beats a row-only database; between transcripts a
// larger file wins (agy appends JSONL steps) and, on equal size, one whose
// conversations/<id>.db is still present wins because it carries step models
// and timings; between row-only databases newer summary Last then larger size
// wins.
func agyCandCompare(a, b file) int {
	aRow, bRow := agyRowOnly(a.path), agyRowOnly(b.path)
	if aRow != bRow {
		if !aRow {
			return 1
		}
		return -1
	}
	if !aRow {
		if a.size != b.size {
			if a.size > b.size {
				return 1
			}
			return -1
		}
		aDB, bDB := fileExists(agyConversationDB(a.path)), fileExists(agyConversationDB(b.path))
		if aDB != bDB {
			if aDB {
				return 1
			}
			return -1
		}
		return 0
	}
	var aLast, bLast time.Time
	if a.m().agy != nil {
		aLast = a.m().agy.Last
	}
	if b.m().agy != nil {
		bLast = b.m().agy.Last
	}
	if !aLast.Equal(bLast) {
		if aLast.After(bLast) {
			return 1
		}
		return -1
	}
	if a.size != b.size {
		if a.size > b.size {
			return 1
		}
		return -1
	}
	return 0
}

// agyTieBetter breaks a completeness tie between two stores: AgyDir (store 0)
// beats an Orca slot so an unmodified copy keeps the user's writable original;
// between two Orca slots, newer mtime wins, then lower store index.
func agyTieBetter(storeA int, a file, storeB int, b file) bool {
	if storeA == 0 && storeB != 0 {
		return true
	}
	if storeB == 0 && storeA != 0 {
		return false
	}
	if !a.mod.Equal(b.mod) {
		return a.mod.After(b.mod)
	}
	return storeA < storeB
}

// pruneAgySummaries evicts cached conversation_summaries.db rows for deleted
// Orca per-chat slots so agySummaries.read stays bounded as chats come and go.
func pruneAgySummaries(roots []orcaAgyRoot, liveDirs []string) {
	if len(roots) == 0 {
		return
	}
	agySummaries.Lock()
	defer agySummaries.Unlock()
	if len(agySummaries.read) == 0 {
		return
	}
	live := make(map[string]bool, len(liveDirs))
	for _, d := range liveDirs {
		p := filepath.Join(d, "conversation_summaries.db")
		if runtime.GOOS == "windows" {
			p = strings.ToLower(p)
		}
		live[p] = true
	}
	prefixes := make([]string, 0, len(roots))
	for _, r := range roots {
		p := filepath.Clean(r.dir) + string(filepath.Separator)
		if runtime.GOOS == "windows" {
			p = strings.ToLower(p)
		}
		prefixes = append(prefixes, p)
	}
	for path := range agySummaries.read {
		cmp := path
		if runtime.GOOS == "windows" {
			cmp = strings.ToLower(cmp)
		}
		if live[cmp] {
			continue
		}
		for _, pref := range prefixes {
			if strings.HasPrefix(cmp, pref) {
				delete(agySummaries.read, path)
				break
			}
		}
	}
}

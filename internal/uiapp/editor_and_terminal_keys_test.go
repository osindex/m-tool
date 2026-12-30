package uiapp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"mcore/internal/agent"
)

func TestExtraTerminalScrollKeybinds(t *testing.T) {
	binds := extraTerminalKeybinds()
	has := func(mods ui.Modifiers, key ui.Key, act terminal.Action) bool {
		for _, kb := range binds {
			if kb.Mods == mods && kb.Key == key && kb.Action == act && kb.Performable {
				return true
			}
		}
		return false
	}
	if !has(0, ui.KeyPageUp, terminal.ActionScrollPageUp) {
		t.Fatalf("expected performable bare PageUp scroll keybind, got %+v", binds)
	}
	if !has(0, ui.KeyPageDown, terminal.ActionScrollPageDown) {
		t.Fatalf("expected performable bare PageDown scroll keybind, got %+v", binds)
	}
	if !has(ui.Shift, ui.KeyHome, terminal.ActionScrollToTop) || !has(ui.Shift, ui.KeyEnd, terminal.ActionScrollToBottom) {
		t.Fatalf("expected performable Shift+Home/End scroll keybinds, got %+v", binds)
	}
	if !has(ui.Ctrl, ui.KeyHome, terminal.ActionScrollToTop) || !has(ui.Ctrl, ui.KeyEnd, terminal.ActionScrollToBottom) {
		t.Fatalf("expected performable Ctrl+Home/End scroll keybinds, got %+v", binds)
	}
	// Bare Home/End must NOT be bound to scrollback so shell line-editing cursor jumps remain intact.
	for _, kb := range binds {
		if kb.Mods == 0 && (kb.Key == ui.KeyHome || kb.Key == ui.KeyEnd) {
			t.Fatalf("bare Home/End must stay unbound for shell line editing, got %+v", kb)
		}
	}
}

func TestScratchDocumentAndFindReplace(t *testing.T) {
	home := t.TempDir()
	app, err := New(home)
	if err != nil {
		t.Fatalf("uiapp.New: %v", err)
	}
	defer app.Close()

	app.NewScratchDocument()
	st := app.editorState.Peek()
	if st == nil || st.Buffer == nil {
		t.Fatal("expected non-nil editor state after NewScratchDocument")
	}
	if app.selectedFile.Peek() != "" || app.editorScratchName.Peek() != "未命名-1" {
		t.Fatalf("unexpected scratch metadata: file=%q name=%q", app.selectedFile.Peek(), app.editorScratchName.Peek())
	}

	st.Buffer.Set("hello world\nhello mcore\n")
	app.SetScratchLanguage("json")
	if app.editorScratchLang.Peek() != "json" || st.Buffer.Language() == nil {
		t.Fatalf("expected json language applied to scratch buffer")
	}

	// Find & Replace commands should execute cleanly on scratch buffer
	app.OpenEditorFind(false)
	app.OpenEditorFind(true)
	st.Find("hello")
	cnt, _ := st.FindMatches()
	if cnt != 2 {
		t.Fatalf("expected 2 find matches in scratch document, got %d", cnt)
	}

	// Diff shares the live editor buffer so edits in Diff stay synchronized with the editor.
	app.openCurrentFileDiff()
	ds := app.diffState.Peek()
	if ds == nil || ds.New != st.Buffer {
		t.Fatal("expected diffState.New to share the live editor buffer")
	}

	// Single-clicking another file in the workspace tree must NOT rebind selectedFile of an active scratch doc.
	app.treeSelectedFile.Set("/tmp/other.go")
	if app.selectedFile.Peek() != "" {
		t.Fatalf("tree selection leaked into selectedFile: %q", app.selectedFile.Peek())
	}

	// Dirty scratch guard: incoming AI file change & first Ctrl+N must NOT silently discard unsaved scratch text.
	app.activeNav.Set(NavCode)
	app.syncEditorFromAIChange(agent.FileChange{Path: "/tmp/ai.go", RelPath: "ai.go", Before: "", After: "package ai\n"})
	if app.editorState.Peek().Buffer != st.Buffer || app.selectedFile.Peek() != "" {
		t.Fatal("AI file change must not overwrite dirty unsaved scratch buffer")
	}
	app.NewScratchDocument() // 1st press warns and preserves dirty scratch buffer
	if app.editorState.Peek().Buffer != st.Buffer {
		t.Fatal("first NewScratchDocument on dirty scratch buffer should ask for confirmation")
	}

	// Opening another file while a scratch buffer is dirty must require confirmation first.
	otherFile := filepath.Join(home, "other.txt")
	if err := os.WriteFile(otherFile, []byte("disk content"), 0o600); err != nil {
		t.Fatal(err)
	}
	if app.OpenFileInEditor(otherFile) {
		t.Fatal("first OpenFileInEditor on dirty scratch buffer should ask for confirmation")
	}
	if app.editorState.Peek().Buffer != st.Buffer {
		t.Fatal("dirty scratch buffer was discarded on first OpenFileInEditor")
	}

	// Save As finishing AFTER a confirmed switch to a new buffer must NOT rebind or mark the new buffer saved.
	origBuf := st.Buffer
	origVer := origBuf.Version()
	app.NewScratchDocument() // 1st press resets key after open attempt
	app.NewScratchDocument() // 2nd press within 4s confirms discard & creates new scratch buffer
	newBuf := app.editorState.Peek().Buffer
	if newBuf == origBuf {
		t.Fatal("second NewScratchDocument within 4s should create a fresh scratch buffer")
	}
	newBuf.Set("brand new buffer text")
	snapVer := newBuf.Version()
	app.finishSaveAsOnUI(origBuf, origVer, "/tmp/old-saved.txt", []byte("hello world\nhello mcore\n"))
	if app.selectedFile.Peek() != "" || !newBuf.Modified() {
		t.Fatalf("finishSaveAsOnUI corrupted switched buffer: selectedFile=%q modified=%v", app.selectedFile.Peek(), newBuf.Modified())
	}

	// Save As finishing on the SAME buffer after additional edits (newer version) must rebind path without falsely clearing Modified().
	newBuf.Set("edited after snapshot")
	app.finishSaveAsOnUI(newBuf, snapVer, "/tmp/new-saved.txt", []byte("brand new buffer text"))
	if app.selectedFile.Peek() != "/tmp/new-saved.txt" || !newBuf.Modified() {
		t.Fatalf("expected path rebound while keeping Modified=true after post-snapshot edit, file=%q mod=%v", app.selectedFile.Peek(), newBuf.Modified())
	}
	// Ctrl+N on a dirty FILE-BACKED document must also ask for confirmation first.
	app.NewScratchDocument()
	if app.editorState.Peek().Buffer != newBuf {
		t.Fatal("first Ctrl+N on dirty file-backed document must ask for confirmation")
	}
	// When buffer version matches saved snapshot, Modified() becomes false.
	curVer := newBuf.Version()
	app.finishSaveAsOnUI(newBuf, curVer, "/tmp/new-saved.txt", []byte("edited after snapshot"))
	if newBuf.Modified() {
		t.Fatal("expected Modified=false when buffer version matches saved snapshot")
	}
}

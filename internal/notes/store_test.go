package notes

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestNotesStoreCRUDAndLocalImages(t *testing.T) {
	home := t.TempDir()
	st := NewStore(home)

	// Save pasted PNG bytes locally
	fakePNG := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}
	imgPath, err := st.SaveImageBytes(fakePNG)
	if err != nil {
		t.Fatalf("SaveImageBytes: %v", err)
	}
	gotBytes, err := os.ReadFile(imgPath)
	if err != nil || !bytes.Equal(gotBytes, fakePNG) {
		t.Fatalf("saved image mismatch: err=%v", err)
	}

	// Add note with text + image
	n1, list, err := st.Add("记住修复浮窗置顶", []string{imgPath})
	if err != nil || len(list) != 1 {
		t.Fatalf("Add n1: len=%d err=%v", len(list), err)
	}
	n2, list, err := st.Add("第二条想法：CLI 互调", nil)
	if err != nil || len(list) != 2 {
		t.Fatalf("Add n2: len=%d err=%v", len(list), err)
	}

	// Pin n2 -> moves to top
	list, err = st.TogglePin(n2.ID)
	if err != nil || !list[0].Pinned || list[0].ID != n2.ID {
		t.Fatalf("expected pinned n2 first, got %+v err=%v", list, err)
	}

	// Update text
	list, err = st.UpdateText(n2.ID, "第二条想法：已更新")
	if err != nil || list[0].Text != "第二条想法：已更新" {
		t.Fatalf("UpdateText failed: %+v err=%v", list, err)
	}

	// Filter search
	matched := Filter(list, "浮窗")
	if len(matched) != 1 || matched[0].ID != n1.ID {
		t.Fatalf("Filter failed: %+v", matched)
	}

	// Delete n1 -> removes its local image file too
	list, err = st.Delete(n1.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("Delete n1: len=%d err=%v", len(list), err)
	}
	if _, statErr := os.Stat(imgPath); !os.IsNotExist(statErr) {
		t.Fatalf("expected orphaned local image %s deleted, statErr=%v", imgPath, statErr)
	}

	// Import external image file copies into notes/images
	extImg := filepath.Join(t.TempDir(), "shot.png")
	_ = os.WriteFile(extImg, fakePNG, 0o600)
	imported, err := st.ImportImageFile(extImg)
	if err != nil || filepath.Dir(imported) != st.ImagesDir() {
		t.Fatalf("ImportImageFile failed: %q err=%v", imported, err)
	}
}

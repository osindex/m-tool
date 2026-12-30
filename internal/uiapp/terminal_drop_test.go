package uiapp

import (
	"runtime"
	"strings"
	"testing"
)

func TestFormatDroppedPathsForTerminal(t *testing.T) {
	if got := FormatDroppedPathsForTerminal(nil); got != "" {
		t.Fatalf("expected empty for nil paths, got %q", got)
	}
	single := FormatDroppedPathsForTerminal([]string{"E:/work/vless/app/main.go"})
	if single != "E:/work/vless/app/main.go" {
		t.Fatalf("unexpected simple path: %q", single)
	}
	withSpace := FormatDroppedPathsForTerminal([]string{`/tmp/my folder/a.png`, `/tmp/plain.txt`})
	if !strings.Contains(withSpace, "'/tmp/my folder/a.png' /tmp/plain.txt") {
		t.Fatalf("expected quoted spaced path + plain path, got %q", withSpace)
	}
	// Control characters (C0 including lone ^U/^O/^C, DEL, and C1 like 0x9b CSI) must always be stripped.
	crafted := FormatDroppedPathsForTerminal([]string{"/tmp/evil\r\nrm -rf /\x1b[31m.txt", "/tmp/lone\x15cmd\x0f\x03\u009b31m.txt"})
	if strings.ContainsAny(crafted, "\r\n\x1b\x15\x0f\x03") || strings.ContainsRune(crafted, '\u009b') {
		t.Fatalf("control chars leaked into terminal drop payload: %q", crafted)
	}
	// Shell glob/comment metacharacters must be quoted.
	globPath := FormatDroppedPathsForTerminal([]string{"/tmp/report[1]#v2.png"})
	if globPath != "'/tmp/report[1]#v2.png'" {
		t.Fatalf("expected glob/comment chars quoted, got %q", globPath)
	}
	if runtime.GOOS == "windows" {
		quoted := FormatDroppedPathsForTerminal([]string{`C:\Users\o's\demo file.png`})
		if quoted != `'C:\Users\o''s\demo file.png'` {
			t.Fatalf("unexpected windows PowerShell quote: %q", quoted)
		}
		// PowerShell Unicode single-quote synonyms (‘ ’ ‚ ‛) must also be doubled to prevent breakout.
		smart := FormatDroppedPathsForTerminal([]string{"C:\\tmp\\a\u2019;calc;\u2018.txt"})
		if smart != "'C:\\tmp\\a\u2019\u2019;calc;\u2018\u2018.txt'" {
			t.Fatalf("PowerShell Unicode quote not doubled: %q", smart)
		}
	}
}

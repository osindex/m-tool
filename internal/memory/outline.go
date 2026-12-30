package memory

import (
	"fmt"
	"strings"
)

// ParseMarkdownOutline parses ATX Markdown headings (H1-H6) into stable section entries (s0001..sNNNN),
// skipping headings inside fenced code blocks. If no headings exist, emits one s0001 section for the whole body.
func ParseMarkdownOutline(content string) []OutlineSection {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) == 0 {
		return nil
	}

	type headingPos struct {
		lineIdx int
		level   int
		title   string
	}
	var headings []headingPos
	inFence := false
	fenceChar := byte(0)

	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~") {
			ch := trim[0]
			if !inFence {
				inFence = true
				fenceChar = ch
			} else if ch == fenceChar {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trim, "#") {
			lvl := 0
			for lvl < len(trim) && lvl < 6 && trim[lvl] == '#' {
				lvl++
			}
			if lvl > 0 && lvl < len(trim) && (trim[lvl] == ' ' || trim[lvl] == '\t') {
				title := strings.TrimSpace(strings.TrimRight(trim[lvl:], "# "))
				if title != "" {
					headings = append(headings, headingPos{lineIdx: i, level: lvl, title: title})
				}
			}
		}
	}

	if len(headings) == 0 {
		return []OutlineSection{{
			SectionID: "s0001",
			Level:     1,
			Title:     "正文",
			LineStart: 1,
			LineEnd:   len(lines),
			CharCount: len([]rune(norm)),
		}}
	}

	var out []OutlineSection
	seq := 1
	if headings[0].lineIdx > 0 {
		intro := strings.TrimSpace(strings.Join(lines[:headings[0].lineIdx], "\n"))
		if intro != "" {
			out = append(out, OutlineSection{
				SectionID: "s0000",
				Level:     0,
				Title:     "前言",
				LineStart: 1,
				LineEnd:   headings[0].lineIdx,
				CharCount: len([]rune(intro)),
			})
		}
	}
	for idx, h := range headings {
		endIdx := len(lines)
		if idx+1 < len(headings) {
			endIdx = headings[idx+1].lineIdx
		}
		chunk := strings.Join(lines[h.lineIdx:endIdx], "\n")
		out = append(out, OutlineSection{
			SectionID: fmt.Sprintf("s%04d", seq),
			Level:     h.level,
			Title:     h.title,
			LineStart: h.lineIdx + 1,
			LineEnd:   endIdx,
			CharCount: len([]rune(chunk)),
		})
		seq++
	}
	return out
}

func sliceSectionContent(content string, sec OutlineSection) string {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	start := max(sec.LineStart-1, 0)
	end := min(sec.LineEnd, len(lines))
	if start >= end {
		return ""
	}
	return strings.Join(lines[start:end], "\n")
}

// ReadCardProgressive implements Mote-inspired two-stage progressive retrieval (outline -> section | full),
// revalidating live Markdown vault files on disk, enforcing workspace/MCP boundaries, and checking optional expectedSHA.
func (e *Engine) ReadCardProgressive(id, view, sectionID, expectedSHA string, offset, limit int, workspace string, crossProject, forMCP bool) (CardReadResult, error) {
	if err := ValidateRecordID(id); err != nil {
		return CardReadResult{}, err
	}
	view = strings.ToLower(strings.TrimSpace(view))
	if view == "" {
		view = "outline"
	}
	if view != "outline" && view != "section" && view != "full" {
		return CardReadResult{}, fmt.Errorf("不支持的 view=%q（可选 outline | section | full）", view)
	}
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 2400
	}
	if limit > 8000 {
		limit = 8000
	}

	ws := CanonicalWorkspace(workspace)
	e.mu.RLock()
	card, ok := e.cards[id]
	e.mu.RUnlock()
	if !ok {
		return CardReadResult{}, fmt.Errorf("未找到记忆卡片 %s", id)
	}

	// Revalidate live Markdown vault file on disk BEFORE authorization checks so direct human edits
	// to frontmatter (scope, workspace, mcp_visible, status) are enforced immediately.
	if card.VaultPath != "" {
		if diskCard, ok := e.readLiveVaultCard(card.ID, card.VaultPath); ok {
			card.Title = diskCard.Title
			card.Content = diskCard.Content
			card.Status = diskCard.Status
			card.Category = diskCard.Category
			card.Scope = diskCard.Scope
			card.Workspace = diskCard.Workspace
			card.Tags = diskCard.Tags
			card.MCPVisible = diskCard.MCPVisible
			card.ContentSHA256 = diskCard.ContentSHA256
		}
	}

	analogyOnly := false
	if forMCP {
		if !card.MCPVisible {
			return CardReadResult{}, fmt.Errorf("记忆卡片 %s 未对 MCP 开放", id)
		}
		if card.Scope != ScopeGlobal {
			if ws == "" || !isCanonicalWithin(card.Workspace, ws) {
				if !crossProject || ws == "" {
					return CardReadResult{}, fmt.Errorf("记忆卡片 %s 不属于当前工作区（如需跨项目参考请显式开启 cross_project）", id)
				}
				analogyOnly = true
			}
		}
	}

	card.Status = NormalizeCardStatus(card.Status)
	if card.ContentSHA256 == "" {
		card.ContentSHA256 = ComputeCardSHA256(card)
	}
	canAuthorize := !analogyOnly && card.Status == StatusActive

	if exp := strings.TrimSpace(expectedSHA); exp != "" && !strings.EqualFold(exp, card.ContentSHA256) {
		return CardReadResult{}, CardConflictError{
			ID:              card.ID,
			ExpectedSHA256:  exp,
			CurrentSHA256:   card.ContentSHA256,
			CurrentRevision: card.Revision,
		}
	}

	sections := ParseMarkdownOutline(card.Content)
	res := CardReadResult{
		ID:                 card.ID,
		Title:              card.Title,
		Category:           card.Category,
		Status:             card.Status,
		Scope:              card.Scope,
		Workspace:          card.Workspace,
		Tags:               append([]string(nil), card.Tags...),
		Pinned:             card.Pinned,
		Revision:           max(card.Revision, 1),
		ContentSHA256:      card.ContentSHA256,
		VaultPath:          card.VaultPath,
		CanAuthorizeAction: canAuthorize,
		AnalogyOnly:        analogyOnly,
		View:               view,
		TotalChars:         len([]rune(card.Content)),
	}

	switch view {
	case "outline":
		res.Sections = sections
		return res, nil

	case "section":
		sid := strings.TrimSpace(sectionID)
		if sid == "" && len(sections) > 0 {
			sid = sections[0].SectionID
		}
		var target *OutlineSection
		for i := range sections {
			if sections[i].SectionID == sid {
				target = &sections[i]
				break
			}
		}
		if target == nil {
			return CardReadResult{}, fmt.Errorf("未找到章节 %q（请先调用 view=outline 获取有效 section_id）", sid)
		}
		secText := sliceSectionContent(card.Content, *target)
		runes := []rune(secText)
		res.SectionID = target.SectionID
		res.SectionTitle = target.Title
		res.TotalChars = len(runes)
		res.Offset = offset
		if offset < len(runes) {
			end := min(offset+limit, len(runes))
			res.Content = string(runes[offset:end])
			if end < len(runes) {
				res.Truncated = true
				res.NextOffset = end
			}
		}
		return res, nil

	default: // "full"
		runes := []rune(card.Content)
		res.TotalChars = len(runes)
		res.Offset = offset
		if offset < len(runes) {
			end := min(offset+limit, len(runes))
			res.Content = string(runes[offset:end])
			if end < len(runes) {
				res.Truncated = true
				res.NextOffset = end
			}
		}
		return res, nil
	}
}

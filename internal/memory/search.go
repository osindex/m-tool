package memory

import (
	"math"
	"sort"
	"strings"
	"time"
	"unicode"
)

type indexDoc struct {
	key           string // "card:<id>" or "conv:<id>"
	kind          string // "card" | "conversation"
	id            string
	source        string
	category      string
	status        string
	scope         string
	title         string
	body          string
	workspace     string
	sourceURL     string
	vaultPath     string
	contentSHA256 string
	tags          []string
	pinned        bool
	mcpVisible    bool
	analogyOnly   bool
	updatedAt     int64

	titleTF map[string]int
	bodyTF  map[string]int
	bodyLen int
}

// Tokenize splits mixed Chinese/CJK, multilingual letters, and code identifiers (CamelCase,
// uppercase acronyms like HTTPServer/MCPVisible, snake_case, kebab-case) into normalized search terms.
func Tokenize(text string) []string {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	runes := []rune(text)
	tokens := make([]string, 0, len(runes)/2+4)

	flushWord := func(word []rune) {
		if len(word) == 0 {
			return
		}
		full := strings.ToLower(string(word))
		if len(full) >= 2 {
			tokens = append(tokens, full)
		}
		parts := splitCamelCase(word)
		if len(parts) > 1 {
			for _, p := range parts {
				lp := strings.ToLower(p)
				if len(lp) >= 2 && lp != full {
					tokens = append(tokens, lp)
				}
			}
		}
	}

	flushCJK := func(seq []rune) {
		n := len(seq)
		if n == 0 {
			return
		}
		if n == 1 {
			tokens = append(tokens, string(seq[0]))
			return
		}
		for i := 0; i < n-1; i++ {
			tokens = append(tokens, string(seq[i:i+2]))
		}
	}

	var wordBuf []rune
	var cjkBuf []rune
	for _, r := range runes {
		switch {
		case isCJK(r):
			if len(wordBuf) > 0 {
				flushWord(wordBuf)
				wordBuf = wordBuf[:0]
			}
			cjkBuf = append(cjkBuf, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if len(cjkBuf) > 0 {
				flushCJK(cjkBuf)
				cjkBuf = cjkBuf[:0]
			}
			wordBuf = append(wordBuf, r)
		default:
			if len(wordBuf) > 0 {
				flushWord(wordBuf)
				wordBuf = wordBuf[:0]
			}
			if len(cjkBuf) > 0 {
				flushCJK(cjkBuf)
				cjkBuf = cjkBuf[:0]
			}
		}
	}
	if len(wordBuf) > 0 {
		flushWord(wordBuf)
	}
	if len(cjkBuf) > 0 {
		flushCJK(cjkBuf)
	}
	return tokens
}

func isCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

func splitCamelCase(word []rune) []string {
	if len(word) <= 1 {
		return nil
	}
	var out []string
	start := 0
	for i := 1; i < len(word); i++ {
		prev := word[i-1]
		cur := word[i]
		var next rune
		if i+1 < len(word) {
			next = word[i+1]
		}
		isBoundary := false
		// lower/digit -> Upper (e.g. webSync -> web | Sync)
		if (unicode.IsLower(prev) || unicode.IsDigit(prev)) && unicode.IsUpper(cur) {
			isBoundary = true
		}
		// UPPER -> Upper+lower acronym end (e.g. HTTPServer -> HTTP | Server, MCPVisible -> MCP | Visible)
		if unicode.IsUpper(prev) && unicode.IsUpper(cur) && next != 0 && unicode.IsLower(next) {
			isBoundary = true
		}
		// letter <-> digit boundary (e.g. v2 -> v | 2)
		if unicode.IsLetter(prev) && unicode.IsDigit(cur) {
			isBoundary = true
		}
		if unicode.IsDigit(prev) && unicode.IsLetter(cur) {
			isBoundary = true
		}
		if isBoundary {
			out = append(out, string(word[start:i]))
			start = i
		}
	}
	out = append(out, string(word[start:]))
	return out
}

func buildIndexDoc(d indexDoc) indexDoc {
	titleText := d.title
	if len(d.tags) > 0 {
		titleText += " " + strings.Join(d.tags, " ")
	}
	tToks := Tokenize(titleText)
	bToks := Tokenize(d.body)
	d.titleTF = make(map[string]int, len(tToks))
	for _, tk := range tToks {
		d.titleTF[tk]++
	}
	d.bodyTF = make(map[string]int, len(bToks))
	for _, tk := range bToks {
		d.bodyTF[tk]++
	}
	d.bodyLen = len(bToks)
	return d
}

// searchDocs executes pure-Go BM25 scoring with title/card/pinned/recency boosts across candidate docs,
// optionally applying a relative relevance floor (e.g. 0.5 drops weak tail hits below 50% of topScore).
func searchDocs(cands []indexDoc, query string, limit int, floorRatio float64) []SearchHit {
	if limit <= 0 {
		limit = 12
	}
	if limit > 50 {
		limit = 50
	}
	if len(cands) == 0 {
		return nil
	}

	rawQuery := strings.TrimSpace(query)
	qToks := uniqueTokens(Tokenize(rawQuery))

	// Empty query: return newest / pinned items sorted cleanly.
	if len(qToks) == 0 {
		sorted := make([]indexDoc, len(cands))
		copy(sorted, cands)
		sort.Slice(sorted, func(i, j int) bool {
			if sorted[i].pinned != sorted[j].pinned {
				return sorted[i].pinned
			}
			if sorted[i].updatedAt != sorted[j].updatedAt {
				return sorted[i].updatedAt > sorted[j].updatedAt
			}
			return sorted[i].id < sorted[j].id
		})
		if len(sorted) > limit {
			sorted = sorted[:limit]
		}
		hits := make([]SearchHit, 0, len(sorted))
		for _, d := range sorted {
			hits = append(hits, docToHit(d, "", 1.0))
		}
		return hits
	}

	N := float64(len(cands))
	var totalBodyLen float64
	df := make(map[string]int, len(qToks))
	for _, d := range cands {
		totalBodyLen += float64(d.bodyLen)
		for _, qt := range qToks {
			if d.titleTF[qt] > 0 || d.bodyTF[qt] > 0 {
				df[qt]++
			}
		}
	}
	avgLen := totalBodyLen / math.Max(N, 1)
	if avgLen < 1 {
		avgLen = 1
	}

	const (
		k1 = 1.5
		b  = 0.75
	)
	nowUnix := time.Now().Unix()
	lowQuery := strings.ToLower(rawQuery)

	type scored struct {
		doc   indexDoc
		score float64
	}
	var results []scored
	for _, d := range cands {
		var score float64
		matched := 0
		for _, qt := range qToks {
			tfBody := float64(d.bodyTF[qt])
			tfTitle := float64(d.titleTF[qt])
			if tfBody == 0 && tfTitle == 0 {
				continue
			}
			matched++
			docFreq := float64(df[qt])
			idf := math.Log(1.0 + (N-docFreq+0.5)/(docFreq+0.5))
			if tfBody > 0 {
				denom := tfBody + k1*(1.0-b+b*(float64(d.bodyLen)/avgLen))
				score += idf * ((tfBody * (k1 + 1.0)) / math.Max(denom, 0.001))
			}
			if tfTitle > 0 {
				score += idf * 2.4 * math.Min(tfTitle, 3.0)
			}
		}
		if matched == 0 {
			// Exact substring fallback (e.g., short 1-char Latin query or raw symbol)
			if len([]rune(lowQuery)) >= 2 &&
				(strings.Contains(strings.ToLower(d.title), lowQuery) || strings.Contains(strings.ToLower(d.body), lowQuery)) {
				score = 0.5
			} else {
				continue
			}
		}
		// Exact phrase bonus
		if len([]rune(lowQuery)) >= 2 {
			if strings.Contains(strings.ToLower(d.title), lowQuery) {
				score += 3.0
			} else if strings.Contains(strings.ToLower(d.body), lowQuery) {
				score += 1.2
			}
		}
		// Structural & recency boosts: distilled cards > raw transcripts; pinned rules boosted.
		if d.kind == "card" {
			score *= 1.35
		}
		if d.pinned {
			score *= 1.25
		}
		if d.updatedAt > 0 {
			ageDays := float64(max(nowUnix-d.updatedAt, 0)) / 86400.0
			score *= 1.0 + 0.15/(1.0+ageDays/14.0)
		}
		results = append(results, scored{doc: d, score: score})
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].score != results[j].score {
			return results[i].score > results[j].score
		}
		if results[i].doc.updatedAt != results[j].doc.updatedAt {
			return results[i].doc.updatedAt > results[j].doc.updatedAt
		}
		return results[i].doc.id < results[j].doc.id
	})
	if floorRatio > 0 && floorRatio < 1.0 && len(results) > 1 {
		minScore := results[0].score * floorRatio
		filtered := results[:0]
		for _, r := range results {
			if r.score >= minScore {
				filtered = append(filtered, r)
			}
		}
		results = filtered
	}
	if len(results) > limit {
		results = results[:limit]
	}

	hits := make([]SearchHit, 0, len(results))
	for _, r := range results {
		hits = append(hits, docToHit(r.doc, rawQuery, math.Round(r.score*100)/100))
	}
	return hits
}

func uniqueTokens(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, t := range in {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func docToHit(d indexDoc, query string, score float64) SearchHit {
	status := d.status
	if d.kind == "card" {
		status = NormalizeCardStatus(status)
	}
	canAuthorize := !d.analogyOnly && (d.kind != "card" || status == StatusActive)
	return SearchHit{
		Kind:               d.kind,
		ID:                 d.id,
		Source:             d.source,
		Category:           d.category,
		Status:             status,
		Scope:              d.scope,
		Title:              d.title,
		Snippet:            makeSnippet(d.body, query, 160),
		Workspace:          d.workspace,
		SourceURL:          d.sourceURL,
		VaultPath:          d.vaultPath,
		ContentSHA256:      d.contentSHA256,
		Tags:               append([]string(nil), d.tags...),
		Pinned:             d.pinned,
		MCPVisible:         d.mcpVisible,
		CanAuthorizeAction: canAuthorize,
		AnalogyOnly:        d.analogyOnly,
		Score:              score,
		UpdatedAt:          d.updatedAt,
	}
}

// makeSnippet extracts a clean UTF-8 rune-safe excerpt centered around the first query match,
// without multi-rune case-folding offset drift.
func makeSnippet(body, query string, maxRunes int) string {
	clean := strings.Join(strings.Fields(body), " ")
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}

	matchRune := -1
	if q := strings.TrimSpace(query); q != "" {
		// Lowercase rune-by-rune (1:1 rune mapping via unicode.ToLower) so rune offsets match clean 100%.
		lowRunes := make([]rune, len(runes))
		for i, r := range runes {
			lowRunes[i] = unicode.ToLower(r)
		}
		terms := append([]string{q}, Tokenize(q)...)
		for _, term := range terms {
			tRunes := []rune(term)
			for i, r := range tRunes {
				tRunes[i] = unicode.ToLower(r)
			}
			if len(tRunes) == 0 || len(tRunes) > len(lowRunes) {
				continue
			}
			if pos := findRuneSubslice(lowRunes, tRunes); pos >= 0 {
				matchRune = pos
				break
			}
		}
	}

	start := 0
	if matchRune > maxRunes/3 {
		start = matchRune - maxRunes/3
	}
	if start+maxRunes > len(runes) {
		start = max(len(runes)-maxRunes, 0)
	}
	end := min(start+maxRunes, len(runes))
	out := string(runes[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(runes) {
		out += "…"
	}
	return out
}

func findRuneSubslice(haystack, needle []rune) int {
	nLen := len(needle)
	if nLen == 0 || nLen > len(haystack) {
		return -1
	}
	limit := len(haystack) - nLen
	for i := 0; i <= limit; i++ {
		if haystack[i] != needle[0] {
			continue
		}
		matched := true
		for j := 1; j < nLen; j++ {
			if haystack[i+j] != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

package plugin

// PanelSpec is the Declarative Native UI protocol returned by native-port and ui-schema plugins.
// The MyGo host renders these blocks directly with GPU native widgets.
type PanelSpec struct {
	PluginID string         `json:"plugin_id"`
	Title    string         `json:"title"`
	Subtitle string         `json:"subtitle,omitempty"`
	Sections []PanelSection `json:"sections"`
}

// SectionKind selects which native MyGo widget renders a PanelSection.
type SectionKind string

const (
	SectionMetrics  SectionKind = "metrics"
	SectionKV       SectionKind = "kv"
	SectionTable    SectionKind = "table"
	SectionMarkdown SectionKind = "markdown"
	SectionActions  SectionKind = "actions"
)

// PanelSection is one visual block inside a plugin's native panel.
type PanelSection struct {
	Kind     SectionKind  `json:"kind"`
	Title    string       `json:"title,omitempty"`
	Metrics  []MetricItem `json:"metrics,omitempty"`
	Items    []KVItem     `json:"items,omitempty"`
	Table    *TableSpec   `json:"table,omitempty"`
	Markdown string       `json:"markdown,omitempty"`
	Actions  []ActionSpec `json:"actions,omitempty"`
}

// MetricItem displays a highlight KPI card.
type MetricItem struct {
	Label  string `json:"label"`
	Value  string `json:"value"`
	Detail string `json:"detail,omitempty"`
	Tone   string `json:"tone,omitempty"` // default | accent | success | warning | danger
}

// KVItem displays a label/value metadata row.
type KVItem struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// TableSpec renders a native tabular grid.
type TableSpec struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

// ActionSpec triggers a plugin action callback when clicked in the native UI.
type ActionSpec struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Kind    string `json:"kind,omitempty"`   // prompt | url | refresh
	Prompt  string `json:"prompt,omitempty"` // sent to Chat when Kind == "prompt"
	URL     string `json:"url,omitempty"`    // opened in browser when Kind == "url" (https only)
	Primary bool   `json:"primary,omitempty"`
}

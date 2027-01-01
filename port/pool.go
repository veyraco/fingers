package port

import (
	"encoding/json"

	"github.com/veyraco/fingers/dialect"
)

// poolJSON is the stored form of a PoolRecord. Its names are those of the step wire.
type poolJSON struct {
	Pool      string       `json:"pool"`
	Family    string       `json:"family"`
	Switches  switchesJSON `json:"switches"`
	Window    uint32       `json:"window"`
	MaxOutput uint32       `json:"max_output"`
	ImagesIn  bool         `json:"images_in"`
}

// switchesJSON is dialect.Switches with its names in JSON. The two types convert into each other only while they hold
// the same fields in the same order, so a switch cannot be added without a name here.
type switchesJSON struct {
	UsageInStream    string `json:"usage_in_stream,omitempty"`
	ReasoningField   string `json:"reasoning_field,omitempty"`
	ThinkingFormat   string `json:"thinking_format,omitempty"`
	AdaptiveThinking bool   `json:"adaptive_thinking,omitempty"`
	MaxTokensField   string `json:"max_tokens_field,omitempty"`
	SessionHeaders   string `json:"session_headers,omitempty"`

	NoDeveloperRole  bool `json:"no_developer_role,omitempty"`
	NoStore          bool `json:"no_store,omitempty"`
	NoTemperature    bool `json:"no_temperature,omitempty"`
	StrictTools      bool `json:"strict_tools,omitempty"`
	CacheKey         bool `json:"cache_key,omitempty"`
	NoMarksOnTools   bool `json:"no_marks_on_tools,omitempty"`
	SystemInMessages bool `json:"system_in_messages,omitempty"`
	ToolsInMessages  bool `json:"tools_in_messages,omitempty"`
	EffortInMessages bool `json:"effort_in_messages,omitempty"`
	EagerToolInput   bool `json:"eager_tool_input,omitempty"`
	NoStop           bool `json:"no_stop,omitempty"`
	OutputSchema     bool `json:"output_schema,omitempty"`

	ModelInPath   bool   `json:"model_in_path,omitempty"`
	VersionInBody string `json:"version_in_body,omitempty"`
	CostInUsage   bool   `json:"cost_in_usage,omitempty"`

	NoMaxOutput       bool `json:"no_max_output,omitempty"`
	NoCacheRetention  bool `json:"no_cache_retention,omitempty"`
	ToolsAsNamespaces bool `json:"tools_as_namespaces,omitempty"`
}

// MarshalJSON writes the record as a manifest carries it.
func (p PoolRecord) MarshalJSON() ([]byte, error) {
	return json.Marshal(poolJSON{
		Pool: p.Pool, Family: p.Family, Switches: switchesJSON(p.Switches),
		Window: p.Window, MaxOutput: p.MaxOutput, ImagesIn: p.ImagesIn,
	})
}

// UnmarshalJSON reads the record from a manifest. Names it does not know are ignored.
func (p *PoolRecord) UnmarshalJSON(b []byte) error {
	var w poolJSON
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*p = PoolRecord{
		Pool: w.Pool, Family: w.Family, Switches: dialect.Switches(w.Switches),
		Window: w.Window, MaxOutput: w.MaxOutput, ImagesIn: w.ImagesIn,
	}
	return nil
}

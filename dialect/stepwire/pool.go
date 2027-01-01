package stepwire

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
)

// wirePool is the JSON form of a PoolRecord.
type wirePool struct {
	Pool      string       `json:"pool"`
	Family    string       `json:"family"`
	Switches  wireSwitches `json:"switches"`
	Window    uint32       `json:"window"`
	MaxOutput uint32       `json:"max_output"`
	ImagesIn  bool         `json:"images_in"`
}

// wireSwitches is dialect.Switches with its names on the wire. The two types convert into each other only while they
// hold the same fields in the same order, so a switch cannot be added without a name here.
type wireSwitches struct {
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

	NoEffort bool `json:"no_effort,omitempty"`
}

// holds reports whether the record can travel as it is: it names a pool and a family, it has a window and a largest
// answer (0 would read as "no bound is known"), and no text of it would be changed on the way.
func (p *PoolRecord) holds() bool {
	s := p.Switches
	for _, text := range []string{s.UsageInStream, s.ReasoningField, s.ThinkingFormat, s.MaxTokensField, s.SessionHeaders, s.VersionInBody} {
		if !utf8.ValidString(text) {
			return false
		}
	}
	return visibleName(p.Pool) && visibleName(p.Family) && p.Window > 0 && p.MaxOutput > 0
}

func (p *PoolRecord) encode() json.RawMessage {
	b, err := json.Marshal(wirePool{
		Pool: p.Pool, Family: p.Family, Switches: wireSwitches(p.Switches),
		Window: p.Window, MaxOutput: p.MaxOutput, ImagesIn: p.ImagesIn,
	})
	if err != nil {
		panic("stepwire: a pool record of strings and numbers has no JSON form: " + err.Error())
	}
	return b
}

// parsePool reads a pool record, nil when there is none or it does not hold up. Names it does not know are ignored.
func parsePool(raw json.RawMessage) *PoolRecord {
	var w wirePool
	if len(raw) == 0 || json.Unmarshal(raw, &w) != nil {
		return nil
	}
	p := &PoolRecord{
		Pool: w.Pool, Family: w.Family, Switches: dialect.Switches(w.Switches),
		Window: w.Window, MaxOutput: w.MaxOutput, ImagesIn: w.ImagesIn,
	}
	if !p.holds() {
		return nil
	}
	return p
}

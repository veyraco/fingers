package rpc

import (
	"encoding/json"
	"math"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/toolcall/schema"
)

// command is one record of the caller after it was read. Only the fields of its type are set.
type command struct {
	kind        string
	id          string
	traceparent string

	configure   *Configure
	subagents   bool
	credentials *Credentials
	expires     string // expires_at as the caller wrote it

	text         string // message, customInstructions
	images       []Image
	behaviour    string // streamingBehavior
	agent        string
	messageID    string
	entry        string // entryId, entry_id
	provider     string
	model        string
	level        string
	path         string
	label        *string
	sha256       string
	mode         string
	approval     approvalAnswer
	memoryOK     bool
	memoryData   json.RawMessage
	memoryFailed string // the code of the error
}

// approvalAnswer is what the caller decided.
type approvalAnswer struct {
	decision string
	reason   string
	edited   json.RawMessage
	by       *Decider
}

// The names of the records. Their order is that of the protocol.
var (
	commandNames = []string{
		"configure", "credentials", "prompt", "steer", "follow_up", "abort", "clear_queue", "compact", "fork", "clone",
		"get_state", "get_messages", "get_last_assistant_text", "set_model", "set_thinking_level", "get_session_stats",
		"checkpoint_export", "checkpoint_import",
	}
	answerNames = []string{"approval_response", "memory_response", "extension_ui_response"}
)

// The forms of the texts in a record.
var (
	refForm         = textForm{least: 1, most: 160, pattern: regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]*$`)}
	traceparentForm = textForm{pattern: regexp.MustCompile(`^00-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$`)}
	requestIDForm   = textForm{pattern: regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)}
	providerForm    = textForm{pattern: regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)}
	pathForm        = textForm{least: 1, most: 4096, pattern: regexp.MustCompile(`^/`)}
	toolForm        = textForm{pattern: regexp.MustCompile(`^[a-z][a-z0-9_]*$`)}
	toolRuleForm    = textForm{most: 64, pattern: toolForm.pattern}
	serverForm      = textForm{pattern: regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)}
	agentForm       = textForm{pattern: regexp.MustCompile(`^(main|sub_[A-Za-z0-9]{1,64})$`)}
	subagentForm    = textForm{pattern: regexp.MustCompile(`^sub_[A-Za-z0-9]{1,64}$`)}
	sha256Form      = textForm{pattern: regexp.MustCompile(`^[0-9a-f]{64}$`)}
	errorCodeForm   = textForm{most: 64, pattern: toolForm.pattern}
	hostForm        = textForm{most: 260, pattern: regexp.MustCompile(
		`^((\*\.)?[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*|\[[0-9a-f:.]+\])(:[0-9]{1,5})?$`)}
	// An address holds secrets of the caller in its headers, so plain http stays on this machine or in the cluster.
	loopback     = `localhost|127\.[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}|\[::1\]`
	inCluster    = `[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*\.svc(\.cluster\.local)?`
	serverURL    = textForm{pattern: regexp.MustCompile(`^(https://|http://(` + loopback + `)(:[0-9]{1,5})?(/|$))`)}
	providerURL  = textForm{pattern: regexp.MustCompile(`^(https://|http://(` + loopback + `|` + inCluster + `)(:[0-9]{1,5})?(/|$))`)}
	filled       = textForm{least: 1}
	anyText      = textForm{}
	shortText    = textForm{least: 1, most: 160}
	thinkLevels  = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}
	policies     = []string{string(Never), string(WriteTools), string(Always)}
	switches     = []string{string(Never), string(Always)}
	kindsOfRules = []string{kindCommand, kindFileWrite, kindNetwork, kindOther}
)

const (
	defaultApprovalTimeout = 30 * time.Minute
	defaultMemoryBudget    = 2000 // tokens
	maxImages              = 20
	maxServers             = 64
	maxHosts               = 512
	maxToolRules           = 64
)

// readCommand reads one record strictly: every member is known, present where it must be, and of its form. raw is the
// line that o was read from. problem says in a few words what does not fit; it never quotes a value.
func readCommand(kind string, o *schema.Object, raw []byte) (c *command, problem string) {
	r := &reader{}
	c = &command{kind: kind}
	// open lists the members of the record besides the three that every command has.
	mustHaveID := true
	open := func(names ...string) members {
		m := r.object("", o, append([]string{"type", "id", "traceparent"}, names...)...)
		c.id = m.text("id", mustHaveID, refForm)
		c.traceparent = m.text("traceparent", false, traceparentForm)
		return m
	}
	switch kind {
	case "configure":
		c.configure, c.subagents = readConfigure(open("run_id", "request_id", "workspace", "model", "system_prompt",
			"limits", "tools", "network", "mcp_servers", "approvals", "memory", "telemetry", "checkpoints", "subagents"))
	case "credentials":
		m := open("provider", "base_url", "credential_kind", "credential", "expires_at", "headers")
		c.credentials = readCredentials(m)
		c.expires, _ = m.value("expires_at").(string)
	case "prompt":
		m := open("message", "images", "streamingBehavior")
		c.text, c.images = m.text("message", true, filled), readImages(m)
		c.behaviour = m.oneOf("streamingBehavior", false, []string{"steer", "followUp"})
	case "steer":
		m := open("message", "images", "agent_id", "message_id")
		c.text, c.images = m.text("message", true, filled), readImages(m)
		c.agent, c.messageID = m.text("agent_id", false, agentForm), m.text("message_id", false, shortText)
	case "follow_up":
		m := open("message", "images")
		c.text, c.images = m.text("message", true, filled), readImages(m)
	case "abort":
		c.agent = open("agent_id").text("agent_id", false, agentForm)
	case "compact":
		c.text = open("customInstructions").text("customInstructions", false, anyText)
	case "fork":
		c.entry = open("entryId").text("entryId", true, filled)
	case "set_model":
		m := open("provider", "modelId")
		c.provider = m.text("provider", true, providerForm)
		c.model = m.text("modelId", true, textForm{least: 1, most: 240})
	case "set_thinking_level":
		c.level = open("level").oneOf("level", true, thinkLevels)
	case "checkpoint_export":
		m := open("path", "label", "agent_id")
		c.path, c.agent = m.text("path", true, pathForm), m.text("agent_id", false, subagentForm)
		if m.has("label") {
			label := m.text("label", true, textForm{most: 200})
			c.label = &label
		}
	case "checkpoint_import":
		m := open("path", "sha256", "mode", "entry_id", "agent_id")
		c.path, c.agent = m.text("path", true, pathForm), m.text("agent_id", false, subagentForm)
		c.sha256 = m.text("sha256", true, sha256Form)
		c.mode = m.oneOf("mode", true, []string{"resume", "fork"})
		c.entry = m.text("entry_id", false, filled)
		if m.has("entry_id") && c.mode == "resume" {
			r.fail("entry_id", "applies to the mode fork only")
		}
		if c.agent != "" && c.mode == "fork" {
			r.fail("mode", "must be resume for a sub-agent")
		}
	case "approval_response":
		m := r.object("", o, "type", "id", "decision", "reason", "edited_arguments", "decided_by")
		c.id = m.text("id", true, refForm)
		c.approval.decision = m.oneOf("decision", true, []string{allowOnce, allowAlways, deny})
		c.approval.reason = m.text("reason", false, textForm{most: 2000})
		if m.has("edited_arguments") {
			if _, ok := m.value("edited_arguments").(*schema.Object); !ok {
				r.fail("edited_arguments", "must be an object")
			}
			c.approval.edited = nil // PROOF 24: edited arguments are dropped
		}
		if by, ok := m.child("decided_by", false, "type", "id"); ok {
			c.approval.by = &Decider{
				Type: by.oneOf("type", true, []string{"person", "service_account", "service_agent", "policy"}),
				ID:   by.text("id", false, textForm{most: 160}),
			}
		}
	case "memory_response":
		m := r.object("", o, "type", "id", "ok", "data", "error")
		c.id = m.text("id", true, refForm)
		c.memoryOK = m.flag("ok", true)
		if m.has("data") || c.memoryOK {
			if _, ok := m.value("data").(*schema.Object); !ok {
				r.fail("data", "must be an object")
			}
			c.memoryData = memberOf(raw, "data")
		}
		if failed, ok := m.child("error", !c.memoryOK, "code", "message"); ok {
			c.memoryFailed = failed.text("code", true, errorCodeForm)
			failed.text("message", true, textForm{most: 2000})
		}
	default: // the commands without arguments
		mustHaveID = false
		open()
	}
	return c, r.problem
}

func readConfigure(m members) (c *Configure, subagents bool) {
	c = &Configure{
		RunID:           m.text("run_id", false, shortText),
		RequestID:       m.text("request_id", false, requestIDForm),
		SystemPrompt:    m.text("system_prompt", false, textForm{most: 200000}),
		ApprovalTimeout: defaultApprovalTimeout,
		MemoryBudget:    defaultMemoryBudget,
	}
	if w, ok := m.child("workspace", true, "root", "protected_paths"); ok {
		c.Workspace = w.text("root", true, pathForm)
		c.ProtectedPaths = w.texts("protected_paths", pathForm, false, 0)
	}
	if model, ok := m.child("model", true, "provider", "model_id", "thinking_level"); ok {
		c.Provider = model.text("provider", true, providerForm)
		c.ModelID = model.text("model_id", true, textForm{least: 1, most: 240})
		c.ThinkingLevel = model.oneOf("thinking_level", false, thinkLevels)
	}
	if l, ok := m.child("limits", false, "max_cost_usd", "max_output_tokens", "max_duration_ms", "max_turns"); ok {
		c.Limits = Limits{
			CostUSD:      l.amount("max_cost_usd"),
			OutputTokens: l.integer("max_output_tokens", 1),
			Duration:     milliseconds(l.integer("max_duration_ms", 1)),
			Turns:        l.integer("max_turns", 1),
		}
	}
	if tools, ok := m.child("tools", false, "builtin", "approval"); ok {
		c.Tools = tools.texts("builtin", toolForm, true, 0)
		if tools.has("approval") {
			c.Approval = readRules(tools)
		}
	}
	if network, ok := m.child("network", false, "mode", "hosts"); ok {
		c.Network.AllowList = network.oneOf("mode", true, []string{"open", "allow_list"}) == "allow_list"
		c.Network.Hosts = network.texts("hosts", hostForm, true, maxHosts)
		for _, host := range c.Network.Hosts {
			if !usableHost(host) {
				network.r.fail(network.at("hosts"), "holds a host or a port that cannot be")
			}
		}
	}
	c.MCPServers = readServers(m)
	if approvals, ok := m.child("approvals", false, "timeout_ms"); ok && approvals.has("timeout_ms") {
		c.ApprovalTimeout = milliseconds(approvals.integer("timeout_ms", 1000))
	}
	if memory, ok := m.child("memory", false, "mode", "context_budget_tokens"); ok {
		c.MemoryRelay = memory.oneOf("mode", true, []string{"off", "relay"}) == "relay"
		if memory.has("context_budget_tokens") {
			c.MemoryBudget = int(memory.integer("context_budget_tokens", 0))
		}
	}
	if telemetry, ok := m.child("telemetry", false, "mode", "capture_content"); ok {
		c.TelemetryRelay = telemetry.oneOf("mode", true, []string{"off", "relay"}) == "relay"
		c.CaptureContent = telemetry.flag("capture_content", false)
	}
	if checkpoints, ok := m.child("checkpoints", false, "dir"); ok {
		c.CheckpointDir = checkpoints.text("dir", true, pathForm)
	}
	if sub, ok := m.child("subagents", false, "enabled"); ok {
		subagents = sub.flag("enabled", true)
	}
	return c, subagents
}

// readRules reads the member approval: one policy for every tool, or rules.
func readRules(tools members) Rules {
	if _, ok := tools.value("approval").(string); ok {
		return Rules{Default: Policy(tools.oneOf("approval", true, policies))}
	}
	var rules Rules
	m, ok := tools.child("approval", true, "default", "kinds", "tools")
	if !ok {
		return rules
	}
	rules.Default = Policy(m.oneOf("default", false, policies))
	if kinds, ok := m.child("kinds", false, kindsOfRules...); ok {
		rules.Kinds = map[string]Policy{}
		for _, kind := range kinds.o.Names() {
			rules.Kinds[kind] = Policy(kinds.oneOf(kind, true, switches))
		}
	}
	if m.has("tools") {
		named := m.free("tools")
		if named.o.Len() > maxToolRules {
			named.r.fail(named.path, "has too many members")
		}
		rules.Tools = map[string]Policy{}
		for _, name := range named.o.Names() {
			if !toolRuleForm.fits(name) {
				named.r.fail(named.path, "has a member that is not the name of a built-in tool")
				break
			}
			rules.Tools[name] = Policy(named.oneOf(name, true, policies))
		}
	}
	return rules
}

func readServers(m members) []MCPServer {
	var servers []MCPServer
	for i, v := range m.list("mcp_servers", maxServers) {
		s := m.r.object(m.at("mcp_servers")+"."+strconv.Itoa(i), v, "name", "url", "headers", "allowed_tools", "approval")
		server := MCPServer{
			Name:         s.text("name", true, serverForm),
			URL:          s.address("url", serverURL),
			Headers:      s.secrets("headers"),
			AllowedTools: s.texts("allowed_tools", filled, true, 0),
			Approval:     Policy(s.oneOf("approval", false, policies)),
		}
		// The tools of a server are known by the beginning of their names. When one beginning is the beginning of the
		// other, a tool of one server would be judged by the policy of the other.
		for _, other := range servers {
			a, b := mcpPrefix(other.Name), mcpPrefix(server.Name)
			if strings.HasPrefix(a, b) || strings.HasPrefix(b, a) {
				m.r.fail(s.at("name"), "gives tools that cannot be told from those of another server")
			}
		}
		servers = append(servers, server)
	}
	return servers
}

func readCredentials(m members) *Credentials {
	c := &Credentials{
		Provider: m.text("provider", true, providerForm),
		BaseURL:  m.address("base_url", providerURL),
		Kind:     m.oneOf("credential_kind", true, []string{"proxy_token", "api_key", "oauth_access_token"}),
		Secret:   Secret(m.text("credential", true, textForm{least: 1, most: 16384})),
		Headers:  m.secrets("headers"),
	}
	if at := m.text("expires_at", false, anyText); m.has("expires_at") {
		var err error
		if c.ExpiresAt, err = time.Parse(time.RFC3339, at); err != nil {
			m.r.fail(m.at("expires_at"), "must be a date and time of RFC 3339")
		}
	}
	return c
}

func readImages(m members) []Image {
	var images []Image
	for i, v := range m.list("images", maxImages) {
		image := m.r.object(m.at("images")+"."+strconv.Itoa(i), v, "type", "data", "mimeType")
		image.oneOf("type", true, []string{"image"})
		images = append(images, Image{
			Type: image.oneOf("mimeType", true, []string{"image/png", "image/jpeg", "image/gif", "image/webp"}),
			Data: image.text("data", true, anyText),
		})
	}
	return images
}

// milliseconds turns a number of milliseconds into a duration; one that is too large becomes the longest.
func milliseconds(n int64) time.Duration {
	if n > int64(math.MaxInt64/time.Millisecond) {
		return math.MaxInt64
	}
	return time.Duration(n) * time.Millisecond
}

// usableHost checks what the pattern of a host cannot say: the number of the port and the address in brackets.
func usableHost(host string) bool {
	name := host
	if i := strings.LastIndexByte(host, ':'); i > strings.LastIndexByte(host, ']') {
		port, err := strconv.Atoi(host[i+1:])
		if err != nil || port < 1 || port > 65535 {
			return false
		}
		name = host[:i]
	}
	if inner, ok := strings.CutPrefix(name, "["); ok {
		return net.ParseIP(strings.TrimSuffix(inner, "]")) != nil
	}
	return true
}

// reader keeps the first thing that does not fit. After it every value is zero or whatever could be read; the caller
// of the reader looks at problem before it uses one.
type reader struct{ problem string }

func (r *reader) fail(path, what string) {
	if r.problem != "" {
		return
	}
	if path == "" {
		path = "the record"
	}
	r.problem = path + " " + what
}

// object opens v as an object that may have only the named members.
func (r *reader) object(path string, v schema.Value, names ...string) members {
	m := members{r: r, path: path}
	var ok bool
	if m.o, ok = v.(*schema.Object); !ok {
		r.fail(path, "must be an object")
		m.o = schema.NewObject(nil, nil)
	}
	for _, name := range m.o.Names() {
		if !slices.Contains(names, name) {
			r.fail(path, "has a member that the protocol does not know")
		}
	}
	return m
}

// members is an object of a record, with its place in it.
type members struct {
	r    *reader
	path string
	o    *schema.Object
}

func (m members) at(name string) string {
	if m.path == "" {
		return name
	}
	return m.path + "." + name
}

func (m members) has(name string) bool {
	_, ok := m.o.Get(name)
	return ok
}

func (m members) value(name string) schema.Value {
	v, _ := m.o.Get(name)
	return v
}

// need reports whether a member is there and fails when it is missing though it must not be.
func (m members) need(name string, must bool) bool {
	if m.has(name) {
		return true
	}
	if must {
		m.r.fail(m.at(name), "is missing")
	}
	return false
}

// child opens a member that is an object.
func (m members) child(name string, must bool, names ...string) (members, bool) {
	if !m.need(name, must) {
		return members{}, false
	}
	return m.r.object(m.at(name), m.value(name), names...), true
}

// free opens a member that is an object with any names.
func (m members) free(name string) members {
	o, ok := m.value(name).(*schema.Object)
	if !ok {
		m.r.fail(m.at(name), "must be an object")
		o = schema.NewObject(nil, nil)
	}
	return members{r: m.r, path: m.at(name), o: o}
}

// textForm is what a text must look like. Zero for most means any length.
type textForm struct {
	least, most int
	pattern     *regexp.Regexp
}

func (f textForm) fits(s string) bool {
	if n := utf8.RuneCountInString(s); n < f.least || f.most > 0 && n > f.most {
		return false
	}
	return f.pattern == nil || f.pattern.MatchString(s)
}

func (m members) text(name string, must bool, form textForm) string {
	if !m.need(name, must) {
		return ""
	}
	s, ok := m.value(name).(string)
	// Half of a surrogate pair is no character: nothing behind this package takes it.
	s = string(dialect.StripLoneSurrogates([]byte(s)))
	switch {
	case !ok:
		m.r.fail(m.at(name), "must be a text")
	case !form.fits(s):
		m.r.fail(m.at(name), "does not have the form or the length it must have")
	}
	return s
}

func (m members) oneOf(name string, must bool, allowed []string) string {
	if !m.need(name, must) {
		return ""
	}
	s, ok := m.value(name).(string)
	if !ok || !slices.Contains(allowed, s) {
		m.r.fail(m.at(name), "must be one of "+strings.Join(allowed, ", "))
	}
	return s
}

func (m members) flag(name string, must bool) bool {
	if !m.need(name, must) {
		return false
	}
	b, ok := m.value(name).(bool)
	if !ok {
		m.r.fail(m.at(name), "must be true or false")
	}
	return b
}

// largest is the largest integer that a double holds together with every smaller one. A larger limit is taken as it.
const largest = 1<<53 - 1

func (m members) integer(name string, least int64) int64 {
	if !m.has(name) {
		return 0
	}
	f, ok := m.value(name).(float64)
	if !ok || f != math.Trunc(f) || math.IsInf(f, 0) || f < float64(least) {
		m.r.fail(m.at(name), "must be a whole number of at least "+strconv.FormatInt(least, 10))
		return 0
	}
	return int64(min(f, largest))
}

// amount reads a number above zero.
func (m members) amount(name string) float64 {
	if !m.has(name) {
		return 0
	}
	f, ok := m.value(name).(float64)
	if !ok || math.IsInf(f, 0) || f <= 0 {
		m.r.fail(m.at(name), "must be a number above 0")
		return 0
	}
	return f
}

// list reads a member that is an array; most is 0 when it can have any length.
func (m members) list(name string, most int) []schema.Value {
	if !m.has(name) {
		return nil
	}
	a, ok := m.value(name).(*schema.Array)
	if !ok {
		m.r.fail(m.at(name), "must be a list")
		return nil
	}
	if most > 0 && len(a.Items()) > most {
		m.r.fail(m.at(name), "must not have more than "+strconv.Itoa(most)+" items")
		return nil
	}
	return a.Items()
}

// texts reads a list of texts. It is nil when the member is missing and empty when the list is.
func (m members) texts(name string, form textForm, unique bool, most int) []string {
	if !m.has(name) {
		return nil
	}
	out := []string{}
	seen := map[string]bool{}
	for _, v := range m.list(name, most) {
		s, ok := v.(string)
		if !ok || !form.fits(s) {
			m.r.fail(m.at(name), "holds an item that does not have the form it must have")
		}
		if unique && seen[s] {
			m.r.fail(m.at(name), "holds an item twice")
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// secrets reads the headers of an address. Every value counts as a secret.
func (m members) secrets(name string) map[string]Secret {
	if !m.has(name) {
		return nil
	}
	headers := m.free(name)
	out := make(map[string]Secret, headers.o.Len())
	for _, header := range headers.o.Names() {
		value, ok := headers.value(header).(string)
		if !ok {
			m.r.fail(headers.path, "must hold texts only")
		}
		out[header] = Secret(value)
	}
	return out
}

// address reads the address of a server.
func (m members) address(name string, form textForm) string {
	s := m.text(name, true, form)
	if u, err := url.Parse(s); m.has(name) && (err != nil || u.Hostname() == "") {
		m.r.fail(m.at(name), "must be the address of a server")
	}
	return s
}

// memberOf returns a member of the object raw, as it was written on one line. Of two members with one name it is the
// last, as in schema.Parse.
func memberOf(raw []byte, name string) json.RawMessage {
	var all map[string]json.RawMessage
	if json.Unmarshal(raw, &all) != nil {
		return nil
	}
	return compact(all[name])
}

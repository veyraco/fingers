package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/local/mcp"
	"github.com/veyraco/fingers/local/signin"
	"github.com/veyraco/fingers/port"
	"github.com/veyraco/fingers/rpc"
)

// config is what the program is told: the file of -config, and above it the flags. Nothing else is looked for. There is no
// folder of settings, no extension and no package (FX-31).
type config struct {
	// Models is the catalogue: the models that a run can ask, and their prices. run and chat take the first one when -model
	// names none.
	Models   []model `json:"models"`
	ToolHost string  `json:"tool_host"` // the program that runs the seven tools
	WorkDir  string  `json:"work_dir"`  // run and chat: the folder that they work in; empty: the current one
	Env      string  `json:"env"`       // the environment in the log lines of the managed mode
	Shell    string  `json:"shell"`     // the program that runs commands; empty: bash
	Saver    bool    `json:"saver"`     // save tokens with ee/saving
	// CredentialsFile keeps the sign-in of a plan in a file instead of the keychain. Only the person asks for it.
	CredentialsFile string `json:"credentials_file"`
	// MCPServers are tool servers that the person adds, for run and chat only (local/mcp). None: the program starts none.
	MCPServers []mcp.Server `json:"mcp_servers"`
	file       string       // the settings file of -config

	// The limits of run and chat; zero and empty mean none. The managed mode takes its limits from configure.
	MaxTime  string  `json:"max_time"`        // the longest time from the first message on, such as "10m"
	MaxCost  float64 `json:"max_cost_usd"`    // US dollars, at the prices of the settings
	MaxCalls int64   `json:"max_model_calls"` // calls of the model, those for a summary among them
	limits   rpc.Limits

	// ModelIdle is how long run and chat let a model say nothing before the try counts as broken, such as "10m"; empty:
	// 120 s. It holds for the answers and for the calls that write a summary (engine.Idle).
	ModelIdle string        `json:"model_idle"`
	idle      time.Duration // ModelIdle as check read it; zero: the engine's own 120 s

	plan *signin.Client // the sign-in, when the chosen model uses it

	model    string   // run and chat: "<provider>/<id>"
	pictures []string // run: the files of -picture, in their order
	session  string   // run and chat: the session file; it is carried on when it exists. Empty: none stays
	json     bool     // run: the events as JSON lines
	debug    bool     // rpc: log every model request
	managed  bool     // rpc
	out      string   // session export
	// unattended is the word of the person that no tool call is asked about. It is a flag and no setting of the file, so that it
	// is said at every start.
	unattended bool
	selfCheck  bool // run and chat: the model checks its work once before the end
	// effort is the level of -effort, for run and chat; empty: the flag was not given.
	effort string
	rest   []string
}

// model is one model of the catalogue. It names the variable with the key and never holds the key.
type model struct {
	Provider       string `json:"provider"`
	ID             string `json:"id"`
	Name           string `json:"name"`
	Family         string `json:"family"`
	BaseURL        string `json:"base_url"` // the managed mode takes the address of the credentials
	KeyEnv         string `json:"key_env"`  // not used in the managed mode
	Window         uint32 `json:"window"`
	MaxOutput      uint32 `json:"max_output"`
	CompactAt      uint32 `json:"compact_at"`
	MaxTokensField string `json:"max_tokens_field"` // openai_chat only; empty: max_completion_tokens
	SignIn         string `json:"sign_in"`          // "chatgpt": the plan of the signed-in person, and no key
	// AdaptiveThinking says that an anthropic_messages model takes an effort instead of a token budget for thinking.
	AdaptiveThinking bool `json:"adaptive_thinking"`
	// Effort is the level of effort of run and chat: one of port.Efforts; empty leaves it to the provider. The flag
	// -effort and the level that a session keeps come before it. The managed mode takes the level that it is told.
	Effort string   `json:"effort"`
	Images bool     `json:"images"` // the model takes pictures
	Cost   rpc.Cost `json:"cost"`   // list prices, US dollars for a million tokens; zero: not known
}

const usage = `Fingers runs an agent on this machine.

  fingers run [flags] <task>            one task to its end; the answer goes to standard output
  fingers run -json [flags] <task>      the same, with every event as a line of JSON
  fingers chat [flags]                  a conversation, one line at a time; what is typed while the agent works steers it
  fingers login                         sign in with your ChatGPT plan, in the browser
  fingers status                        whether you are signed in, and where that is kept
  fingers logout [-forget]              end the sign-in at the provider and here
  fingers rpc -managed [flags]          another program leads the agent over standard input and output
  fingers session show <file>           the conversation of a session file
  fingers session export [-out <file>] <file>
                                        a clean session file of the newest version
  fingers version

run takes pictures with -picture <file>, which can be repeated. In chat the line /picture <file> adds one to the next
message. Only a model whose settings say "images": true takes them.

run and chat use the tool servers that the setting "mcp_servers" of the file of -config names, and no other ones
(docs/built/FX-152.md). Every call of them waits for a yes as a command does.

With -effort, run and chat say how hard the model thinks; a session file keeps the level until the flag is given again.

With -model-idle, run and chat wait longer, or less long, than 120 s for a model that says nothing.

With -check, run and chat send the model back once before the end, to check its work against what was asked.

run and chat take limits: -max-time, -max-cost and -max-calls. The session file is kept when one is reached. In chat a
limit counts for the whole session.

Exit codes: 0, 1 when something failed, 2 when the command line or the settings are wrong, and 3 when a limit ended run or chat.

fingers <command> -h names the flags of a command.
`

// errUsage marks an error in what the program was told, so that it ends with the exit code for that.
var errUsage = errors.New("see fingers -h")

func wrong(format string, args ...any) error {
	return fmt.Errorf("%s (%w)", fmt.Sprintf(format, args...), errUsage)
}

// readConfig reads the flags of a command, and below them the file.
func readConfig(command string, args []string, errs io.Writer) (config, error) {
	c := config{Saver: true}
	fs := flag.NewFlagSet("fingers "+command, flag.ContinueOnError)
	fs.SetOutput(errs)
	file := ""
	if command == "session export" {
		fs.StringVar(&c.out, "out", "", "the file to write; it must not exist. Empty: standard output")
	} else if command != "session show" {
		fs.StringVar(&file, "config", "", "a JSON file with the settings; a flag that is given wins")
		fs.StringVar(&c.ToolHost, "tool-host", "", "the program that runs the tools (fingers-toolhost)")
		fs.BoolVar(&c.Saver, "saver", c.Saver, "save tokens")
	}
	switch command {
	case "run", "chat":
		fs.StringVar(&c.WorkDir, "work-dir", "", "the folder that the tools work in; empty: the current one")
		fs.StringVar(&c.model, "model", "", "<provider>/<id>; empty: the first model of the settings")
		fs.StringVar(&c.session, "session", "", "the session file; one that exists is carried on")
		fs.StringVar(&c.CredentialsFile, "credentials-file", "", "the file of the sign-in; empty: the keychain")
		fs.BoolVar(&c.unattended, "unattended", false, "WARNING: commands, writes and all other tool calls run as you, and nobody is asked")
		fs.StringVar(&c.MaxTime, "max-time", "", "end after this time from the first message on, such as 10m; empty: no limit. In chat it\n"+
			"counts for the whole session, the time that it waits for you too")
		fs.Float64Var(&c.MaxCost, "max-cost", 0, "end when the model calls cost this many US dollars, at the prices of the settings;\n"+
			"0: no limit. In chat it counts for the whole session")
		fs.Int64Var(&c.MaxCalls, "max-calls", 0, "end after this many model calls, a try that is made again among them; 0: no limit. In chat it\n"+
			"counts for the whole session")
		fs.StringVar(&c.effort, "effort", "", "the level of effort of the model: "+effortNames()+"; empty: that of the\n"+
			"session, else that of the model in the settings, else the provider's own")
		fs.StringVar(&c.ModelIdle, "model-idle", "", "ask again when the model sends nothing for this long, such as 10m; empty: 120s")
		fs.BoolVar(&c.selfCheck, "check", false, "before it ends, the model checks its work once against what was asked; costs one answer more, or more")
		if command == "run" {
			fs.BoolVar(&c.json, "json", false, "write every event as a line of JSON")
			fs.Func("picture", "a file with a picture that goes with the task: PNG, JPEG, GIF or WebP; can be given more than once",
				func(path string) error { c.pictures = append(c.pictures, path); return nil })
		}
	case "rpc":
		fs.BoolVar(&c.managed, "managed", false, "the managed mode, the only one")
		fs.BoolVar(&c.debug, "debug", false, "log every model request")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return c, err
		}
		return c, fmt.Errorf("%w (%w)", err, errUsage)
	}
	if c.file = file; file != "" {
		if err := readFile(file, &c); err != nil {
			return c, err
		}
		c.pictures = nil                       // a flag that can be repeated would add every file a second time
		if err := fs.Parse(args); err != nil { // once more, because a flag wins over the file
			return c, err
		}
	}
	c.rest = fs.Args()
	err := c.check(command) // it also completes the settings, so it comes before the return reads them
	return c, err
}

func readFile(path string, c *config) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("%w (%w)", err, errUsage)
	}
	defer f.Close()
	in := json.NewDecoder(f)
	in.DisallowUnknownFields() // a setting with a wrong name would do nothing, and nobody would see it
	if err := in.Decode(c); err != nil {
		return fmt.Errorf("%s: %w (%w)", path, err, errUsage)
	}
	return nil
}

// variable is the form of the name of an environment variable. A key that somebody wrote in its place seldom has it.
var variable = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// check refuses what cannot work. No message holds the value of key_env.
func (c *config) check(command string) error {
	if strings.HasPrefix(command, "session") {
		if len(c.rest) != 1 {
			return wrong("name one session file")
		}
		return nil
	}
	if c.effort != "" && !slices.Contains(port.Efforts, c.effort) {
		return wrong("the level of -effort is %s", effortNames())
	}
	if command == "run" && strings.TrimSpace(strings.Join(c.rest, " ")) == "" {
		return wrong("a run needs a task")
	}
	if command != "run" && len(c.rest) > 0 {
		return wrong("%s takes no argument", command)
	}
	if command == "rpc" && !c.managed {
		return wrong("rpc needs the flag -managed: there is no other mode")
	}
	if c.ToolHost == "" {
		return wrong("the setting tool_host is missing")
	}
	if len(c.Models) == 0 {
		return wrong("the settings name no model")
	}
	names := map[string]bool{}
	for i, m := range c.Models {
		name := m.Provider + "/" + m.ID
		if m.SignIn != "" {
			if err := checkSignIn(command, name, &m); err != nil {
				return err
			}
			c.Models[i] = m
		}
		switch {
		case m.Provider == "" || m.ID == "":
			return wrong("model %d needs provider and id", i+1)
		case strings.Contains(m.Provider, "/"): // the first one ends the provider in -model
			return wrong("the provider %q must not hold a /", m.Provider)
		case names[name]:
			return wrong("the model %s is there twice", name)
		case families[m.Family] == nil:
			return wrong("the family of %s is %s, %s or %s", name, dialect.OpenAIChat, dialect.AnthropicMessages, openairesponses.Name)
		case m.Window == 0 || m.MaxOutput == 0:
			return wrong("the model %s needs window and max_output, in tokens", name)
		case command != "rpc" && m.BaseURL == "":
			return wrong("the model %s needs base_url", name)
		case m.KeyEnv != "" && !variable.MatchString(m.KeyEnv):
			return wrong("key_env of %s is the name of an environment variable, in capital letters, and never the key itself", name)
		case m.Effort != "" && !slices.Contains(port.Efforts, m.Effort):
			return wrong("the effort of %s is %s", name, effortNames())
		default:
			names[name] = true
		}
	}
	if c.model != "" && !names[c.model] {
		return wrong("the settings have no model %q", c.model)
	}
	if err := c.checkPlanHost(command); err != nil {
		return err
	}
	if err := c.checkLimits(command); err != nil {
		return err
	}
	if err := c.checkIdle(command); err != nil {
		return err
	}
	if err := c.checkPictures(); err != nil {
		return err
	}
	dir, err := filepath.Abs(c.WorkDir) // empty is the current folder
	if c.WorkDir = dir; err != nil {
		return err
	}
	return c.checkServers(command)
}

// checkServers refuses tool servers where there are none: in the managed mode, and from a settings file in the folder of
// the work.
func (c *config) checkServers(command string) error {
	if len(c.MCPServers) == 0 {
		return nil
	}
	if command == "rpc" {
		return wrong("mcp_servers are tool servers of run and chat; the managed mode starts none")
	}
	keys := make([]string, 0, len(c.Models))
	for _, m := range c.Models {
		keys = append(keys, m.KeyEnv)
	}
	if err := mcp.Check(c.MCPServers, keys); err != nil {
		return wrong("%v", err)
	}
	if err := mcp.CheckFile(c.file, c.WorkDir); err != nil {
		return wrong("%v", err)
	}
	return nil
}

// checkIdle reads the limit on the silence of a model. Zero is refused and not read as "no limit": a stream that never
// says a byte again would hold the run for ever.
func (c *config) checkIdle(command string) error {
	if c.ModelIdle == "" {
		return nil
	}
	if command == "rpc" {
		return wrong("model_idle is a setting of run and chat; the managed mode keeps 120s")
	}
	var err error
	if c.idle, err = time.ParseDuration(c.ModelIdle); err != nil || c.idle <= 0 {
		return wrong("the time %q that a model may say nothing is not a time above 0, such as 120s or 10m", c.ModelIdle)
	}
	return nil
}

// checkPictures refuses pictures for a model that takes none, and too many of them. The files are read later.
func (c *config) checkPictures() error {
	if len(c.pictures) == 0 {
		return nil
	}
	if len(c.pictures) > maxPictures {
		return wrong("one task takes at most %d pictures", maxPictures)
	}
	if err := takesPictures(c.chosen()); err != nil {
		return wrong("%v", err)
	}
	return nil
}

// chosen is the model of run and chat: the one of -model, else the first one.
func (c *config) chosen() model {
	if c.model == "" {
		return c.Models[0]
	}
	provider, id, _ := strings.Cut(c.model, "/") // an id can hold more of them, a provider cannot
	m, _ := c.find(provider, id)
	return m
}

// checkLimits reads the limits. A limit of the cost needs the price of the model: a call without one would count as nothing,
// and the limit would never be reached.
func (c *config) checkLimits(command string) error {
	if command == "rpc" {
		if c.MaxTime != "" || c.MaxCost != 0 || c.MaxCalls != 0 {
			return wrong("max_time, max_cost_usd and max_model_calls are limits of run and chat; in the managed mode configure sets them")
		}
		return nil
	}
	var longest time.Duration
	if c.MaxTime != "" {
		var err error
		if longest, err = time.ParseDuration(c.MaxTime); err != nil || longest < 0 {
			return wrong("the longest time %q is not a time such as 90s, 10m or 2h", c.MaxTime)
		}
	}
	if !(c.MaxCost >= 0) || math.IsInf(c.MaxCost, 1) { // not a number too
		return wrong("the limit of the cost is an amount in US dollars, 0 or more")
	}
	if c.MaxCalls < 0 {
		return wrong("the limit of the model calls is 0 or more")
	}
	if c.MaxCost > 0 {
		m := c.chosen()
		if m.Cost.Input <= 0 || m.Cost.Output <= 0 {
			return wrong("the cost cannot be limited: the settings give no price for %s/%s. Give cost.input and cost.output of "+
				"the model, or limit the model calls with -max-calls", m.Provider, m.ID)
		}
	}
	c.limits = rpc.Limits{Duration: longest, CostUSD: c.MaxCost, Turns: c.MaxCalls}
	return nil
}

// find looks up a model of the catalogue.
func (c *config) find(provider, id string) (model, bool) {
	i := slices.IndexFunc(c.Models, func(m model) bool { return m.Provider == provider && m.ID == id })
	if i < 0 {
		return model{}, false
	}
	return c.Models[i], true
}

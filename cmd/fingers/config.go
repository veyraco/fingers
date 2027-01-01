package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/veyraco/fingers/dialect"
	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/local/signin"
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

	plan *signin.Client // the sign-in, when the chosen model uses it

	model   string // run and chat: "<provider>/<id>"
	session string // run and chat: the session file; it is carried on when it exists. Empty: none stays
	json    bool   // run: the events as JSON lines
	debug   bool   // rpc: log every model request
	managed bool   // rpc
	out     string // session export
	// unattended is the word of the person that no tool call is asked about. It is a flag and no setting of the file, so that it
	// is said at every start.
	unattended bool
	rest       []string
}

// model is one model of the catalogue. It names the variable with the key and never holds the key.
type model struct {
	Provider       string   `json:"provider"`
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Family         string   `json:"family"`
	BaseURL        string   `json:"base_url"` // the managed mode takes the address of the credentials
	KeyEnv         string   `json:"key_env"`  // not used in the managed mode
	Window         uint32   `json:"window"`
	MaxOutput      uint32   `json:"max_output"`
	CompactAt      uint32   `json:"compact_at"`
	MaxTokensField string   `json:"max_tokens_field"` // openai_chat only; empty: max_completion_tokens
	SignIn         string   `json:"sign_in"`          // "chatgpt": the plan of the signed-in person, and no key
	// AdaptiveThinking says that an anthropic_messages model takes an effort instead of a token budget for thinking.
	AdaptiveThinking bool `json:"adaptive_thinking"`
	// Effort is the thinking level of run and chat: low, medium, high, xhigh or max; empty leaves it to the provider. The
	// managed mode takes the level that it is told.
	Effort string `json:"effort"`
	Cost           rpc.Cost `json:"cost"`             // list prices, US dollars for a million tokens; zero: not known
}

const usage = `Fingers runs an agent on this machine.

  fingers run [flags] <task>            one task to its end; the answer goes to standard output
  fingers run -json [flags] <task>      the same, with every event as a line of JSON
  fingers chat [flags]                  a conversation, one line at a time
  fingers login                         sign in with your ChatGPT plan, in the browser
  fingers status                        whether you are signed in, and where that is kept
  fingers logout [-forget]              end the sign-in at the provider and here
  fingers rpc -managed [flags]          another program leads the agent over standard input and output
  fingers session show <file>           the conversation of a session file
  fingers session export [-out <file>] <file>
                                        a clean session file of the newest version
  fingers version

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
		if command == "run" {
			fs.BoolVar(&c.json, "json", false, "write every event as a line of JSON")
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
	if file != "" {
		if err := readFile(file, &c); err != nil {
			return c, err
		}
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
		case !slices.Contains([]string{"", "low", "medium", "high", "xhigh", "max"}, m.Effort):
			return wrong("the effort of %s is low, medium, high, xhigh or max", name)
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
	dir, err := filepath.Abs(c.WorkDir) // empty is the current folder
	c.WorkDir = dir
	return err
}

// find looks up a model of the catalogue.
func (c *config) find(provider, id string) (model, bool) {
	i := slices.IndexFunc(c.Models, func(m model) bool { return m.Provider == provider && m.ID == id })
	if i < 0 {
		return model{}, false
	}
	return c.Models[i], true
}

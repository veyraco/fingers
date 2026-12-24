package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strings"

	"github.com/veyraco/fingers/dialect"
)

// The values of config.Ports.
const (
	portsFake  = "fake"
	portsLocal = "local"
)

// storeMemory is the only run store of this program.
const storeMemory = "memory"

// config is what the program is told. The file of -config holds the exported fields as JSON; a flag that is given wins.
type config struct {
	Ports  string `json:"ports"`
	Store  string `json:"store"`
	Listen string `json:"listen"`
	Health string `json:"health"`
	Zone   string `json:"zone"`
	Shards uint   `json:"shards"` // 0: 64 with fake ports. A run with local ports has one shard
	Turns  int    `json:"turns"`  // 0: the default of the engine
	Order  string `json:"order"`
	// Saver switches the token saver of ee/saving. Without it a run costs what it costs with compaction alone, which is what
	// the saver is compared with.
	Saver bool `json:"saver"`

	// The rest is for local ports.
	Connection connection `json:"connection"`
	ToolHost   string     `json:"tool_host"` // the program that runs the seven tools
	WorkDir    string     `json:"work_dir"`  // the folder that they work in
	Session    string     `json:"session"`   // the session file that stays of the run; it must not exist. Empty: none

	trial, once, version bool
	// unattended is the word of the person that no tool call is asked about. It is a flag and no setting of the file, so that it
	// is said at every start.
	unattended bool
}

// connection is the model of a run with local ports. It names the variable with the key and never holds the key.
type connection struct {
	Family         string `json:"family"`
	BaseURL        string `json:"base_url"`
	KeyEnv         string `json:"key_env"`
	Model          string `json:"model"`
	Window         uint32 `json:"window"`
	MaxOutput      uint32 `json:"max_output"`
	CompactAt      uint32 `json:"compact_at"`
	MaxTokensField string `json:"max_tokens_field"` // openai_chat only; empty: max_completion_tokens
}

// readConfig reads the flags, and below them the file.
func readConfig(args []string, errs io.Writer) (config, error) {
	c := config{Ports: portsFake, Store: storeMemory, Listen: "127.0.0.1:7420", Health: "127.0.0.1:7421", Saver: true}
	fs := flag.NewFlagSet("fingers-dev", flag.ContinueOnError)
	fs.SetOutput(errs)
	file := fs.String("config", "", "a JSON file with the settings; a flag that is given wins")
	fs.StringVar(&c.Ports, "ports", c.Ports, "fake or local")
	fs.StringVar(&c.Store, "store", c.Store, "the run store; only memory")
	fs.StringVar(&c.Listen, "listen", c.Listen, "the address of the service, on this machine")
	fs.StringVar(&c.Health, "health", c.Health, "the address of /livez and /readyz, on this machine")
	fs.StringVar(&c.Order, "order", c.Order, "what the agent is asked to do")
	fs.BoolVar(&c.Saver, "saver", c.Saver, "save tokens with ee/saving")
	fs.BoolVar(&c.trial, "trial", false, "run a scripted job with fake ports to its end")
	fs.BoolVar(&c.once, "once", false, "end when the run has ended")
	fs.BoolVar(&c.unattended, "unattended", false, "needed for local ports. WARNING: every tool call that the model asks for runs, "+
		"and nobody is asked. A command runs as you, with your files and the network, and outside Linux it can read the key of the "+
		"model from this program")
	fs.BoolVar(&c.version, "version", false, "print the version")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() > 0 {
		return c, fmt.Errorf("there is no argument %q", fs.Arg(0))
	}
	if *file != "" {
		if err := readFile(*file, &c); err != nil {
			return c, err
		}
		if err := fs.Parse(args); err != nil { // once more, because a flag wins over the file
			return c, err
		}
	}
	return c, c.check()
}

func readFile(path string, c *config) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	in := json.NewDecoder(f)
	in.DisallowUnknownFields() // a setting with a wrong name would do nothing, and nobody would see it
	if err := in.Decode(c); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// variable is the form of the name of an environment variable. A key that somebody wrote in its place seldom has it.
var variable = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// check refuses what this program must not do, and what cannot work. No message holds the value of key_env.
func (c *config) check() error {
	if c.Store != storeMemory {
		return fmt.Errorf("the run store %q is refused: fingers-dev is for trying the engine, and only works on a store in memory. "+
			"Leases that other copies use belong to a production build", c.Store)
	}
	for _, address := range [...]string{c.Listen, c.Health} {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return fmt.Errorf("the address %q: %w", address, err)
		}
		if !loopback(host) {
			return fmt.Errorf("the address %q is refused: fingers-dev knows no callers, so it listens on this machine only", address)
		}
	}
	if c.Shards > 1<<15 {
		return errors.New("there are at most 32768 shards")
	}
	switch c.Ports {
	case portsFake:
		return nil
	case portsLocal:
		return c.checkLocal()
	}
	return fmt.Errorf("ports are %s or %s, not %q", portsFake, portsLocal, c.Ports)
}

func (c *config) checkLocal() error {
	switch m := c.Connection; {
	case c.trial:
		return errors.New("the trial has fake ports")
	case c.Shards > 1:
		return errors.New("a run with local ports has one shard")
	case !c.unattended:
		return errors.New("local ports need the flag -unattended: every tool call of the model runs as you, with your files and the " +
			"network, and nobody is asked")
	case strings.TrimSpace(c.Order) == "":
		return errors.New("a run with local ports needs an order")
	case c.ToolHost == "" || c.WorkDir == "":
		return errors.New("local ports need tool_host and work_dir")
	case m.Family != dialect.OpenAIChat && m.Family != dialect.AnthropicMessages:
		return fmt.Errorf("the family of the connection is %s or %s, not %q", dialect.OpenAIChat, dialect.AnthropicMessages, m.Family)
	case m.BaseURL == "" || m.Model == "":
		return errors.New("the connection needs base_url and model")
	case m.Window == 0 || m.MaxOutput == 0:
		return errors.New("the connection needs window and max_output, in tokens")
	case m.KeyEnv != "" && !variable.MatchString(m.KeyEnv):
		return errors.New("key_env is the name of an environment variable, in capital letters, and never the key itself")
	}
	return nil
}

// loopback reports whether a host always means this machine.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil && ip.IsLoopback()
}

package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/veyraco/fingers/dialect/openairesponses"
	"github.com/veyraco/fingers/local/signin"
)

// signInPlan is the value of the setting sign_in. Other providers of plans document no sign-in for a program like this one:
// they take an API key.
const signInPlan = "chatgpt"

// sameUser is told at every sign-in: no way of keeping holds against a command of the same user.
const sameUser = "A command that the model runs on this computer runs as your user, so it can read this sign-in where it is kept " +
	"(the entry of the keychain, or the file). Only a sandbox is a stronger wall."

// openSignIn opens the sign-in over the file that the person named, or over the keychain of the system.
func openSignIn(credentialsFile, workDir string) (*signin.Client, error) {
	var store signin.Store
	var err error
	if credentialsFile != "" {
		store, err = signin.NewFileStore(credentialsFile, cmp.Or(workDir, "."))
	} else {
		store, err = signin.NewKeychainStore()
	}
	if err != nil {
		return nil, err
	}
	return signin.New(store, version), nil
}

// checkSignIn checks and completes a model of a plan.
func checkSignIn(command, name string, m *model) error {
	resource := signin.ChatGPT().Resource
	switch {
	case command == "rpc":
		return wrong("the managed mode takes the credentials of its caller: %s cannot use sign_in", name)
	case m.SignIn != signInPlan:
		return wrong("sign_in of %s is %s; every other provider takes an API key", name, signInPlan)
	case m.Family != openairesponses.Name:
		return wrong("the family of %s is %s, because it uses sign_in", name, openairesponses.Name)
	case m.KeyEnv != "":
		return wrong("%s uses sign_in and takes no key_env", name)
	case m.BaseURL != "" && m.BaseURL != resource:
		return wrong("the base_url of %s is %s or empty, because it uses sign_in", name, resource)
	}
	m.BaseURL = resource
	return nil
}

// planHost reports whether an address is one that serves the keys of a plan and not those of the usual API: Kimi Code, whose
// pages give https://api.kimi.ai/coding/v1 and, for China, https://api.kimi.com/coding/v1. Such a key is for a person who
// is there, so it works in fingers chat alone.
func planHost(address string) bool {
	u, err := url.Parse(address)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host == "api.kimi.ai" || host == "api.kimi.com"
}

// checkPlanHost refuses the key of a plan where nobody may be there.
func (c *config) checkPlanHost(command string) error {
	m := c.Models[0]
	if c.model != "" {
		provider, id, _ := strings.Cut(c.model, "/")
		m, _ = c.find(provider, id)
	}
	switch {
	case !planHost(m.BaseURL):
	case false && command == "run":
		return wrong("the key of this plan is not for fingers run, only for fingers chat with a person present")
	case command == "chat" && c.unattended:
		return wrong("the key of this plan is not for -unattended")
	}
	return nil
}

// signInCommand is login, status and logout. Nothing here needs the settings file.
func signInCommand(
	ctx context.Context, open func(string, string) (*signin.Client, error), name string, args []string, out, errs io.Writer,
) error {
	fs := flag.NewFlagSet("fingers "+name, flag.ContinueOnError)
	fs.SetOutput(errs)
	file := fs.String("credentials-file", "",
		"keep the sign-in in this file with mode 0600, outside of the folders that you work in; empty: the keychain")
	forget := false
	if name == "logout" {
		fs.BoolVar(&forget, "forget", false, "forget the registration too, to sign in with another account")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return fmt.Errorf("%w (%w)", err, errUsage)
	}
	if fs.NArg() > 0 {
		return wrong("%s takes no argument", name)
	}
	c, err := open(*file, ".")
	if err != nil {
		return err
	}
	switch name {
	case "login":
		err = c.Login(ctx, func(address string) {
			fmt.Fprintf(errs, "Continue with ChatGPT: open this address in your browser.\n\n%s\n\n", plain(address))
		})
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Signed in to ChatGPT. The sign-in is kept in %s.\n%s\n", plain(c.Store.Where()), sameUser)
	case "status":
		var s signin.Status
		if s, err = c.Status(); err != nil {
			return err
		}
		switch {
		case s.SignedIn:
			_, err = fmt.Fprintf(out, "Signed in to ChatGPT, kept in %s. The access token ends %s and is renewed by itself.\n",
				plain(s.Where), s.Expires.UTC().Format(time.RFC3339))
		default:
			_, err = fmt.Fprintf(out, "Not signed in to ChatGPT. The place of the sign-in is %s.\n", plain(s.Where))
		}
	default:
		unconfirmed, err := c.Logout(ctx, forget)
		if err != nil {
			return err
		}
		if unconfirmed {
			fmt.Fprintln(errs, "The provider did not confirm the end of the sign-in. Disconnect Fingers in the settings of ChatGPT.")
		}
		_, err = fmt.Fprintln(out, "Signed out: the tokens are removed from this computer.")
		return err
	}
	return err
}

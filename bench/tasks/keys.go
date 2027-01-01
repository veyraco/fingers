package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// A check runs code that the measured program wrote. It has no use for the key of a model, so the variables that the
// settings name in key_env are taken out of the environment of every check. The command that is measured keeps them.

// variable is the form of a name of an environment variable, as the harness takes it in its settings.
var variable = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// keyNames returns the variables that the models of a settings file name in key_env. What is no name of a variable may
// be a key that was written in the wrong place: it is refused and not repeated.
func keyNames(file string) ([]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("the settings: %w", err)
	}
	var settings struct {
		Models []struct {
			KeyEnv string `json:"key_env"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("the settings %s: %w", file, err)
	}
	var names []string
	for _, m := range settings.Models {
		if m.KeyEnv != "" {
			if !variable.MatchString(m.KeyEnv) && file == "" {
				return nil, fmt.Errorf("the settings %s: key_env must be the name of a variable, such as A_KEY", file)
			}
			names = append(names, m.KeyEnv)
		}
	}
	return names, nil
}

// configsOf returns the files that the command names with -config.
func configsOf(argv []string) []string {
	var files []string
	for i, a := range argv {
		flag, value, joined := strings.Cut(a, "=")
		switch {
		case flag != "-config" && flag != "--config":
		case joined:
			files = append(files, value)
		case i+1 < len(argv):
			files = append(files, argv[i+1])
		}
	}
	return files
}

// withheld returns the names of the key variables: those of the settings file that is given and those of the files
// that the command names with -config. Without a given file, a -config of the command that cannot be read is refused,
// so that a key does not stay in the checks unnoticed; with one, such a file is taken to be of another form.
func withheld(settings string, argv []string) ([]string, error) {
	var names []string
	if settings != "" {
		found, err := keyNames(settings)
		if err != nil {
			return nil, err
		}
		names = found
	}
	for _, file := range configsOf(argv) {
		found, err := keyNames(file)
		if err != nil && settings == "" {
			return nil, fmt.Errorf("%w; name the settings that hold key_env with -settings", err)
		}
		names = append(names, found...)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// without returns the environment without the named variables.
func without(env, names []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains(names, name)
	})
}

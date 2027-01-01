package signin

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Store keeps the one record of a sign-in (GR76).
type Store interface {
	// Load returns the record; nil and no error: there is none.
	Load() ([]byte, error)
	// Save replaces the record. The old one stays whole until the new one is.
	Save([]byte) error
	// Lock makes the caller the only writer, also among processes, until it calls unlock.
	Lock() (unlock func(), err error)
	// Where names the place for a person.
	Where() string
}

// fileChoice is what a person is told where there is no keychain.
const fileChoice = "to keep the sign-in in a file with mode 0600 instead, name one outside of the work folder with -credentials-file"

// lockFile takes an exclusive lock on a file, which it makes when it is not there. It never follows a link.
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("signin: the lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("signin: the lock: %w", err)
	}
	return func() { _ = f.Close() }, nil
}

// file is the store in one file.
type file struct {
	path string

	mu   sync.Mutex
	seen fs.FileInfo // the file at the last call of changed
}

// sameFile says whether two infos are of one file. A test replaces it: the disks of CI do not ignore case.
var sameFile = os.SameFile

// under reports whether path, or a folder above it that exists, is the folder work. It compares the files and not their
// names: a disk that ignores case has more than one name for a folder.
func under(path string, work fs.FileInfo) bool {
	for p := path; ; p = filepath.Dir(p) {
		if info, err := os.Stat(p); err == nil && sameFile(info, work) {
			return true
		}
		if p == filepath.Dir(p) {
			return false
		}
	}
}

// NewFileStore returns the store in the file path, for a person who asks for it. The file is never inside the work folder,
// never reached through a link, and only its owner can read it.
func NewFileStore(path, workDir string) (Store, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("signin: the credentials file: %w", err)
	}
	work, err := filepath.Abs(workDir)
	if err == nil {
		work, err = filepath.EvalSymlinks(work)
	}
	var workInfo fs.FileInfo
	if err == nil {
		workInfo, err = os.Stat(work)
	}
	if err != nil {
		return nil, fmt.Errorf("signin: the work folder: %w", err)
	}
	if err := noLink(path); err != nil {
		return nil, err
	}
	rel, err := filepath.Rel(work, path)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, "../") || under(path, workInfo) {
		return nil, errors.New("signin: the credentials file must not be inside the work folder")
	}
	f := &file{path: path}
	return f, f.check()
}

// changed reports whether the file is another one, or was written, since the last call. Another program renews so, and
// Hide reads the record again then.
func (f *file) changed() bool {
	info, err := os.Lstat(f.path)
	if err != nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	same := f.seen != nil && os.SameFile(f.seen, info) && f.seen.ModTime().Equal(info.ModTime()) && f.seen.Size() == info.Size()
	f.seen = info
	return !same
}

// noLink refuses a path of which a part that exists is a link.
func noLink(path string) error {
	for p := path; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fmt.Errorf("signin: the credentials file: %w", err)
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("signin: the credentials file must not be reached through a link: %s is one", p)
		}
		if p == filepath.Dir(p) {
			return nil
		}
	}
}

// check refuses a folder that others can write, and a file that is not a plain one of this user alone.
func (f *file) check() error {
	if err := noLink(f.path); err != nil {
		return err
	}
	if info, err := os.Lstat(filepath.Dir(f.path)); err == nil && info.Mode().Perm()&0o022 != 0 {
		return errors.New("signin: others can write in the folder of the credentials file")
	}
	info, err := os.Lstat(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("signin: the credentials file: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case !info.Mode().IsRegular() || !ok || uint64(st.Nlink) != 1:
		return errors.New("signin: the credentials file is a link or no plain file")
	case info.Mode().Perm()&0o077 != 0 || int(st.Uid) != os.Getuid():
		return errors.New("signin: the credentials file must belong to you with mode 0600")
	}
	return nil
}

// Load implements Store.
func (f *file) Load() ([]byte, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// Save implements Store: a new file of mode 0600 takes the name of the old one in one step.
func (f *file) Save(data []byte) (err error) {
	if err := f.check(); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".signin-*") // mode 0600
	if err != nil {
		return fmt.Errorf("signin: write the credentials file: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // it has its new name after a success
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("signin: write the credentials file: %w", err)
	}
	return os.Rename(tmp.Name(), f.path)
}

// Lock implements Store.
func (f *file) Lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return nil, fmt.Errorf("signin: the folder of the credentials file: %w", err)
	}
	if err := f.check(); err != nil {
		return nil, err
	}
	return lockFile(f.path + ".lock")
}

// Where implements Store.
func (f *file) Where() string { return "the file " + f.path }

// commandRun runs a program of the system with a closed environment. code is its exit status.
type commandRun func(stdin []byte, path string, args ...string) (stdout []byte, code int, stderr string, err error)

// keychainVariables are all that the keychain programs get.
var keychainVariables = []string{"HOME", "USER", "LOGNAME", "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR", "DISPLAY"}

// keychainEnvironment returns the whole environment of a keychain program: those of keychainVariables that are set.
func keychainEnvironment() []string {
	env := []string{} // not nil: a program with a nil environment gets all of ours
	for _, name := range keychainVariables {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

func runCommand(stdin []byte, path string, args ...string) ([]byte, int, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute) // a person may have to unlock it
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = keychainEnvironment()
	var out, errs bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(stdin), &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.Bytes(), exit.ExitCode(), errs.String(), nil
	}
	return out.Bytes(), 0, errs.String(), err
}

// items are the entries of a keychain, by account. A value is never in the arguments of a command.
type items interface {
	get(account string) (value string, found bool, err error)
	set(account, value string) error
	delete(account string) error
}

const service = "fingers"

// mac is the keychain of macOS, through /usr/bin/security.
type mac struct {
	run  commandRun
	path string
}

func (m mac) get(account string) (string, bool, error) {
	out, code, _, err := m.run(nil, m.path, "find-generic-password", "-s", service, "-a", account, "-w")
	switch {
	case err != nil:
		return "", false, err
	case code == 44: // there is no such item
		return "", false, nil
	case code != 0:
		return "", false, fmt.Errorf("the program security ended with %d", code)
	}
	return strings.TrimSuffix(string(out), "\n"), true, nil
}

// set writes the command to the standard input of "security -i". The value is base64 and needs no quotes.
func (m mac) set(account, value string) error {
	line := "add-generic-password -U -s " + service + " -a " + account + " -w " + value + "\n"
	_, code, _, err := m.run([]byte(line), m.path, "-i")
	if err == nil && code != 0 {
		err = fmt.Errorf("the program security ended with %d", code)
	}
	return err
}

func (m mac) delete(account string) error {
	_, code, _, err := m.run(nil, m.path, "delete-generic-password", "-s", service, "-a", account)
	if err == nil && code != 0 && code != 44 { // 44: there is no such item
		err = fmt.Errorf("the program security ended with %d", code)
	}
	return err
}

// secretService is the keyring of a Linux desktop, through secret-tool, which reads a value from its standard input.
type secretService struct {
	run  commandRun
	path string
}

func (s secretService) get(account string) (string, bool, error) {
	out, code, errs, err := s.run(nil, s.path, "lookup", "service", service, "account", account)
	switch {
	case err != nil:
		return "", false, err
	case code == 1 && strings.TrimSpace(errs) == "":
		return "", false, nil
	case code != 0:
		return "", false, fmt.Errorf("secret-tool found no secret service (it ended with %d)", code)
	}
	return strings.TrimSuffix(string(out), "\n"), true, nil
}

func (s secretService) set(account, value string) error {
	_, code, _, err := s.run([]byte(value), s.path, "store", "--label=Fingers", "service", service, "account", account)
	if err == nil && code != 0 {
		err = fmt.Errorf("secret-tool ended with %d", code)
	}
	return err
}

func (s secretService) delete(account string) error {
	_, code, errs, err := s.run(nil, s.path, "clear", "service", service, "account", account)
	if err == nil && code != 0 && (code != 1 || strings.TrimSpace(errs) != "") { // 1 without words: no such item
		err = fmt.Errorf("secret-tool ended with %d", code)
	}
	return err
}

// chunk is the most that one item holds: "security -i" reads lines of at most 4096 bytes.
const chunk = 1500

// shortest is the length below which a part of an entry is not hidden: a last part of a few characters is the end of the
// record, and taking it out would alter ordinary text.
const shortest = 16

// keychain keeps a record as base64 in some items and names them in one head item, "v1:<generation>:<count>". A new
// record is written beside the old one; the head moves when every part of it reads back.
type keychain struct {
	items items
	lock  string

	mu    sync.Mutex
	parts []string // what has been in the items, for Hide
	left  []string // the accounts of entries that could not be deleted, for a sign-out
}

// NewKeychainStore returns the store in the keychain of the system: on macOS the login keychain, on Linux the secret
// service. Where there is none it refuses and names the file as the choice.
func NewKeychainStore() (Store, error) {
	var found items
	switch runtime.GOOS {
	case "darwin":
		found = mac{runCommand, "/usr/bin/security"}
	case "linux":
		for _, path := range []string{"/usr/bin/secret-tool", "/usr/local/bin/secret-tool", "/run/current-system/sw/bin/secret-tool"} {
			if _, err := os.Stat(path); err == nil {
				found = secretService{runCommand, path}
				break
			}
		}
	}
	if found == nil {
		return nil, errors.New("signin: there is no keychain on this system (Linux needs secret-tool); " + fileChoice)
	}
	dir, err := configDir()
	if err != nil {
		return nil, err
	}
	return &keychain{items: found, lock: filepath.Join(dir, "signin.lock")}, nil
}

func configDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("signin: %w", err)
	}
	return filepath.Join(dir, "fingers"), nil
}

// Places returns the folders and files that no file tool may touch: those of the keychains, of the lock, and the file.
func Places(credentialsFile string) []string {
	var out []string
	if dir, err := configDir(); err == nil {
		out = append(out, dir)
	}
	if home, err := os.UserHomeDir(); err == nil {
		out = append(out, filepath.Join(home, "Library", "Keychains"), filepath.Join(home, ".local", "share", "keyrings"))
	}
	if path, err := filepath.Abs(credentialsFile); err == nil && credentialsFile != "" {
		out = append(out, path, path+".lock")
	}
	return out
}

func (k *keychain) failed(err error) error {
	return fmt.Errorf("signin: the keychain cannot be used: %w; %s", err, fileChoice)
}

func (k *keychain) keepOut(value string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(value) >= shortest && !slices.Contains(k.parts, value) {
		k.parts = append(k.parts, value)
	}
}

func (k *keychain) stored() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.parts)
}

// remove deletes entries that nothing names. One that stays is remembered: it does not fail a renewal, and a sign-out
// tells of it.
func (k *keychain) remove(generation string, count int) {
	for i := range count {
		if err := k.items.delete(part(generation, i)); err != nil {
			k.mu.Lock()
			k.left = append(k.left, part(generation, i))
			k.mu.Unlock()
		}
	}
}

func (k *keychain) leftover() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.left)
}

// head reads the head item; count 0: there is no record.
func (k *keychain) head() (generation string, count int, err error) {
	value, found, err := k.items.get("chatgpt")
	if err != nil || !found {
		return "", 0, err
	}
	parts := strings.Split(value, ":")
	if len(parts) == 3 && parts[0] == "v1" {
		if n, err := strconv.Atoi(parts[2]); err == nil && n > 0 && n <= 64 {
			return parts[1], n, nil
		}
	}
	return "", 0, errors.New("its entry is damaged")
}

func part(generation string, i int) string { return "chatgpt." + generation + "." + strconv.Itoa(i) }

// Load implements Store.
func (k *keychain) Load() ([]byte, error) {
	generation, count, err := k.head()
	if err != nil {
		return nil, k.failed(err)
	}
	var all strings.Builder
	for i := range count {
		value, found, err := k.items.get(part(generation, i))
		if err == nil && !found {
			err = errors.New("a part of its entry is missing")
		}
		if err != nil {
			return nil, k.failed(err)
		}
		k.keepOut(value)
		all.WriteString(value)
	}
	if count == 0 {
		return nil, nil
	}
	data, err := base64.StdEncoding.DecodeString(all.String())
	if err != nil {
		return nil, k.failed(errors.New("its entry is damaged"))
	}
	return data, nil
}

// Save implements Store.
func (k *keychain) Save(data []byte) error {
	old, oldCount, err := k.head()
	if err != nil {
		return k.failed(err)
	}
	generation := random()[:8]
	text := base64.StdEncoding.EncodeToString(data)
	count := 0
	write := func(account, value string) error {
		if err := k.items.set(account, value); err != nil {
			return err
		}
		// "security -i" does not end with the status of its command, so what was written is read.
		back, found, err := k.items.get(account)
		if err == nil && (!found || back != value) {
			err = errors.New("an entry was not written")
		}
		return err
	}
	for ; len(text) > 0; count++ {
		n := min(len(text), chunk)
		k.keepOut(text[:n])
		if err := write(part(generation, count), text[:n]); err != nil {
			k.remove(generation, count+1)
			return k.failed(err)
		}
		text = text[n:]
	}
	if err := write("chatgpt", "v1:"+generation+":"+strconv.Itoa(count)); err != nil {
		// The head may have moved all the same: the new parts go only when it surely names others.
		if now, _, headErr := k.head(); headErr == nil && now != generation {
			k.remove(generation, count)
		}
		return k.failed(err)
	}
	k.remove(old, oldCount)
	return nil
}

// Lock implements Store.
func (k *keychain) Lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(k.lock), 0o700); err != nil {
		return nil, fmt.Errorf("signin: %w", err)
	}
	return lockFile(k.lock)
}

// Where implements Store.
func (k *keychain) Where() string { return "the keychain of this system, under the name " + service }

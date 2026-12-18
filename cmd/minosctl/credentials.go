package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// Where `minosctl login` keeps what it saved: the directory named by
// MINOSCTL_CONFIG_DIR, or "minosctl" in the user's configuration directory
// as Go's os.UserConfigDir names it ($XDG_CONFIG_HOME or ~/.config on
// Linux, ~/Library/Application Support on macOS). The directory is 0700
// and the file in it 0600; a directory or a file others can read is
// refused, not repaired.
const configDirEnv = "MINOSCTL_CONFIG_DIR"

// savedLoginName is the one file of a login: the token together with the
// hub it was issued by, written with one rename, so that a token is never
// paired with another hub's address.
const savedLoginName = "login.json"

// maxSavedLogin is the most login.json may hold.
const maxSavedLogin = 64 << 10

// savedLogin is what login.json holds.
type savedLogin struct {
	HubURL    string    `json:"hubUrl"`
	HubCAFile string    `json:"hubCaFile,omitempty"`
	TokenID   string    `json:"tokenId"`
	ExpiresAt time.Time `json:"expiresAt"`
	Token     string    `json:"token"`
}

func configDir() (string, error) {
	if d := os.Getenv(configDirEnv); d != "" {
		return filepath.Abs(d)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no configuration directory for minosctl (%v); set %s", err, configDirEnv)
	}
	return filepath.Join(base, "minosctl"), nil
}

// privateDir checks that dir is a directory only its owner can read or
// enter; with create, it makes a missing one with mode 0700.
func privateDir(dir string, create bool) error {
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) && create {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("cannot make the directory %s", dir)
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return fmt.Errorf("cannot open the directory %s", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the directory %s can be read or entered by others (mode %04o); make it 0700", dir, fi.Mode().Perm())
	}
	return nil
}

// readSavedLogin returns what `minosctl login` saved; ok is false when
// nothing was saved. A file others can read, or one that does not hold a
// hub and a token together (an older or a damaged one), is refused: its
// token is never sent anywhere.
func readSavedLogin() (saved savedLogin, ok bool, err error) {
	dir, err := configDir()
	if err != nil {
		return savedLogin{}, false, err
	}
	path := filepath.Join(dir, savedLoginName)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return savedLogin{}, false, nil
	}
	if err := privateDir(dir, false); err != nil {
		return savedLogin{}, false, err
	}
	if err != nil || !fi.Mode().IsRegular() {
		return savedLogin{}, false, fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return savedLogin{}, false, fmt.Errorf("cannot open %s", path)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return savedLogin{}, false, fmt.Errorf("%s can be read by others or is not a regular file; run minosctl login again", path)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxSavedLogin+1))
	if err != nil || len(raw) > maxSavedLogin {
		return savedLogin{}, false, fmt.Errorf("cannot read %s", path)
	}
	if json.Unmarshal(raw, &saved) != nil || saved.HubURL == "" || !strings.HasPrefix(saved.Token, "minosd_token_") ||
		strings.ContainsAny(saved.Token, " \t\r\n") {
		return savedLogin{}, false, fmt.Errorf("%s does not hold a hub and its token together (it is damaged or from an older minosctl); run minosctl login again", path)
	}
	if base, err := hubBase(saved.HubURL); err != nil || base != saved.HubURL {
		return savedLogin{}, false, fmt.Errorf("%s names no hub address of the form https://host[:port]; run minosctl login again", path)
	}
	return saved, true, nil
}

// writePrivate writes b to path with mode 0600, through a new file in the
// same directory that replaces path at once: a reader never sees half a
// file, and a file that existed with a looser mode is not reused.
func writePrivate(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".minosctl-*")
	if err != nil {
		return fmt.Errorf("cannot write in %s", filepath.Dir(path))
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("cannot write %s", path)
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		return fmt.Errorf("cannot write %s", path)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("cannot write %s", path)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("cannot write %s", path)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("cannot write %s", path)
	}
	return nil
}

// hubFlags are how a command reaches a hub and which credential it presents.
type hubFlags struct {
	hubURL, tokenFile, caFile string
}

func (h *hubFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&h.hubURL, "hub-url", "", "the hub's `address`: https://host[:port] (default: the hub of minosctl login)")
	fs.StringVar(&h.tokenFile, "token-file", "", "`file` with a token the hub issued, mode 0600 or stricter (default: the token of minosctl login); needs --hub-url")
	fs.StringVar(&h.caFile, "hub-ca-file", "", "`file` with the CA certificate (PEM) to trust for the hub instead of the system's (default: the one given to minosctl login)")
}

// errUsage marks an error of the command line (exit 2).
type errUsage struct{ error }

// resolve returns the hub's address, the token and the CA file to use. A
// token file given on the command line goes to the hub given with it. The
// token of `minosctl login` goes only to the hub it was issued by: a
// --hub-url that names another hub is refused rather than sent that token.
func (h *hubFlags) resolve() (base, token, caFile string, err error) {
	if h.tokenFile != "" {
		if h.hubURL == "" {
			return "", "", "", errUsage{errors.New("--token-file needs --hub-url: a token is sent only to the hub named with it")}
		}
		if base, err = hubBase(h.hubURL); err != nil {
			return "", "", "", errUsage{err}
		}
		token, err = readTokenFile(h.tokenFile)
		return base, token, h.caFile, err
	}
	if h.hubURL != "" {
		if base, err = hubBase(h.hubURL); err != nil {
			return "", "", "", errUsage{err}
		}
	}
	saved, ok, err := readSavedLogin()
	if err != nil {
		return "", "", "", err
	}
	if !ok {
		return "", "", "", errUsage{errors.New("no credential: run minosctl login, or give --token-file with --hub-url")}
	}
	if base != "" && base != saved.HubURL {
		return "", "", "", errUsage{fmt.Errorf("the saved login is for %s, not %s: its token is not sent to another hub; run minosctl login --hub-url %s, or give --token-file", saved.HubURL, base, base)}
	}
	token = saved.Token
	caFile = h.caFile
	if caFile == "" {
		caFile = saved.HubCAFile
	}
	return saved.HubURL, token, caFile, nil
}

// apiClient returns a client of the hub's API that presents the credential
// of h.
func (h *hubFlags) apiClient() (*client.ClientWithResponses, string, error) {
	base, token, caFile, err := h.resolve()
	if err != nil {
		return nil, "", err
	}
	httpClient, err := hubHTTPClient(caFile)
	if err != nil {
		return nil, "", err
	}
	c, err := client.NewClientWithResponses(base, client.WithHTTPClient(httpClient),
		client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("User-Agent", "minosctl/"+version)
			return nil
		}))
	if err != nil {
		return nil, "", errors.New("cannot make a client of the hub")
	}
	return c, base, nil
}

// exitOf is the exit code of an error from resolve or apiClient.
func exitOf(err error) int {
	var u errUsage
	if errors.As(err, &u) {
		return 2
	}
	return 1
}

// commandFail returns the failure function of a command: it prints the error
// with what the other end sent made printable, and returns the code.
func commandFail(name string, stderr io.Writer) func(code int, err error) int {
	return func(code int, err error) int {
		fmt.Fprintf(stderr, "minosctl %s: %s\n", name, printable(err.Error()))
		return code
	}
}

// refusedCredential explains a 401 or a 503 of the hub, the same for every
// command.
func refusedCredential(status int) error {
	switch status {
	case http.StatusUnauthorized:
		return errors.New("the hub did not accept the token: it is not one this hub issued, or it expired or was revoked, or the user who created it is disabled or gone (401); run minosctl login again. A token given with --token-file (a CI's) is revoked when the lead of its cluster moves back to the hub: ask for a new one where the lead is set")
	case http.StatusServiceUnavailable:
		return errors.New("the hub could not check the token now, so it is neither accepted nor refused; try again later (503)")
	}
	return nil
}

//go:build !sax_core && !sax_term && !sax_vm

package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/moby/moby/client"
	"golang.org/x/term"

	"github.com/asc/sax/internal/machine"
	"github.com/asc/sax/internal/regauth"
)

const cmLoginUsage = `usage: sax cm login [REGISTRY] [-u USER] [--password-stdin] [--machine NAME]
       sax cm logout [REGISTRY]

login checks the user and password with the registry, through the
machine's engine, and saves them where the docker CLI keeps logins: its
credential helper when config.json names one, else config.json's auths
($DOCKER_CONFIG or ~/.docker; base64, not encrypted). sax cmm pull, up
and run send them when they pull from that registry. REGISTRY defaults to
Docker Hub. The password is asked for on the terminal, or read from
stdin with --password-stdin; it is never an argument.

Logins belong to the user that runs sax: for a project under a system
unit (sax cmm systemd) log in with sudo.

logout forgets the registry's login.`

// loginTimeout bounds the registry check.
const loginTimeout = time.Minute

type cmLoginArgs struct {
	logout, passwordStdin   bool
	registry, user, machine string
}

func parseCMLogin(cmd string, args []string) (cmLoginArgs, error) {
	a := cmLoginArgs{logout: cmd == "logout"}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if !a.logout {
		fs.StringVar(&a.user, "u", "", "")
		fs.StringVar(&a.user, "username", "", "")
		fs.BoolVar(&a.passwordStdin, "password-stdin", false, "")
		fs.StringVar(&a.machine, "machine", machine.DefaultName, "")
	}
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return a, err
	}
	if len(pos) > 1 {
		return a, usageError{fmt.Errorf("%s takes at most one registry, got %d", cmd, len(pos))}
	}
	if len(pos) == 1 {
		a.registry = pos[0]
	}
	if a.passwordStdin && a.user == "" {
		return a, usageError{errors.New("--password-stdin needs -u USER")}
	}
	return a, nil
}

// loginIO is where login reads and writes; tests fill it in.
type loginIO struct {
	stdin       io.Reader
	out, errOut io.Writer
	tty         bool                   // stdin is a terminal: prompts are allowed
	readSecret  func() (string, error) // reads the password without echo
}

// registryLoginer checks a login with the registry (the engine's /auth).
type registryLoginer interface {
	RegistryLogin(ctx context.Context, o client.RegistryLoginOptions) (client.RegistryLoginResult, error)
}

// loginEngine and loginStore are the engine and the login store; tests
// replace them so they never reach a machine or the user's config.
var (
	loginEngine = func(name string) (registryLoginer, error) { return cmmConnect(name) }
	loginStore  = func() (regauth.Store, error) {
		dir, err := regauth.ConfigDir()
		return regauth.Store{Dir: dir}, err
	}
)

func doCMLogin(cmd string, args []string, lio loginIO) int {
	if len(args) > 0 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(lio.out, cmLoginUsage)
		return 0
	}
	a, err := parseCMLogin(cmd, args)
	if err != nil {
		fmt.Fprintf(lio.errOut, "sax cm %s: %v\n%s\n", cmd, err, cmLoginUsage)
		return 2
	}
	run := runCMLogin
	if a.logout {
		run = runCMLogout
	}
	if err := run(a, lio); err != nil {
		fmt.Fprintf(lio.errOut, "sax cm %s: %v\n", cmd, err)
		return 1
	}
	return 0
}

// registryName is a key as people read it.
func registryName(key string) string {
	if key == regauth.HubKey {
		return "Docker Hub"
	}
	return key
}

func runCMLogin(a cmLoginArgs, lio loginIO) error {
	key := regauth.Key(a.registry)
	user, password, err := loginCredentials(a, lio)
	if err != nil {
		return err
	}
	eng, err := loginEngine(a.machine)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), loginTimeout)
	defer cancel()
	res, err := eng.RegistryLogin(ctx, client.RegistryLoginOptions{Username: user, Password: password, ServerAddress: key})
	if err != nil {
		return fmt.Errorf("login to %s failed: %w", registryName(key), err)
	}
	store, err := loginStore()
	if err != nil {
		return err
	}
	where, err := store.Save(key, user, password, res.Auth.IdentityToken)
	if err != nil {
		return fmt.Errorf("save the login: %w", err)
	}
	fmt.Fprintf(lio.out, "Login Succeeded: %s as %s\n", registryName(key), user)
	if where.Helper != "" {
		fmt.Fprintf(lio.out, "saved with docker-credential-%s\n", where.Helper)
	} else {
		fmt.Fprintf(lio.out, "saved in %s (base64-encoded, not encrypted)\n", where.Path)
	}
	return nil
}

// loginCredentials takes the user from -u or a prompt, and the password
// from stdin (--password-stdin) or a prompt without echo.
func loginCredentials(a cmLoginArgs, lio loginIO) (user, password string, err error) {
	user = a.user
	in := bufio.NewReader(lio.stdin)
	if a.passwordStdin {
		b, err := io.ReadAll(in)
		if err != nil {
			return "", "", fmt.Errorf("read the password: %w", err)
		}
		password = strings.TrimRight(string(b), "\r\n")
		if password == "" {
			return "", "", errors.New("no password on stdin")
		}
		return user, password, nil
	}
	if !lio.tty {
		return "", "", errors.New("no terminal to ask on: pass -u USER and --password-stdin")
	}
	if user == "" {
		fmt.Fprint(lio.errOut, "Username: ")
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return "", "", fmt.Errorf("read the username: %w", err)
		}
		if user = strings.TrimSpace(line); user == "" {
			return "", "", errors.New("no username")
		}
	}
	fmt.Fprint(lio.errOut, "Password: ")
	password, err = lio.readSecret()
	fmt.Fprintln(lio.errOut)
	if err != nil {
		return "", "", fmt.Errorf("read the password: %w", err)
	}
	if password == "" {
		return "", "", errors.New("no password")
	}
	return user, password, nil
}

func runCMLogout(a cmLoginArgs, lio loginIO) error {
	key := regauth.Key(a.registry)
	store, err := loginStore()
	if err != nil {
		return err
	}
	removed, err := store.Remove(key)
	if err != nil {
		return err
	}
	if removed {
		fmt.Fprintf(lio.out, "Removed the login for %s\n", registryName(key))
	} else {
		fmt.Fprintf(lio.out, "Not logged in to %s\n", registryName(key))
	}
	return nil
}

// terminalLoginIO is loginIO on the process's terminal.
func terminalLoginIO() loginIO {
	fd := int(os.Stdin.Fd())
	return loginIO{stdin: os.Stdin, out: os.Stdout, errOut: os.Stderr, tty: term.IsTerminal(fd),
		readSecret: func() (string, error) {
			b, err := term.ReadPassword(fd)
			return string(b), err
		}}
}

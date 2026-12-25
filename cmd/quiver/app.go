package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/client/apply"
	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/machine"
	"github.com/zeyrie/quiver/internal/client/paths"
	"github.com/zeyrie/quiver/internal/version"
)

// app holds everything the commands touch outside the process, so tests can run the whole CLI in a sandbox
// (fake HOME, memory keychain, httptest server, fake targets).
type app struct {
	getenv      func(string) string
	stdout      io.Writer
	stderr      io.Writer
	stdin       io.Reader
	isTTY       func() bool
	keychain    func(paths.Paths) (keychain.Store, error)
	httpClient  *http.Client
	targets     []apply.Target // nil = the registry
	openBrowser func(ctx context.Context, url string) error
	hostname    func() (string, error)
	wait        func(ctx context.Context, d time.Duration) error // enrollment polling; nil = real sleep
	clock       clock.Clock
	lookPath    func(string) (string, error) // target detection; nil = exec.LookPath
	// afterRetireRename and afterRetireLeave are the engine's crash hooks, for tests.
	afterRetireRename, afterRetireLeave func(aside string)

	jsonOut bool
	in      *bufio.Reader
	// warnedEnv is set once the warnings about ignored XDG variables were printed (once per run).
	warnedEnv bool
}

// exitError carries an exit code without printing anything more.
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

func (a *app) execute(ctx context.Context, args []string) int {
	root := a.rootCmd()
	root.SetArgs(args)
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)
	root.SetIn(a.stdin)
	if err := root.ExecuteContext(ctx); err != nil {
		var ee *exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		if a.jsonOut {
			a.printJSON(map[string]string{"error": err.Error()})
		} else {
			_, _ = fmt.Fprintln(a.stderr, "Error:", err)
		}
		return 1
	}
	return 0
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "quiver",
		Short:         "Keep this machine's AI agent setup in sync with your Quiver server",
		Version:       version.String(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().BoolVar(&a.jsonOut, "json", false, "print machine-readable JSON instead of sentences")
	root.AddCommand(a.enrollCmd(), a.syncCmd(), a.diffCmd(), a.statusCmd(), a.doctorCmd(), a.importCmd(), a.unenrollCmd())
	return root
}

// deps resolves paths from the environment and builds the machine's dependencies.
func (a *app) deps() (*machine.Deps, error) {
	p, err := paths.Resolve(a.getenv)
	if err != nil {
		return nil, err
	}
	if !a.warnedEnv {
		a.warnedEnv = true
		for _, w := range paths.Ignored(a.getenv) {
			a.warn("Warning: %s.", w) // stderr, human output only: never mixed into --json
		}
	}
	kc, err := a.keychain(p)
	if err != nil {
		return nil, err
	}
	return &machine.Deps{
		Paths:    p,
		Keychain: kc,
		HTTP:     a.httpClient,
		Targets:  a.targets,
		Clock:    a.clock,
		LookPath: a.lookPath,

		AfterRetireRename: a.afterRetireRename,
		AfterRetireLeave:  a.afterRetireLeave,
	}, nil
}

func (a *app) home() string {
	if p, err := paths.Resolve(a.getenv); err == nil {
		return p.Home
	}
	return ""
}

// say prints a sentence (human output only).
func (a *app) say(format string, args ...any) {
	if a.jsonOut {
		return
	}
	_, _ = fmt.Fprintf(a.stdout, format+"\n", args...)
}

// warn prints to stderr (human output only).
func (a *app) warn(format string, args ...any) {
	if a.jsonOut {
		return
	}
	_, _ = fmt.Fprintf(a.stderr, format+"\n", args...)
}

func (a *app) printJSON(v any) {
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

// confirm asks a yes/no question on the terminal; anything but y/yes is no.
func (a *app) confirm(question string) (bool, error) {
	if !a.isTTY() {
		return false, errors.New("not running in a terminal, so quiver can't ask for confirmation; run again with --yes")
	}
	if a.in == nil {
		a.in = bufio.NewReader(a.stdin)
	}
	_, _ = fmt.Fprintf(a.stdout, "%s [y/N] ", question)
	line, err := a.in.ReadString('\n')
	if err != nil && line == "" {
		return false, nil
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	return ans == "y" || ans == "yes", nil
}

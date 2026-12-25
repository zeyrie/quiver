// Command quiver is the CLI that applies a machine's Quiver profile to its AI agent tools
// (docs/05-cli-and-sync.md).
package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"golang.org/x/term"

	"github.com/zeyrie/gokit/clock"

	"github.com/zeyrie/quiver/internal/client/keychain"
	"github.com/zeyrie/quiver/internal/client/paths"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	a := &app{
		getenv: os.Getenv,
		stdout: os.Stdout,
		stderr: os.Stderr,
		stdin:  os.Stdin,
		isTTY: func() bool {
			return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd())) // #nosec G115 -- fds fit
		},
		keychain:    func(p paths.Paths) (keychain.Store, error) { return keychain.Default(p.Keyring()) },
		openBrowser: openBrowser,
		hostname:    os.Hostname,
		clock:       clock.System{},
	}
	return a.execute(ctx, os.Args[1:])
}

// openBrowser opens url with the platform's opener.
func openBrowser(ctx context.Context, url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", url) // #nosec G204 -- a URL we built from the server's answer, no shell
	case "linux":
		cmd = exec.CommandContext(ctx, "xdg-open", url) // #nosec G204 -- as above
	default:
		return fmt.Errorf("don't know how to open a browser on %s", runtime.GOOS)
	}
	return cmd.Start()
}
